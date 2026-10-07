// Package networth is assets minus liabilities (S19.13): account balances and manual assets, a daily history from
// balance snapshots, revalued at current exchange rates, plus holdings for performance and allocation. A holding
// is never added to its account's balance, which already includes it.
package networth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/money"
)

// Errors.
var (
	ErrNotFound = errors.New("networth: not found")
	ErrInvalid  = errors.New("networth: invalid request")
)

// Service builds net worth.
type Service struct {
	DB   *sql.DB
	FX   *fx.Service
	Now  func() time.Time
	Home *time.Location
}

// New builds a Service.
func New(db *sql.DB, f *fx.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, FX: f, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// Line is one account or manual asset in the total.
type Line struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Type     string      `json:"type"`   // checking, savings, credit_card, investment, loan, liability, asset, other
	Side     string      `json:"side"`   // asset or liability
	Value    money.Cents `json:"value"`  // in the home currency, positive
	Native   money.Cents `json:"native"` // in its own currency, positive
	Currency string      `json:"currency"`
	AsOf     *string     `json:"as_of"` // the balance date
	Manual   bool        `json:"manual"`
	Flag     string      `json:"flag,omitempty"`
}

// Overview is net worth right now.
type Overview struct {
	Home        string                 `json:"home_currency"`
	Total       money.Cents            `json:"total"`
	Assets      money.Cents            `json:"assets"`
	Liabilities money.Cents            `json:"liabilities"`
	ByType      map[string]money.Cents `json:"by_type"`
	Lines       []Line                 `json:"lines"`
}

func isLiability(kind, subtype string) bool {
	return kind == "liability" || subtype == "credit_card" || subtype == "loan"
}

func typeOf(kind, subtype string) string {
	switch {
	case kind == "liability" && subtype == "":
		return "liability"
	case subtype != "":
		return subtype
	}
	return "other"
}

