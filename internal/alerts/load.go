package alerts

import (
	"context"
	"database/sql"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/cashflow"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/receivables"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/reimburse"
)

// Loader builds the detectors' snapshot from the real services.
type Loader struct {
	DB         *sql.DB
	Rec        *recompute.Service
	Cash       *cashflow.Service
	Recurring  *recurring.Service
	Receiv     *receivables.Service
	Reimburse  *reimburse.Service
	Now        func() time.Time
	Home       *time.Location
	StaleAfter time.Duration
	// Tax and Targets are optional hooks for the tax reminder dates and soft target progress.
	Tax     func(ctx context.Context) []civil.Date
	Targets func(ctx context.Context) []SoftState
}

// Load gathers one snapshot.
func (l *Loader) Load(ctx context.Context) (Snapshot, error) {
	now := l.Now()
	today := civil.DateOf(now.In(l.Home))
	s := Snapshot{Now: now, Today: today, Buffer: l.Cash.Buffer(ctx)}

	// accounts, balances and cards
	rs, err := l.DB.QueryContext(ctx, `SELECT a.id, coalesce(a.display_name_override, a.name), a.kind, a.subtype,
		(SELECT balance FROM balance_snapshots b WHERE b.account_id=a.id AND b.balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1),
		(SELECT available FROM balance_snapshots b WHERE b.account_id=a.id AND b.balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1),
		(SELECT pulled_at FROM balance_snapshots b WHERE b.account_id=a.id ORDER BY pulled_at DESC LIMIT 1),
		t.credit_limit, coalesce(t.current_balance,0)
		FROM accounts a LEFT JOIN card_terms t ON t.account_id=a.id WHERE a.active`)
	if err != nil {
		return s, err
	}
	for rs.Next() {
		var a Account
		var bal, avail, lim sql.NullInt64
		var at sql.NullTime
		var cb int64
		if err = rs.Scan(&a.ID, &a.Name, &a.Kind, &a.Subtype, &bal, &avail, &at, &lim, &cb); err != nil {
			rs.Close()
			return s, err
		}
		if bal.Valid {
			v := money.Cents(bal.Int64)
			a.Balance = &v
		}
		if avail.Valid {
			v := money.Cents(avail.Int64)
			a.Available = &v
		}
		if at.Valid {
			a.BalanceAt = &at.Time
		}
		if lim.Valid {
			v := money.Cents(lim.Int64)
			a.Limit = &v
		}
		a.CardBalance = money.Cents(cb)
		s.Accounts = append(s.Accounts, a)
	}
	rs.Close()

	// recent transactions
	ts, err := l.DB.QueryContext(ctx, `SELECT r.id, coalesce(r.transacted_on, r.posted_on), r.first_seen_at, r.amount, r.description, coalesce(o.category_id,''), r.pending, o.reviewed_at IS NOT NULL, coalesce(r.possible_duplicate_of::text,'')
		FROM raw_transactions r JOIN accounts a ON a.id=r.account_id AND a.active LEFT JOIN transaction_overlays o ON o.raw_txn_id=r.id
		WHERE r.retired_at IS NULL AND coalesce(o.hidden,false)=false AND r.posted_on >= $1 ORDER BY r.first_seen_at, r.id`, today.AddDays(-120).String())
	if err != nil {
		return s, err
	}
	for ts.Next() {
		var t Txn
		var d, seen time.Time
		var amt int64
		if err = ts.Scan(&t.ID, &d, &seen, &amt, &t.Description, &t.Category, &t.Pending, &t.Reviewed, &t.DuplicateOf); err != nil {
			ts.Close()
			return s, err
		}
		t.Date, t.SeenAt, t.Amount = civil.DateOf(d), seen, money.Cents(amt)
		t.Merchant = normalize.MerchantKey(t.Description)
		s.Txns = append(s.Txns, t)
	}
	ts.Close()

	// recurring signals, plus the bills coming due and the paychecks that are late
	sigs, err := l.Rec.Signals(ctx, l.DB, today)
	if err != nil {
		return s, err
	}
	for _, g := range sigs {
		s.Signals = append(s.Signals, ItemSignal{ItemID: g.ItemID, Name: g.Name, Kind: g.Kind, Amount: g.Amount, Was: g.Was, On: g.On})
	}
	items, err := recurring.ListItems(ctx, l.DB)
	if err != nil {
		return s, err
	}
	for _, it := range items {
		if it.EndedOn != nil && it.EndedOn.Before(today) {
			continue
		}
		sch, ok := it.ScheduleAt(today)
		if !ok {
			continue
		}
		if it.Kind == recurrence.ItemIncome {
			for _, o := range sch.Occurrences(today.AddDays(-10), today.AddDays(-3), l.Home) {
				if !l.deposited(s.Txns, o.Date, it.Amount) {
					s.Signals = append(s.Signals, ItemSignal{ItemID: it.ID, Name: it.Name, Kind: "income.missing", On: o.Date, Amount: it.Amount})
				}
			}
			continue
		}
		for _, o := range sch.Occurrences(today, today.AddDays(7), l.Home) {
			s.Signals = append(s.Signals, ItemSignal{ItemID: it.ID, Name: it.Name, Kind: "bill.due", On: o.Date, Amount: it.Amount})
		}
	}
	if cs, err := l.Recurring.Candidates(ctx); err == nil {
		s.NewRecurring = len(cs)
	}

	// the plan's state this month
	if snap, err := l.Rec.GetSnapshot(ctx, l.DB, today.Month()); err == nil {
		st := snap.State
		s.OverspendOpen, s.PotUnallocated = st.OverspendOpen, st.PotUnallocated
		s.EFBalance, s.EFTarget = st.Envelopes[budget.EnvEF], st.EFTarget
	}
	goals, err := budgetcfg.ListGoals(ctx, l.DB)
	if err != nil {
		return s, err
	}
	cur := today.Month()
	snap, _ := l.Rec.GetSnapshot(ctx, l.DB, cur)
	for _, g := range goals {
		v, ok := g.At(cur)
		if !ok || g.CompletedOn != nil || g.AbandonedOn != nil {
			continue
		}
		ge := Goal{ID: g.ID, Name: g.Name, Target: v.Target, Saved: snap.State.Envelopes[budget.Goal(g.ID)]}
		if v.TargetDate != nil {
			if ym, err := civil.ParseYearMonth(*v.TargetDate); err == nil {
				d := ym.Last()
				ge.TargetDate = &d
			}
		}
		if dm, ok := g.DerivedDate(cur, ge.Saved); ok {
			d := dm.Last()
			ge.ProjectedDate = &d
		}
		s.Goals = append(s.Goals, ge)
	}

	// owed to you
	rcv, err := l.Receiv.List(ctx, l.DB, true)
	if err != nil {
		return s, err
	}
	th := l.Reimburse.AgingThresholds(ctx, l.DB)
	for _, r := range rcv {
		over := 30
		if t := th(r.CounterpartyID); len(t) > 0 {
			over = t[0]
		}
		payer := "someone"
		if r.CounterpartyID != nil {
			l.DB.QueryRowContext(ctx, `SELECT name FROM counterparties WHERE id::text=$1`, *r.CounterpartyID).Scan(&payer)
		}
		s.Receivables = append(s.Receivables, Receivable{ID: r.ID, Payer: payer, Open: money.Cents(r.Amount - r.ReceivedAmount), AgeDays: r.AgeDays, OverdueAt: over})
	}
	pr, err := l.DB.QueryContext(ctx, `SELECT coalesce(c.name,'someone') FROM links k JOIN receivables r ON r.id=k.receivable_id LEFT JOIN counterparties c ON c.id=r.counterparty_id
		WHERE k.created_by='auto_receivable' AND k.state IN ('tentative','confirmed') AND k.created_at > $1`, now.Add(-24*time.Hour))
	if err == nil {
		for pr.Next() {
			var n string
			pr.Scan(&n)
			s.ReceivablePaid = append(s.ReceivablePaid, n)
		}
		pr.Close()
	}
	l.DB.QueryRowContext(ctx, `SELECT count(DISTINCT payment_txn_id) FROM link_suggestions ls WHERE (SELECT count(*) FROM link_suggestions x WHERE x.payment_txn_id=ls.payment_txn_id) > 1
		AND NOT EXISTS (SELECT 1 FROM links k WHERE k.payment_txn_id=ls.payment_txn_id AND k.state IN ('tentative','confirmed'))`).Scan(&s.AmbiguousPaybacks)
	l.DB.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE kind=$1 AND at > $2`, reimburse.KindPatternDemoted, now.Add(-7*24*time.Hour)).Scan(&s.PatternsDemoted)

	// connections
	var failing, auth int
	l.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE status <> 'ok' OR last_error <> ''), count(*) FILTER (WHERE status IN ('auth_failed','subscription')) FROM connections WHERE deleted_at IS NULL`).Scan(&failing, &auth)
	s.FailingConnection, s.AuthFailed = failing > 0, auth > 0
	var paused int
	l.DB.QueryRowContext(ctx, `SELECT count(*) FROM provider_pause WHERE paused_until > $1`, now).Scan(&paused)
	s.SyncPaused = paused > 0
	var ok sql.NullTime
	l.DB.QueryRowContext(ctx, `SELECT max(last_ok_at) FROM connections WHERE deleted_at IS NULL`).Scan(&ok)
	if ok.Valid {
		s.LastGoodSync = &ok.Time
	}

	// trials, cancelled-but-charged, and the cash timeline
	s.Trials = LoadTrials(ctx, l.DB)
	s.CancelledCharges = LoadCancelledCharges(ctx, l.DB)
	if l.Tax != nil {
		s.TaxDue = l.Tax(ctx)
	}
	if l.Targets != nil {
		s.SoftTargets = l.Targets(ctx)
	}
	if _, res, err := l.Cash.Timeline(ctx, l.DB, 60); err == nil && res.Shortfall != nil && res.Shortfall.Sure {
		d := res.Shortfall.Date
		s.ShortfallDate, s.ShortfallCause = &d, res.Shortfall.Cause
	}
	return s, nil
}

