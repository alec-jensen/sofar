// Package pgrepo reads what the grove learns from out of Postgres. It only ever SELECTs: a test runs the whole
// settle through a database role that has no write permission on any budget table.
package pgrepo

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/play"
)

// Repo is the read-only play.Repo.
type Repo struct {
	DB *sql.DB
	// Q may replace DB with a single connection (the tests use one with a read-only role).
	Q Querier
	// Drift counts accounts whose ledger does not match the reported balance; nil means none.
	Drift func(ctx context.Context) (int, error)
}

// Querier is the read side of database/sql.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (r *Repo) q() Querier {
	if r.Q != nil {
		return r.Q
	}
	return r.DB
}

const notReversed = `NOT EXISTS (SELECT 1 FROM events u WHERE u.reverses = e.id AND NOT EXISTS (SELECT 1 FROM events r2 WHERE r2.reverses = u.id))`

// Actions lists the settled things the owner did in a window.
func (r *Repo) Actions(ctx context.Context, from, to time.Time) ([]play.Action, error) {
	var out []play.Action
	// labels: what the owner decided on a review card
	rows, err := r.q().QueryContext(ctx, `
		SELECT l.id, coalesce(l.suggested,''), l.final, l.scope, l.weight, coalesce(l.dwell_ms,0), l.merchant_key, l.at, l.undone,
		       r.import_batch_id IS NOT NULL, coalesce(o.hidden,false), r.possible_duplicate_of IS NOT NULL,
		       NOT EXISTS (SELECT 1 FROM label_events p WHERE p.merchant_key = l.merchant_key AND p.id < l.id AND p.label_source IN ('user','legacy-import'))
		FROM label_events l JOIN raw_transactions r ON r.id = l.txn_id LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE l.label_source = 'user' AND l.at >= $1 AND l.at < $2 ORDER BY l.at, l.id`, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var sug, final, scope, key string
		var weight float64
		var dwell int
		var at time.Time
		var undone, imported, hidden, dup, first bool
		if err = rows.Scan(&id, &sug, &final, &scope, &weight, &dwell, &key, &at, &undone, &imported, &hidden, &dup, &first); err != nil {
			rows.Close()
			return nil, err
		}
		kind, nominal := "pick", 2.0
		switch {
		case sug != "" && sug == final:
			kind, nominal = "confirm", 1.0
		case sug != "":
			kind, nominal = "correction", 3.0
		}
		base := play.Action{Ref: "l" + itoa(id), Kind: kind, At: at, DwellMS: dwell, Quick: (dwell > 0 && dwell < 1500) || weight < nominal-1e-9,
			Imported: imported, Hidden: hidden, Duplicate: dup, Undone: undone}
		out = append(out, base)
		if scope == "merchant_amount_range" || scope == "merchant_account" || scope == "description_pattern" {
			a := base
			a.Ref, a.Kind, a.Quick = "s"+itoa(id), "scope", false
			out = append(out, a)
		}
		if first && key != "" && !undone {
			a := base
			a.Ref, a.Kind, a.Quick = "t"+itoa(id), "teach_merchant", false
			out = append(out, a)
		}
	}
	rows.Close()

	// events the owner made: allocations, covers, goals, the emergency fund, links, recurring items, deposits
	er, err := r.q().QueryContext(ctx, `
		SELECT e.id, e.kind, e.at, e.payload::text, e.subject_id FROM events e
		WHERE e.actor = 'user' AND e.at >= $1 AND e.at < $2 AND e.kind IN ('budget.event','goal.create','goal.change','config.set','link.create','link.state','recurring.create','overlay.set_type')
		  AND `+notReversed+` ORDER BY e.at, e.id`, from, to)
	if err != nil {
		return nil, err
	}
	for er.Next() {
		var id int64
		var kind, payload, subject string
		var at time.Time
		if err = er.Scan(&id, &kind, &at, &payload, &subject); err != nil {
			er.Close()
			return nil, err
		}
		var p map[string]any
		json.Unmarshal([]byte(payload), &p)
		add := func(k string) {
			out = append(out, play.Action{Ref: "e" + itoa(id), Kind: k, At: at})
		}
		switch kind {
		case "budget.event":
			switch p["kind"] {
			case "allocation":
				add("allocate")
			case "cover":
				add("resolve_overspend")
			}
		case "goal.create", "goal.change":
			add("goal")
		case "config.set":
			if p["kind"] == "ef" {
				add("ef_target")
			}
		case "link.create":
			if p["state"] == "confirmed" {
				add("link_confirm")
			}
		case "link.state":
			if p["to"] == "confirmed" {
				add("link_confirm")
			}
		case "recurring.create":
			add("recurring_marked")
		case "overlay.set_type":
			if p["type"] == "income" {
				add("deposit")
			}
		}
	}
	er.Close()

	// a receivable that has been paid back in full, the day the last link was confirmed
	rc, err := r.q().QueryContext(ctx, `
		SELECT r.id::text, max(l.updated_at) FROM receivables r JOIN links l ON l.receivable_id = r.id AND l.state = 'confirmed'
		WHERE r.deleted_at IS NULL AND r.written_off_at IS NULL
		GROUP BY r.id, r.amount HAVING sum(l.amount) >= r.amount AND max(l.updated_at) >= $1 AND max(l.updated_at) < $2`, from, to)
	if err != nil {
		return nil, err
	}
	for rc.Next() {
		var id string
		var at time.Time
		if err = rc.Scan(&id, &at); err != nil {
			rc.Close()
			return nil, err
		}
		out = append(out, play.Action{Ref: "r" + id, Kind: "receivable_collected", At: at})
	}
	rc.Close()

	// a reconciliation adjustment is a drift resolved
	dr, err := r.q().QueryContext(ctx, `SELECT id::text, first_seen_at FROM raw_transactions WHERE description = 'reconciliation adjustment' AND first_seen_at >= $1 AND first_seen_at < $2`, from, to)
	if err != nil {
		return nil, err
	}
	for dr.Next() {
		var id string
		var at time.Time
		if err = dr.Scan(&id, &at); err != nil {
			dr.Close()
			return nil, err
		}
		out = append(out, play.Action{Ref: "d" + id, Kind: "drift", At: at})
	}
	dr.Close()

	// a cancelled subscription that stayed cancelled
	cv, err := r.q().QueryContext(ctx, `SELECT id::text FROM cancellations WHERE verified_on >= $1::date AND verified_on < $2::date`, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err == nil {
		for cv.Next() {
			var id string
			cv.Scan(&id)
			out = append(out, play.Action{Ref: "c" + id, Kind: "cancel_verified", At: from})
		}
		cv.Close()
	}
	return out, nil
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// DayTxns counts the transactions that first appeared in a window and how many are reviewed now.
func (r *Repo) DayTxns(ctx context.Context, from, to time.Time) (play.DayTxns, error) {
	var d play.DayTxns
	err := r.q().QueryRowContext(ctx, `
		SELECT count(*), count(*) FILTER (WHERE o.reviewed_at IS NOT NULL)
		FROM raw_transactions x JOIN accounts a ON a.id = x.account_id AND a.kind = 'budget' LEFT JOIN transaction_overlays o ON o.raw_txn_id = x.id
		WHERE x.first_seen_at >= $1 AND x.first_seen_at < $2 AND NOT x.pending AND x.retired_at IS NULL AND x.import_batch_id IS NULL AND coalesce(o.hidden,false) = false`, from, to).Scan(&d.New, &d.Reviewed)
	return d, err
}

type snapState struct {
	PotUnallocated int64
	SpendPool      int64
	EFTarget       int64
	Envelopes      map[string]int64
	Flags          []struct {
		Kind string
		Ref  string
	}
}

func (r *Repo) snapshot(ctx context.Context, ym civil.YearMonth) (snapState, bool) {
	var raw []byte
	if r.q().QueryRowContext(ctx, `SELECT state FROM month_snapshots WHERE month=$1::date`, ym.First().String()).Scan(&raw) != nil {
		return snapState{}, false
	}
	var s snapState
	if json.Unmarshal(raw, &s) != nil {
		return snapState{}, false
	}
	return s, true
}

func pct(a, b int64) int {
	if b <= 0 || a <= 0 {
		return 0
	}
	p := int(a * 100 / b)
	if p > 100 {
		p = 100
	}
	return p
}

// Facts reads the opportunities and state the grove is drawn from.
func (r *Repo) Facts(ctx context.Context, today civil.Date) (play.Facts, error) {
	var f play.Facts
	ym := today.Month()
	st, have := r.snapshot(ctx, ym)
	prev, hadPrev := r.snapshot(ctx, ym.Prev())
	if have {
		f.PotUnallocated = money.Cents(st.PotUnallocated)
		f.EFPercent = pct(st.Envelopes["ef"], st.EFTarget)
		f.Discretionary, f.DiscretionaryOf = money.Cents(st.Envelopes["discretionary"]), money.Cents(st.SpendPool)
		if hadPrev && st.Envelopes["ef"] < prev.Envelopes["ef"] {
			f.EFRegrowing = true
		}
		var months int
		var payload []byte
		if r.q().QueryRowContext(ctx, `SELECT payload FROM config_versions WHERE kind='ef' AND deleted_at IS NULL AND effective_month <= $1::date ORDER BY effective_month DESC, id DESC LIMIT 1`, ym.First().String()).Scan(&payload) == nil {
			var p struct {
				Months int `json:"months"`
			}
			json.Unmarshal(payload, &p)
			months = p.Months
		}
		if months > 0 && st.EFTarget > 0 {
			if monthly := st.EFTarget / int64(months); monthly > 0 {
				f.EFCoverMonths = int(st.Envelopes["ef"] / monthly)
			}
		}
	}
	var efSet int
	r.q().QueryRowContext(ctx, `SELECT count(*) FROM config_versions WHERE kind='ef' AND deleted_at IS NULL`).Scan(&efSet)
	f.EFTargetSet = efSet > 0 // the owner has chosen one; the default target does not count
	// goals as trees
	gr, err := r.q().QueryContext(ctx, `SELECT id::text, name, versions::text, completed_on IS NOT NULL, abandoned_on IS NOT NULL FROM goals ORDER BY priority, created_month, id`)
	if err != nil {
		return f, err
	}
	for gr.Next() {
		var id, name, versions string
		var done, abandoned bool
		if err = gr.Scan(&id, &name, &versions, &done, &abandoned); err != nil {
			gr.Close()
			return f, err
		}
		var vs []struct {
			From   string `json:"from"`
			Target int64  `json:"target"`
		}
		json.Unmarshal([]byte(versions), &vs)
		var target int64
		best := ""
		for _, v := range vs {
			if v.From <= ym.String() && v.From >= best {
				best, target = v.From, v.Target
			}
		}
		g := play.Goal{ID: id, Name: name, Done: done, Abandoned: abandoned}
		g.Percent = pct(st.Envelopes["goal:"+id], target)
		if g.Percent >= 100 {
			g.Done = true
		}
		for _, fl := range st.Flags {
			if fl.Kind == "borrowed_goal" && fl.Ref == "goal:"+id {
				g.Borrowed = true
			}
		}
		f.Goals = append(f.Goals, g)
	}
	gr.Close()
	// sinking funds as seed beds
	br, err := r.q().QueryContext(ctx, `SELECT id::text, name, amount FROM recurring_items WHERE deleted_at IS NULL AND ended_on IS NULL AND kind IN ('bill','subscription')`)
	if err == nil {
		for br.Next() {
			var id, name string
			var amt int64
			if br.Scan(&id, &name, &amt) == nil {
				if bal, ok := st.Envelopes["sinking:"+id]; ok && amt > 0 {
					f.Beds = append(f.Beds, play.Bed{Name: name, Percent: pct(bal, amt)})
				}
			}
		}
		br.Close()
	}
	r.q().QueryRowContext(ctx, `SELECT count(*) FROM recurring_items WHERE deleted_at IS NULL AND ended_on IS NULL AND kind = 'subscription'`).Scan(&f.Subscriptions)
	// owed to you
	r.q().QueryRowContext(ctx, `
		SELECT count(*), count(*) FILTER (WHERE coalesce(r.expected_by, r.opened_on + 30) < $1::date)
		FROM receivables r WHERE r.deleted_at IS NULL AND r.written_off_at IS NULL
		  AND r.amount > coalesce((SELECT sum(l.amount) FROM links l WHERE l.receivable_id = r.id AND l.state IN ('tentative','confirmed')),0)`, today.String()).Scan(&f.Receivables, &f.OverdueReceivables)
	// the queue
	r.q().QueryRowContext(ctx, `
		SELECT count(*) FROM raw_transactions x JOIN accounts a ON a.id = x.account_id AND a.kind = 'budget' LEFT JOIN transaction_overlays o ON o.raw_txn_id = x.id
		WHERE NOT x.pending AND x.retired_at IS NULL AND o.reviewed_at IS NULL AND coalesce(o.hidden,false) = false AND x.first_seen_at < $1`, time.Date(today.Y, today.M, today.D, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -2)).Scan(&f.UnreviewedOld)
	if dr, err := r.q().QueryContext(ctx, `
		SELECT DISTINCT x.description FROM raw_transactions x LEFT JOIN transaction_overlays o ON o.raw_txn_id = x.id
		WHERE NOT x.pending AND x.retired_at IS NULL AND o.reviewed_at IS NULL AND coalesce(o.hidden,false) = false LIMIT 500`); err == nil {
		seen := map[string]bool{}
		var keys []string
		for dr.Next() {
			var d string
			dr.Scan(&d)
			if k := normalize.MerchantKey(d); k != "" && !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		dr.Close()
		for _, k := range keys {
			var n int
			r.q().QueryRowContext(ctx, `SELECT count(*) FROM label_events WHERE merchant_key = $1 AND label_source IN ('user','legacy-import')`, k).Scan(&n)
			if n == 0 {
				f.NewMerchants++
			}
		}
	}
	r.q().QueryRowContext(ctx, `SELECT count(*) FROM raw_transactions x LEFT JOIN transaction_overlays o ON o.raw_txn_id = x.id WHERE x.possible_duplicate_of IS NOT NULL AND coalesce(o.hidden,false) = false AND x.retired_at IS NULL`).Scan(&f.PossibleMistakes)
	if r.Drift != nil {
		if n, err := r.Drift(ctx); err == nil {
			f.UnresolvedDrift = n
		}
	}
	return f, nil
}

// Counters reads lifetime counts.
func (r *Repo) Counters(ctx context.Context, today civil.Date) (play.Counters, error) {
	var c play.Counters
	q := r.q()
	since := time.Date(today.Y, today.M, today.D, 0, 0, 0, 0, time.UTC)
	q.QueryRowContext(ctx, `SELECT count(DISTINCT merchant_key) FROM label_events WHERE label_source='user' AND NOT undone AND merchant_key <> ''`).Scan(&c.MerchantsTaught)
	q.QueryRowContext(ctx, `SELECT count(*) FROM label_events WHERE label_source='user' AND NOT undone AND suggested IS NOT NULL AND suggested <> final`).Scan(&c.MistakesCaught)
	q.QueryRowContext(ctx, `SELECT count(*) FROM goals WHERE completed_on IS NOT NULL`).Scan(&c.GoalsCompleted)
	q.QueryRowContext(ctx, `SELECT count(*) FROM receivables r WHERE r.deleted_at IS NULL AND r.written_off_at IS NULL AND r.amount <= coalesce((SELECT sum(l.amount) FROM links l WHERE l.receivable_id = r.id AND l.state = 'confirmed'),0)`).Scan(&c.ReceivablesCollected)
	q.QueryRowContext(ctx, `SELECT count(*) FROM raw_transactions x JOIN transaction_overlays o ON o.raw_txn_id = x.id WHERE x.possible_duplicate_of IS NOT NULL AND o.hidden`).Scan(&c.DuplicatesCaught)
	q.QueryRowContext(ctx, `SELECT count(*) FROM links WHERE created_by = 'user' AND state IN ('tentative','confirmed')`).Scan(&c.LinksMade)
	q.QueryRowContext(ctx, `SELECT count(*) FROM import_batches WHERE status = 'applied'`).Scan(&c.Imports)
	var first sql.NullTime
	q.QueryRowContext(ctx, `SELECT min(posted_on) FROM raw_transactions`).Scan(&first)
	if first.Valid {
		c.DataDays = today.DaysSince(civil.DateOf(first.Time))
	}
	q.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE suggested = final) FROM label_events WHERE label_source='user' AND NOT undone AND suggested IS NOT NULL AND at >= $1`, since.AddDate(0, 0, -30)).Scan(&c.LabelsLast30, &c.AcceptedLast30)
	q.QueryRowContext(ctx, `SELECT coalesce(avg(dwell_ms),0)::int FROM label_events WHERE label_source='user' AND NOT undone AND dwell_ms IS NOT NULL AND at >= $1`, since.AddDate(0, 0, -30)).Scan(&c.AvgReviewMS)
	var known, all sql.NullInt64
	q.QueryRowContext(ctx, `
		SELECT sum(amount) FILTER (WHERE merchant_key IN (SELECT merchant_key FROM label_events WHERE label_source IN ('user','legacy-import') AND NOT undone AND merchant_key <> '' GROUP BY 1 HAVING count(*) >= 2)), sum(amount)
		FROM label_events WHERE NOT undone AND at >= $1`, since.AddDate(0, 0, -90)).Scan(&known, &all)
	if all.Valid && all.Int64 > 0 && known.Valid {
		c.KnownVolumePct = int(known.Int64 * 100 / all.Int64)
	}
	return c, nil
}

// Accuracy counts the owner's labels that had a suggestion, and how many agreed with it.
func (r *Repo) Accuracy(ctx context.Context, from, to time.Time) (int, int, error) {
	var n, ok int
	err := r.q().QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE suggested = final) FROM label_events WHERE label_source='user' AND NOT undone AND suggested IS NOT NULL AND at >= $1 AND at < $2`, from, to).Scan(&n, &ok)
	return n, ok, err
}

// MonthHealths reads how tidy each finished month was.
func (r *Repo) MonthHealths(ctx context.Context, from, to civil.YearMonth) ([]play.MonthHealth, error) {
	var out []play.MonthHealth
	for m := from; !to.Before(m); m = m.Next() {
		h := play.MonthHealth{Month: m}
		err := r.q().QueryRowContext(ctx, `
			SELECT count(*) FILTER (WHERE coalesce(o.hidden,false) = false), count(*) FILTER (WHERE coalesce(o.hidden,false)),
			       count(*) FILTER (WHERE coalesce(o.hidden,false) = false AND o.reviewed_at IS NULL)
			FROM raw_transactions x JOIN accounts a ON a.id = x.account_id AND a.kind = 'budget' LEFT JOIN transaction_overlays o ON o.raw_txn_id = x.id
			WHERE NOT x.pending AND x.retired_at IS NULL AND x.posted_on BETWEEN $1::date AND $2::date`, m.First().String(), m.Last().String()).Scan(&h.Txns, &h.Hidden, &h.Unreviewed)
		if err != nil {
			return nil, err
		}
		if h.Txns+h.Hidden > 0 {
			out = append(out, h)
		}
	}
	return out, nil
}