// side returns the signed value of an account for net worth: assets add, debts subtract. A liability account's
// balance is read as what is owed (its size), whatever sign the provider used; other accounts keep their sign
// and an overdrawn or credit-card balance below zero is debt.
func signed(kind, subtype string, balance int64) (value int64, liability bool) {
	if kind == "liability" {
		return -abs(balance), true
	}
	if subtype == "credit_card" || subtype == "loan" {
		if balance < 0 {
			return balance, true
		}
		return balance, false
	}
	return balance, balance < 0
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

type acct struct {
	id, name, kind, subtype, currency string
	balance                           int64
	at                                time.Time
	has                               bool
}

func (s *Service) accounts(ctx context.Context) ([]acct, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id, coalesce(a.display_name_override, a.name), a.kind, a.subtype, a.currency,
		b.balance, b.pulled_at FROM accounts a
		LEFT JOIN LATERAL (SELECT balance, pulled_at FROM balance_snapshots s WHERE s.account_id = a.id AND s.balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1) b ON true
		WHERE a.active AND a.kind IN ('budget','tracked','balance_only','liability') ORDER BY a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []acct
	for rows.Next() {
		var a acct
		var bal sql.NullInt64
		var at sql.NullTime
		if err = rows.Scan(&a.id, &a.name, &a.kind, &a.subtype, &a.currency, &bal, &at); err != nil {
			return nil, err
		}
		if bal.Valid {
			a.balance, a.at, a.has = bal.Int64, at.Time, true
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Overview computes net worth now. Balances in other currencies are revalued at the current rate.
func (s *Service) Overview(ctx context.Context) (Overview, error) {
	home := s.FX.HomeCurrency(ctx)
	ov := Overview{Home: home, ByType: map[string]money.Cents{}, Lines: []Line{}}
	as, err := s.accounts(ctx)
	if err != nil {
		return ov, err
	}
	hold, err := s.holdingTotals(ctx)
	if err != nil {
		return ov, err
	}
	today := s.today()
	for _, a := range as {
		if !a.has {
			continue
		}
		v, liab := signed(a.kind, a.subtype, a.balance)
		conv, err := s.FX.ConvertAt(ctx, money.Cents(v), today, a.currency, home)
		l := Line{ID: a.id, Name: a.name, Type: typeOf(a.kind, a.subtype), Native: money.Cents(abs(v)), Currency: a.currency}
		if err != nil {
			l.Flag = "no exchange rate known, shown in its own currency"
			conv = money.Cents(v)
		}
		l.Value = money.Cents(abs(int64(conv)))
		l.Side = "asset"
		if liab {
			l.Side = "liability"
		}
		d := civil.DateOf(a.at.In(s.Home)).String()
		l.AsOf = &d
		if h, ok := hold[a.id]; ok {
			// the balance is the truth; holdings are shown against it, never added to it
			switch {
			case a.balance == 0 && h > 0:
				l.Flag = "the balance reads zero but its holdings total more; check the balance date"
			case a.balance != 0 && abs(int64(h)-a.balance)*100 > abs(a.balance)*2:
				l.Flag = "holdings do not match the balance"
			}
		}
		ov.Lines = append(ov.Lines, l)
		ov.Total += conv
		if liab {
			ov.Liabilities += money.Cents(abs(int64(conv)))
		} else {
			ov.Assets += conv
		}
		ov.ByType[l.Type] += conv
	}
	manual, err := s.manualLines(ctx, today, home)
	if err != nil {
		return ov, err
	}
	for _, l := range manual {
		ov.Lines = append(ov.Lines, l)
		if l.Side == "liability" {
			ov.Total -= l.Value
			ov.Liabilities += l.Value
			ov.ByType[l.Type] -= l.Value
		} else {
			ov.Total += l.Value
			ov.Assets += l.Value
			ov.ByType[l.Type] += l.Value
		}
	}
	sort.SliceStable(ov.Lines, func(i, j int) bool {
		if ov.Lines[i].Side != ov.Lines[j].Side {
			return ov.Lines[i].Side == "asset"
		}
		return ov.Lines[i].Value > ov.Lines[j].Value
	})
	return ov, nil
}

// ---- manual assets and liabilities, with valuation history ----

// Asset is a manual asset or liability.
type Asset struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Kind     string      `json:"kind"`
	Category string      `json:"category"`
	Currency string      `json:"currency"`
	Value    money.Cents `json:"value"`
	AsOf     *string     `json:"as_of"`
}

// CreateAsset adds a manual asset (a home, a vehicle) or liability, with a first valuation.
func (s *Service) CreateAsset(ctx context.Context, name, kind, category, currency string, value money.Cents, on civil.Date) (Asset, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 80 || value < 0 || (kind != "asset" && kind != "liability") {
		return Asset{}, fmt.Errorf("%w: a name, asset or liability, and a value", ErrInvalid)
	}
	if category == "" {
		category = "other"
	}
	if currency == "" {
		currency = s.FX.HomeCurrency(ctx)
	}
	var id string
	err := s.DB.QueryRowContext(ctx, `INSERT INTO manual_assets (name, kind, category, currency) VALUES ($1,$2,$3,upper($4)) RETURNING id`, name, kind, category, currency).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "category") {
			return Asset{}, fmt.Errorf("%w: category is home, vehicle, valuables, cash, loan or other", ErrInvalid)
		}
		return Asset{}, err
	}
	if err = s.Value(ctx, id, value, on); err != nil {
		return Asset{}, err
	}
	return s.GetAsset(ctx, id)
}

// Value records a valuation for a day (one per day).
func (s *Service) Value(ctx context.Context, id string, v money.Cents, on civil.Date) error {
	if v < 0 {
		return fmt.Errorf("%w: a value is not negative", ErrInvalid)
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO asset_valuations (asset_id, on_date, value) SELECT id, $2::date, $3 FROM manual_assets WHERE id::text=$1 AND archived_at IS NULL
		ON CONFLICT (asset_id, on_date) DO UPDATE SET value=EXCLUDED.value`, id, on.String(), int64(v))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetAsset returns one asset with its latest value.
func (s *Service) GetAsset(ctx context.Context, id string) (Asset, error) {
	var a Asset
	var v sql.NullInt64
	var on sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT m.id, m.name, m.kind, m.category, m.currency,
		(SELECT value FROM asset_valuations x WHERE x.asset_id=m.id ORDER BY on_date DESC LIMIT 1),
		(SELECT to_char(on_date,'YYYY-MM-DD') FROM asset_valuations x WHERE x.asset_id=m.id ORDER BY on_date DESC LIMIT 1)
		FROM manual_assets m WHERE m.id::text=$1 AND m.archived_at IS NULL`, id).Scan(&a.ID, &a.Name, &a.Kind, &a.Category, &a.Currency, &v, &on)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if v.Valid {
		a.Value = money.Cents(v.Int64)
	}
	if on.Valid {
		a.AsOf = &on.String
	}
	return a, err
}

// Assets lists them.
func (s *Service) Assets(ctx context.Context) ([]Asset, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id::text FROM manual_assets WHERE archived_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	out := []Asset{}
	for _, id := range ids {
		a, err := s.GetAsset(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// ArchiveAsset removes one from net worth going forward (its valuations stay).
func (s *Service) ArchiveAsset(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE manual_assets SET archived_at=now() WHERE id::text=$1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) manualLines(ctx context.Context, on civil.Date, home string) ([]Line, error) {
	as, err := s.Assets(ctx)
	if err != nil {
		return nil, err
	}
	var out []Line
	for _, a := range as {
		if a.AsOf == nil {
			continue
		}
		conv, err := s.FX.ConvertAt(ctx, a.Value, on, a.Currency, home)
		l := Line{ID: a.ID, Name: a.Name, Type: "asset", Side: a.Kind, Native: a.Value, Currency: a.Currency, AsOf: a.AsOf, Manual: true}
		if a.Kind == "liability" {
			l.Type = "liability"
		}
		if err != nil {
			l.Flag, conv = "no exchange rate known, shown in its own currency", a.Value
		}
		l.Value = conv
		out = append(out, l)
	}
	return out, nil
}

// ---- history ----

// Point is net worth on one day.
type Point struct {
	Date  string      `json:"date"`
	Total money.Cents `json:"total"`
}

// History gives net worth day by day from balance snapshots and manual valuations: on each day every account
// counts at its latest balance on or before that day, revalued at today's rates.
func (s *Service) History(ctx context.Context, from, to civil.Date) ([]Point, error) {
	if to.Before(from) || to.DaysSince(from) > 3700 {
		return nil, fmt.Errorf("%w: a history covers 1 to 3700 days", ErrInvalid)
	}
	home := s.FX.HomeCurrency(ctx)
	today := s.today()
	as, err := s.accounts(ctx)
	if err != nil {
		return nil, err
	}
	rate := map[string]int64{}
	rateFor := func(cur string) int64 {
		if r, ok := rate[cur]; ok {
			return r
		}
		r, err := s.FX.Rate(ctx, today, cur, home)
		if err != nil {
			r = 1_000_000_000
		}
		rate[cur] = r
		return r
	}
	type snap struct {
		day civil.Date
		bal int64
	}
	snaps := map[string][]snap{}
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT ON (account_id, (pulled_at AT TIME ZONE 'UTC')::date) account_id, (pulled_at AT TIME ZONE 'UTC')::date, balance
		FROM balance_snapshots WHERE balance IS NOT NULL ORDER BY account_id, (pulled_at AT TIME ZONE 'UTC')::date, pulled_at DESC`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var d time.Time
		var b int64
		if err = rows.Scan(&id, &d, &b); err != nil {
			rows.Close()
			return nil, err
		}
		snaps[id] = append(snaps[id], snap{civil.DateOf(d), b})
	}
	rows.Close()
	type val struct {
		day civil.Date
		v   int64
	}
	manual := map[string][]val{}
	mk := map[string][2]string{}
	vr, err := s.DB.QueryContext(ctx, `SELECT m.id::text, m.kind, m.currency, v.on_date, v.value FROM manual_assets m JOIN asset_valuations v ON v.asset_id = m.id WHERE m.archived_at IS NULL ORDER BY m.id, v.on_date`)
	if err != nil {
		return nil, err
	}
	for vr.Next() {
		var id, kind, cur string
		var d time.Time
		var v int64
		if err = vr.Scan(&id, &kind, &cur, &d, &v); err != nil {
			vr.Close()
			return nil, err
		}
		manual[id] = append(manual[id], val{civil.DateOf(d), v})
		mk[id] = [2]string{kind, cur}
	}
	vr.Close()
	out := []Point{}
	for d := from; !d.After(to); d = d.AddDays(1) {
		var total int64
		for _, a := range as {
			var latest *snap
			for i := range snaps[a.id] {
				if snaps[a.id][i].day.After(d) {
					break
				}
				latest = &snaps[a.id][i]
			}
			if latest == nil {
				continue
			}
			v, _ := signed(a.kind, a.subtype, latest.bal)
			total += int64(fx.Convert(money.Cents(v), rateFor(a.currency)))
		}
		for id, vs := range manual {
			var cur *val
			for i := range vs {
				if vs[i].day.After(d) {
					break
				}
				cur = &vs[i]
			}
			if cur == nil {
				continue
			}
			v := int64(fx.Convert(money.Cents(cur.v), rateFor(mk[id][1])))
			if mk[id][0] == "liability" {
				v = -v
			}
			total += v
		}
		out = append(out, Point{Date: d.String(), Total: money.Cents(total)})
	}
	return out, nil
}