// deposited reports whether a deposit of roughly the amount landed near a date.
func (l *Loader) deposited(txns []Txn, near civil.Date, amount money.Cents) bool {
	for _, t := range txns {
		if t.Amount > 0 && !t.Pending && t.Amount >= amount/2 {
			if g := t.Date.DaysSince(near); g >= -4 && g <= 8 {
				return true
			}
		}
	}
	return false
}

// LoadTrials reads the trials still waiting to convert.
func LoadTrials(ctx context.Context, db *sql.DB) []Trial {
	var out []Trial
	rows, err := db.QueryContext(ctx, `SELECT id::text, name, converts_on, amount FROM trials WHERE state='active' ORDER BY converts_on, id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var t Trial
		var c time.Time
		var a int64
		if rows.Scan(&t.ID, &t.Name, &c, &a) == nil {
			t.ConvertsOn, t.Amount = civil.DateOf(c), money.Cents(a)
			out = append(out, t)
		}
	}
	return out
}

// LoadCancelledCharges reads cancellations that were charged again.
func LoadCancelledCharges(ctx context.Context, db *sql.DB) []CancelCharge {
	var out []CancelCharge
	rows, err := db.QueryContext(ctx, `SELECT id::text, name, last_charge_on, coalesce(last_charge_amount,0) FROM cancellations WHERE state='charged' AND last_charge_on IS NOT NULL ORDER BY last_charge_on, id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var c CancelCharge
		var on time.Time
		var a int64
		if rows.Scan(&c.ID, &c.Name, &on, &a) == nil {
			c.On, c.Amount = civil.DateOf(on), money.Cents(a)
			out = append(out, c)
		}
	}
	return out
}
