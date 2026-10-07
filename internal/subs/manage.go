package subs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
)

func dollars(c money.Cents) string {
	if c%100 == 0 {
		return fmt.Sprintf("$%d", c/100)
	}
	return fmt.Sprintf("$%d.%02d", c/100, c%100)
}

// ---- trials ----

// Trial is a free trial that will convert to a paid plan.
type Trial struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	MerchantKey string      `json:"merchant_key"`
	StartedOn   string      `json:"started_on"`
	ConvertsOn  string      `json:"converts_on"`
	Amount      money.Cents `json:"amount"`
	State       string      `json:"state"`
	Detected    bool        `json:"detected"`
}

// TrialInput marks a trial.
type TrialInput struct {
	Name       string
	StartedOn  civil.Date
	ConvertsOn civil.Date
	Amount     money.Cents
	Detected   bool
}

// CreateTrial records a trial the owner marked (or confirmed from a detected one).
func (s *Service) CreateTrial(ctx context.Context, in TrialInput) (Trial, error) {
	name := strings.Join(strings.Fields(in.Name), " ")
	if name == "" || len(name) > 80 || in.Amount < 0 || in.ConvertsOn.Before(in.StartedOn) || in.ConvertsOn.DaysSince(in.StartedOn) > 400 {
		return Trial{}, fmt.Errorf("%w: a trial has a name, a start, a conversion date after it, and what it will cost", ErrInvalid)
	}
	var t Trial
	err := s.DB.QueryRowContext(ctx, `INSERT INTO trials (name, merchant_key, started_on, converts_on, amount, detected) VALUES ($1,$2,$3::date,$4::date,$5,$6)
		RETURNING id, name, merchant_key, to_char(started_on,'YYYY-MM-DD'), to_char(converts_on,'YYYY-MM-DD'), amount, state, detected`,
		name, normalize.MerchantKey(name), in.StartedOn.String(), in.ConvertsOn.String(), in.Amount, in.Detected).
		Scan(&t.ID, &t.Name, &t.MerchantKey, &t.StartedOn, &t.ConvertsOn, &t.Amount, &t.State, &t.Detected)
	return t, err
}

// Trials lists trials; active only unless all is set.
func (s *Service) Trials(ctx context.Context, all bool) ([]Trial, error) {
	q := `SELECT id, name, merchant_key, to_char(started_on,'YYYY-MM-DD'), to_char(converts_on,'YYYY-MM-DD'), amount, state, detected FROM trials`
	if !all {
		q += ` WHERE state='active'`
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY converts_on, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Trial{}
	for rows.Next() {
		var t Trial
		if err = rows.Scan(&t.ID, &t.Name, &t.MerchantKey, &t.StartedOn, &t.ConvertsOn, &t.Amount, &t.State, &t.Detected); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetTrialState marks a trial converted or cancelled (or active again).
func (s *Service) SetTrialState(ctx context.Context, id, state string) error {
	if state != "active" && state != "converted" && state != "cancelled" {
		return fmt.Errorf("%w: a trial is active, converted or cancelled", ErrInvalid)
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE trials SET state=$2 WHERE id::text=$1`, id, state)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TrialCandidate is a charge that looks like the start of a trial.
type TrialCandidate struct {
	Name        string      `json:"name"`
	MerchantKey string      `json:"merchant_key"`
	ChargeOn    string      `json:"charge_on"`
	Amount      money.Cents `json:"amount"`
	ConvertsOn  string      `json:"suggested_converts_on"`
}

// DetectTrials looks for a small first charge (up to $5, the first ever at that merchant, in the last
// 40 days) at a merchant that reads as a subscription service. It only suggests; the owner confirms.
func (s *Service) DetectTrials(ctx context.Context) ([]TrialCandidate, error) {
	today := s.today()
	rows, err := s.DB.QueryContext(ctx, `SELECT coalesce(r.transacted_on, r.posted_on), -r.amount, r.description FROM raw_transactions r
		LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE r.amount < 0 AND -r.amount <= 500 AND NOT r.pending AND r.retired_at IS NULL AND coalesce(o.hidden,false)=false AND r.posted_on >= $1::date
		ORDER BY r.posted_on DESC, r.id`, today.AddDays(-40).String())
	if err != nil {
		return nil, err
	}
	type cand struct {
		d    civil.Date
		a    int64
		desc string
	}
	var cs []cand
	for rows.Next() {
		var d sql.NullTime
		var a int64
		var desc string
		if err = rows.Scan(&d, &a, &desc); err != nil {
			rows.Close()
			return nil, err
		}
		cs = append(cs, cand{civil.DateOf(d.Time), a, desc})
	}
	rows.Close()
	known := map[string]bool{}
	items, _ := s.Rec.List(ctx, s.DB)
	for _, it := range items {
		known[it.Key] = true
	}
	trials, _ := s.Trials(ctx, true)
	for _, t := range trials {
		known[t.MerchantKey] = true
	}
	var out []TrialCandidate
	seen := map[string]bool{}
	for _, c := range cs {
		key := normalize.MerchantKey(c.desc)
		if key == "" || known[key] || seen[key] {
			continue
		}
		sub, canon, ok := normalize.LookupMerchant(c.desc)
		serviceLike := ok && (strings.Contains(sub, "stream") || strings.Contains(sub, "software") || strings.Contains(sub, "member") || strings.Contains(sub, "subscr") || strings.Contains(sub, "cloud"))
		if !serviceLike && !strings.Contains(strings.ToLower(c.desc), "trial") {
			continue
		}
		all, err := s.charges(ctx, key, today.AddDays(-1800))
		if err != nil {
			return nil, err
		}
		if len(all) != 1 {
			continue
		}
		seen[key] = true
		name := canon
		if name == "" {
			name = normalize.Prettify(c.desc)
		}
		out = append(out, TrialCandidate{Name: name, MerchantKey: key, ChargeOn: c.d.String(), Amount: money.Cents(c.a), ConvertsOn: c.d.AddDays(30).String()})
	}
	return out, nil
}

// SettleTrials marks trials converted when the paid charge arrived (a charge at the merchant of at least
// what the trial said, after its conversion date minus three days).
func (s *Service) SettleTrials(ctx context.Context) (int, error) {
	ts, err := s.Trials(ctx, false)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range ts {
		conv, _ := civil.ParseDate(t.ConvertsOn)
		if conv.AddDays(3).After(s.today()) {
			continue
		}
		ch, err := s.charges(ctx, t.MerchantKey, conv.AddDays(-3))
		if err != nil {
			return n, err
		}
		for _, c := range ch {
			if c.Amount >= t.Amount && t.Amount > 0 {
				if err = s.SetTrialState(ctx, t.ID, "converted"); err != nil {
					return n, err
				}
				n++
				break
			}
		}
	}
	return n, nil
}

// ---- cancellations ----

// Cancellation is a cancelled subscription being watched for further charges.
type Cancellation struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	CancelledOn      string       `json:"cancelled_on"`
	State            string       `json:"state"`
	LastChargeOn     *string      `json:"last_charge_on"`
	LastChargeAmount *money.Cents `json:"last_charge_amount"`
	Note             string       `json:"note"`
}

// grace is how long after cancelling a final charge may still be legitimate.
const (
	cancelGraceDays  = 3
	cancelVerifyDays = 62
)

// Cancel starts watching a cancelled subscription.
func (s *Service) Cancel(ctx context.Context, name, itemID, note string, on civil.Date) (Cancellation, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 80 || len(note) > 2000 || on.After(s.today()) {
		return Cancellation{}, fmt.Errorf("%w: a name, and a date that is not in the future", ErrInvalid)
	}
	var id any
	if itemID != "" {
		id = itemID
	}
	var c Cancellation
	err := s.DB.QueryRowContext(ctx, `INSERT INTO cancellations (name, merchant_key, item_id, cancelled_on, note) VALUES ($1,$2,$3,$4::date,$5)
		RETURNING id, name, to_char(cancelled_on,'YYYY-MM-DD'), state, to_char(last_charge_on,'YYYY-MM-DD'), last_charge_amount, note`,
		name, normalize.MerchantKey(name), id, on.String(), note).Scan(&c.ID, &c.Name, &c.CancelledOn, &c.State, &c.LastChargeOn, &c.LastChargeAmount, &c.Note)
	if err != nil {
		return c, err
	}
	return c, s.Check(ctx)
}

// Cancellations lists them.
func (s *Service) Cancellations(ctx context.Context) ([]Cancellation, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, to_char(cancelled_on,'YYYY-MM-DD'), state, to_char(last_charge_on,'YYYY-MM-DD'), last_charge_amount, note FROM cancellations ORDER BY cancelled_on DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Cancellation{}
	for rows.Next() {
		var c Cancellation
		var amt sql.NullInt64
		var on sql.NullString
		if err = rows.Scan(&c.ID, &c.Name, &c.CancelledOn, &c.State, &on, &amt, &c.Note); err != nil {
			return nil, err
		}
		if on.Valid {
			c.LastChargeOn = &on.String
		}
		if amt.Valid {
			v := money.Cents(amt.Int64)
			c.LastChargeAmount = &v
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CloseCancellation stops watching one (the owner dealt with it).
func (s *Service) CloseCancellation(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE cancellations SET state='closed' WHERE id::text=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Check looks at every cancellation still being watched. A charge more than three days after cancelling
// is "charged"; sixty-two quiet days make it "verified".
func (s *Service) Check(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, merchant_key, cancelled_on, state FROM cancellations WHERE state IN ('watching','charged')`)
	if err != nil {
		return err
	}
	type w struct {
		id, key, state string
		on             civil.Date
	}
	var ws []w
	for rows.Next() {
		var x w
		var on sql.NullTime
		if err = rows.Scan(&x.id, &x.key, &on, &x.state); err != nil {
			rows.Close()
			return err
		}
		x.on = civil.DateOf(on.Time)
		ws = append(ws, x)
	}
	rows.Close()
	for _, x := range ws {
		ch, err := s.charges(ctx, x.key, x.on.AddDays(cancelGraceDays+1))
		if err != nil {
			return err
		}
		switch {
		case len(ch) > 0:
			last := ch[len(ch)-1]
			if _, err = s.DB.ExecContext(ctx, `UPDATE cancellations SET state='charged', last_charge_on=$2::date, last_charge_amount=$3 WHERE id::text=$1`, x.id, last.Date, last.Amount); err != nil {
				return err
			}
		case x.state == "watching" && !s.today().Before(x.on.AddDays(cancelVerifyDays)):
			if _, err = s.DB.ExecContext(ctx, `UPDATE cancellations SET state='verified', verified_on=$2::date WHERE id::text=$1`, x.id, s.today().String()); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- cancel guide ----

// Guide is the owner's own note on how to cancel something.
type Guide struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Phone string `json:"phone"`
	Steps string `json:"steps"`
}

// SaveGuide stores or replaces a guide entry.
func (s *Service) SaveGuide(ctx context.Context, g Guide) error {
	g.Name = strings.ToLower(strings.Join(strings.Fields(g.Name), " "))
	if g.Name == "" || len(g.Name) > 80 || len(g.Steps) > 4000 || len(g.URL) > 300 || len(g.Phone) > 40 {
		return fmt.Errorf("%w: a name, and notes under 4000 characters", ErrInvalid)
	}
	if g.URL != "" && !strings.HasPrefix(g.URL, "https://") && !strings.HasPrefix(g.URL, "http://") {
		return fmt.Errorf("%w: a link starts with https://", ErrInvalid)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO cancel_guides (name, url, phone, steps) VALUES ($1,$2,$3,$4)
		ON CONFLICT (name) DO UPDATE SET url=EXCLUDED.url, phone=EXCLUDED.phone, steps=EXCLUDED.steps, updated_at=now()`, g.Name, g.URL, g.Phone, g.Steps)
	return err
}

// Guides lists the guide.
func (s *Service) Guides(ctx context.Context) ([]Guide, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT name, url, phone, steps FROM cancel_guides ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Guide{}
	for rows.Next() {
		var g Guide
		if err = rows.Scan(&g.Name, &g.URL, &g.Phone, &g.Steps); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// DeleteGuide removes an entry.
func (s *Service) DeleteGuide(ctx context.Context, name string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM cancel_guides WHERE name=$1`, strings.ToLower(name))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- negotiation ----

// Toolkit is what to say and write when asking for a better price. It is generated here, from the bill's own
// numbers; nothing is sent anywhere.
type Toolkit struct {
	Name          string   `json:"name"`
	Increase      string   `json:"increase"`
	TalkingPoints []string `json:"talking_points"`
	Letter        string   `json:"letter"`
}

// BuildToolkit writes talking points and a letter for a bill whose price went from old to current.
func BuildToolkit(name string, old, current, ask money.Cents, since string) Toolkit {
	t := Toolkit{Name: name, TalkingPoints: []string{}}
	if old > 0 && current > old {
		t.Increase = fmt.Sprintf("%s to %s a month (%d%% more)", dollars(old), dollars(current), int(int64(current-old)*100/int64(old)))
	}
	if ask <= 0 {
		ask = old
	}
	loyal := ""
	if since != "" {
		loyal = fmt.Sprintf("i have been a customer since %s. ", since)
	}
	t.TalkingPoints = append(t.TalkingPoints,
		"ask for the retention or loyalty team; they can change prices, the first person usually cannot.",
		"say the price, not the feeling: it is now "+dollars(current)+" a month"+func() string {
			if old > 0 && current > old {
				return " and was " + dollars(old)
			}
			return ""
		}()+".",
		"ask for "+dollars(ask)+" a month, or the old price, for the next twelve months.",
		"if they say no, ask what the cheaper plan is, and whether a longer commitment lowers it.",
		"be willing to cancel, politely. note the date and who you spoke to.")
	if loyal != "" {
		t.TalkingPoints = append(t.TalkingPoints, "mention that "+strings.TrimSuffix(loyal, ". ")+".")
	}
	t.Letter = fmt.Sprintf("hello,\n\n%sthe monthly price of my %s plan is now %s, up from %s. i would like to keep the service, and i am asking that it return to %s a month.\n\nif that is not possible, please tell me which plan or offer gets closest, or how to cancel.\n\nthank you for your time.\n",
		loyal, name, dollars(current), dollars(old), dollars(ask))
	return t
}

// Negotiation tracks one attempt and its result.
type Negotiation struct {
	ID        string       `json:"id"`
	ItemID    *string      `json:"item_id"`
	Name      string       `json:"name"`
	StartedOn string       `json:"started_on"`
	Old       money.Cents  `json:"old_amount"`
	Asked     money.Cents  `json:"asked_amount"`
	Outcome   string       `json:"outcome"`
	New       *money.Cents `json:"new_amount"`
	Note      string       `json:"note"`
	Saves     money.Cents  `json:"monthly_savings"`
}

// StartNegotiation records that the owner is asking.
func (s *Service) StartNegotiation(ctx context.Context, name, itemID string, old, asked money.Cents) (Negotiation, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 80 || old < 0 || asked < 0 {
		return Negotiation{}, fmt.Errorf("%w: a name and amounts", ErrInvalid)
	}
	var item any
	if itemID != "" {
		item = itemID
	}
	var id string
	if err := s.DB.QueryRowContext(ctx, `INSERT INTO negotiations (item_id, name, started_on, old_amount, asked_amount) VALUES ($1,$2,$3::date,$4,$5) RETURNING id`,
		item, name, s.today().String(), old, asked).Scan(&id); err != nil {
		return Negotiation{}, err
	}
	return s.negotiation(ctx, id)
}

// CloseNegotiation records the outcome and the new amount.
func (s *Service) CloseNegotiation(ctx context.Context, id, outcome string, newAmount money.Cents, note string) (Negotiation, error) {
	if outcome != "won" && outcome != "partial" && outcome != "lost" || newAmount < 0 || len(note) > 2000 {
		return Negotiation{}, fmt.Errorf("%w: the outcome is won, partial or lost", ErrInvalid)
	}
	var cur Negotiation
	cur, err := s.negotiation(ctx, id)
	if err != nil {
		return cur, err
	}
	if outcome == "lost" {
		newAmount = cur.Old
	}
	if outcome != "lost" && newAmount >= cur.Old {
		return cur, fmt.Errorf("%w: a win or partial win means the price went down", ErrInvalid)
	}
	if _, err = s.DB.ExecContext(ctx, `UPDATE negotiations SET outcome=$2, new_amount=$3, note=$4, closed_on=$5::date WHERE id::text=$1`, id, outcome, newAmount, note, s.today().String()); err != nil {
		return cur, err
	}
	return s.negotiation(ctx, id)
}

func (s *Service) negotiation(ctx context.Context, id string) (Negotiation, error) {
	var n Negotiation
	var item sql.NullString
	var nw sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT id, item_id::text, name, to_char(started_on,'YYYY-MM-DD'), old_amount, asked_amount, outcome, new_amount, note FROM negotiations WHERE id::text=$1`, id).
		Scan(&n.ID, &item, &n.Name, &n.StartedOn, &n.Old, &n.Asked, &n.Outcome, &nw, &n.Note)
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	if item.Valid {
		n.ItemID = &item.String
	}
	if nw.Valid {
		v := money.Cents(nw.Int64)
		n.New = &v
		if n.Outcome == "won" || n.Outcome == "partial" {
			n.Saves = n.Old - v
		}
	}
	return n, err
}

// NegotiationSummary lists attempts and what they saved.
type NegotiationSummary struct {
	Items        []Negotiation `json:"items"`
	MonthlySaved money.Cents   `json:"monthly_saved"`
	AnnualSaved  money.Cents   `json:"annual_saved"`
}

// Negotiations lists every attempt, newest first, with the savings that stuck.
func (s *Service) Negotiations(ctx context.Context) (NegotiationSummary, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM negotiations ORDER BY started_on DESC, id`)
	if err != nil {
		return NegotiationSummary{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	sum := NegotiationSummary{Items: []Negotiation{}}
	for _, id := range ids {
		n, err := s.negotiation(ctx, id)
		if err != nil {
			return sum, err
		}
		sum.Items = append(sum.Items, n)
		sum.MonthlySaved += n.Saves
	}
	sum.AnnualSaved = sum.MonthlySaved * 12
	sort.SliceStable(sum.Items, func(i, j int) bool { return sum.Items[i].StartedOn > sum.Items[j].StartedOn })
	return sum, nil
}
