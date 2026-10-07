package recompute

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
)

// KindStandingRemoved is a budget event kind that removes a standing line
// created by a permanent allocation (Ref is that allocation's event id).
const KindStandingRemoved = "standing_removed"

// Budget event kinds handled outside the engine.
const (
	// KindStandingAdded turns a one-time allocation into a standing line from its month.
	KindStandingAdded = "standing_added"
	// KindRebuildLine spreads an EF withdrawal (Amount) over Months months from the next month.
	KindRebuildLine = "rebuild_line"
	// KindRebuildRemoved deletes a rebuild line (Ref is its event id).
	KindRebuildRemoved = "rebuild_removed"
)

// data is everything a recompute run reads once: all visible transactions,
// recurring items and the budget events of every month.
type data struct {
	kinds  map[string]string
	txns   []ledger.Txn // oldest first
	items  []recurring.Item
	links  map[string]map[string]bool
	net    links.Net // reimbursements and refunds netted against expenses (S12)
	cfg    []budgetcfg.Version
	goals  []budgetcfg.Goal
	events map[civil.YearMonth][]eventRow
	// today is "now" for the run; asOf is set when the data is a past reconstruction (S19.8).
	today civil.Date
	asOf  time.Time
	mu    sync.Mutex // guards the lazy indexes below
	// overrides and firstPosted are filled by prefetch.
	overrides   map[string][]events.Event
	firstPosted []civil.Date
	// cls is classify for every month, filled the first time a month is asked for.
	cls map[civil.YearMonth]*classified
	// paid indexes, for each recurring item, the past payments that match it, oldest first (see lines).
	paid map[string][]ledger.Txn
	// taxBP is the optional tax set-aside, a share of last month's self-employment income in basis points (0 when off).
	taxBP int
}

type eventRow struct {
	ev      events.Event
	payload BudgetEvent
}

// fingerprint says whether anything a recompute reads has changed: the data version, which the database bumps in the same
// transaction as any change to the tables behind it, and the calendar day at home (the month in progress depends on it).
func (s *Service) fingerprint(ctx context.Context) (string, error) {
	var n int64
	if err := s.DB.QueryRowContext(ctx, `SELECT n FROM data_version WHERE id = 1`).Scan(&n); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d|%s|%d", n, s.today(), budget.EngineVersion), nil
}

// loadCached returns the history as of the last change, loading it only when something changed. The result is shared:
// callers read it and never modify it.
func (s *Service) loadCached(ctx context.Context) (*data, error) {
	fp, err := s.fingerprint(ctx)
	if err == nil {
		s.mu.Lock()
		if s.cache != nil && s.cacheFP == fp {
			d := s.cache
			s.mu.Unlock()
			return d, nil
		}
		s.mu.Unlock()
	}
	d, err := s.loadFresh(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	if fp != "" {
		s.mu.Lock()
		s.cache, s.cacheFP = d, fp
		s.mu.Unlock()
	}
	return d, nil
}

// load reads the history; against the database itself it is the cached copy when nothing has changed.
func (s *Service) load(ctx context.Context, q events.DBTX) (*data, error) {
	if q == events.DBTX(s.DB) {
		return s.loadCached(ctx)
	}
	return s.loadFresh(ctx, q)
}

// UnreviewedIn counts the month's posted transactions waiting for review.
func (s *Service) UnreviewedIn(ctx context.Context, ym civil.YearMonth) (int, error) {
	d, err := s.loadCached(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range d.txns {
		if t.Month == ym && !t.Pending && t.ReviewedAt == nil {
			n++
		}
	}
	return n, nil
}

func (s *Service) loadFresh(ctx context.Context, q events.DBTX) (*data, error) {
	d := &data{today: s.today()}
	d.taxBP = s.taxBP(ctx, q)
	var err error
	if d.kinds, err = s.accountKinds(ctx, q); err != nil {
		return nil, err
	}
	var all []ledger.Txn
	cursor := ""
	for {
		page, err := s.Ledger.View(ctx, ledger.Filter{Limit: 0, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	for i := len(all) - 1; i >= 0; i-- { // View is newest first
		d.txns = append(d.txns, all[i])
	}
	if err = s.convertForeign(ctx, q, d); err != nil {
		return nil, err
	}
	if d.items, err = recurring.ListItems(ctx, q); err != nil {
		return nil, err
	}
	if d.links, err = recurring.Links(ctx, q); err != nil {
		return nil, err
	}
	if d.net, err = links.LoadNet(ctx, q); err != nil {
		return nil, err
	}
	if d.cfg, err = budgetcfg.Versions(ctx, q); err != nil {
		return nil, err
	}
	if d.goals, err = budgetcfg.ListGoals(ctx, q); err != nil {
		return nil, err
	}
	evs, err := events.Effective(ctx, q, events.Filter{SubjectType: SubjectMonth, Kinds: []string{KindBudgetEvent}})
	if err != nil {
		return nil, err
	}
	d.events = map[civil.YearMonth][]eventRow{}
	for _, e := range evs {
		p, err := s.Reg.Decode(e)
		if err != nil {
			return nil, err
		}
		ym, err := civil.ParseYearMonth(e.SubjectID)
		if err != nil {
			continue
		}
		d.events[ym] = append(d.events[ym], eventRow{e, *p.(*BudgetEvent)})
	}
	return d, nil
}

func (s *Service) accountKinds(ctx context.Context, q events.DBTX) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, CASE WHEN active THEN kind ELSE 'closed' END FROM accounts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, kind string
		if err = rows.Scan(&id, &kind); err != nil {
			return nil, err
		}
		out[id] = kind
	}
	return out, rows.Err()
}

// Assemble builds the engine inputs for a month from the database.
func (s *Service) Assemble(ctx context.Context, q events.DBTX, ym civil.YearMonth) (budget.MonthInputs, error) {
	d, err := s.load(ctx, q)
	if err != nil {
		return budget.MonthInputs{}, err
	}
	return s.assemble(ctx, q, d, ym)
}

func (s *Service) assemble(ctx context.Context, q events.DBTX, d *data, ym civil.YearMonth) (budget.MonthInputs, error) {
	in := budget.MonthInputs{Month: ym}
	c := s.classify(d, ym)
	in.Income, in.Outflows = c.income, c.outflows
	prev := s.classify(d, ym.Prev())
	for _, it := range prev.income {
		in.PrevIncome += it.Amount
	}
	in.Lines = s.lines(d, ym)
	in.Lines.Standing = standing(d, ym)
	if d.taxBP > 0 {
		var se money.Cents
		for _, it := range prev.income {
			if it.Type == "self_employment" {
				se += it.Amount
			}
		}
		if amt := se * money.Cents(d.taxBP) / 10000; amt > 0 {
			in.Lines.TaxSetAside = &budget.Line{ID: "tax", Label: "tax set-aside", Amount: amt}
		}
	}
	in.Lines.Savings = budgetcfg.SavingsAt(d.cfg, ym)
	ef := budgetcfg.EFAt(d.cfg, ym)
	in.Lines.EF = budget.Line{ID: "ef", Label: "emergency fund", Amount: ef.Line}
	in.EFMonths, in.EFTargetOverride = ef.Months, ef.TargetOverride
	for _, g := range d.goals {
		if line, ok := g.Line(ym); ok {
			in.Lines.Goals = append(in.Lines.Goals, line)
		}
	}
	in.Lines.Rebuild = rebuildLines(d, ym)
	for i := 1; i <= 3; i++ {
		for _, o := range s.classify(d, ym.AddMonths(-i)).outflows {
			if o.Bucket == budget.BucketSpending || o.Bucket == budget.BucketBills || o.Bucket == budget.BucketSubscriptions {
				in.TrailingOutflow[i-1] += o.Amount
			}
		}
	}

	if err := s.prefetch(ctx, q, d); err != nil {
		return in, err
	}
	for _, e := range d.overrides[ym.String()] {
		p, err := s.Reg.Decode(e)
		if err != nil {
			return in, err
		}
		cents := money.Cents(p.(*PlanOverride).Cents)
		in.PlanOverride = &cents // the latest in force wins
	}
	for _, r := range d.events[ym] {
		switch r.payload.Kind {
		case KindStandingRemoved, KindStandingAdded, KindRebuildLine, KindRebuildRemoved:
		default:
			in.Events = append(in.Events, budget.Event{ID: r.ev.ID, At: r.ev.At, Kind: budget.EventKind(r.payload.Kind), Amount: money.Cents(r.payload.Amount),
				Dest: budget.EnvelopeID(r.payload.Dest), Source: budget.EnvelopeID(r.payload.Source), Permanent: r.payload.Permanent, Ref: r.payload.Ref})
		}
	}
	in.AbsorptionCauses = s.causes(d, ym, in.Lines.Standing)
	in.Learning, in.Partial = coverageOf(d.firstPosted, ym)
	if ym == d.today.Month() {
		t := d.today
		in.Today = &t
	}
	return in, nil
}

// prefetch reads, once for all months, the two things every month's assembly needs that are not transactions: the plan
// overrides in force and the earliest transaction of each budget account. Asked month by month they were two queries
// per month, which on ten years of history was most of a recompute.
func (s *Service) prefetch(ctx context.Context, q events.DBTX, d *data) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.overrides != nil {
		return nil
	}
	evs, err := events.Effective(ctx, q, events.Filter{SubjectType: SubjectMonth, Kinds: []string{KindPlanOverride}, AsOf: d.asOf})
	if err != nil {
		return err
	}
	over := map[string][]events.Event{}
	for _, e := range evs {
		over[e.SubjectID] = append(over[e.SubjectID], e)
	}
	seen, args := "", []any(nil)
	if !d.asOf.IsZero() {
		seen, args = " AND r.first_seen_at <= $1", []any{d.asOf}
	}
	rows, err := q.QueryContext(ctx, `SELECT min(r.posted_on) FROM accounts a JOIN raw_transactions r ON r.account_id = a.id
		WHERE a.kind = 'budget' AND a.active`+seen+` GROUP BY a.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var first []civil.Date
	for rows.Next() {
		var t time.Time
		if err = rows.Scan(&t); err != nil {
			return err
		}
		first = append(first, civil.DateOf(t))
	}
	if err = rows.Err(); err != nil {
		return err
	}
	d.firstPosted, d.overrides = first, over
	return nil
}

// coverageOf says whether history reaches back far enough: learning when no budget account covers the month before ym,
// partial when only some do (S19.2).
func coverageOf(firstPosted []civil.Date, ym civil.YearMonth) (learning, partial bool) {
	prev := ym.Prev().First()
	covered := 0
	for _, e := range firstPosted {
		if !e.After(prev) {
			covered++
		}
	}
	return covered == 0, covered > 0 && covered < len(firstPosted)
}

// standing lists the permanent allocations of earlier months that are still in force.
func standing(d *data, ym civil.YearMonth) []budget.StandingLine {
	removed := map[string]bool{}
	for _, rows := range d.events {
		for _, r := range rows {
			if r.payload.Kind == KindStandingRemoved {
				removed[r.payload.Ref] = true
			}
		}
	}
	var out []budget.StandingLine
	for m, rows := range d.events {
		for _, r := range rows {
			id := strconv.FormatInt(r.ev.ID, 10)
			if r.payload.Kind == KindStandingAdded && !m.After(ym) && r.payload.Amount > 0 && !removed[id] {
				out = append(out, budget.StandingLine{ID: "standing:" + id, Label: "standing line", Amount: money.Cents(r.payload.Amount), Dest: budget.EnvelopeID(r.payload.Dest), Since: m})
				continue
			}
			if !m.Before(ym) {
				continue
			}
			if r.payload.Kind != string(budget.EvAllocation) || !r.payload.Permanent || r.payload.Amount <= 0 || budget.EnvelopeID(r.payload.Dest) == budget.EnvSpendPool || removed[id] {
				continue
			}
			out = append(out, budget.StandingLine{ID: "standing:" + id, Label: "standing line", Amount: money.Cents(r.payload.Amount), Dest: budget.EnvelopeID(r.payload.Dest), Since: m})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// rebuildLines spreads each EF withdrawal over its months, starting the month
// after the withdrawal, until the user removes it (S8).
func rebuildLines(d *data, ym civil.YearMonth) []budget.Line {
	removed := map[string]bool{}
	for _, rows := range d.events {
		for _, r := range rows {
			if r.payload.Kind == KindRebuildRemoved {
				removed[r.payload.Ref] = true
			}
		}
	}
	var out []budget.Line
	for m, rows := range d.events {
		for _, r := range rows {
			id := strconv.FormatInt(r.ev.ID, 10)
			if r.payload.Kind != KindRebuildLine || r.payload.Months < 1 || removed[id] {
				continue
			}
			first := m.Next()
			if ym.Before(first) || !ym.Before(first.AddMonths(r.payload.Months)) {
				continue
			}
			per := (money.Cents(r.payload.Amount) + money.Cents(r.payload.Months) - 1) / money.Cents(r.payload.Months)
			out = append(out, budget.Line{ID: "rebuild:" + id, Label: "rebuilding the emergency fund", Amount: per})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// matches reports whether a transaction belongs to an item: attached by hand, or
// the merchant matches and the direction fits the item's kind.
func (d *data) matches(it recurring.Item, t ledger.Txn) bool {
	if d.links[it.ID][t.ID] {
		return true
	}
	if (it.Kind == recurrence.ItemIncome) != (t.Amount > 0) {
		return false
	}
	return it.Matches(t.Description)
}

func (d *data) itemFor(t ledger.Txn, month civil.YearMonth) *recurring.Item {
	for i := range d.items {
		it := &d.items[i]
		if it.ActiveIn(month) && d.matches(*it, t) {
			return it
		}
	}
	return nil
}

type classified struct {
	income   []budget.IncomeItem
	outflows []budget.Outflow
	held     money.Cents // unreviewed deposits kept out of the plan
}

// classify returns the month's counted income and outflows (engine-semantics section 2). A transaction is evaluated
// once and lands in exactly one month, so it can count in income at most once (invariant 8). Every month is worked out
// in one pass over the transactions the first time any month is asked for, so a ten-year history costs one scan, not
// one per month.
func (s *Service) classify(d *data, ym civil.YearMonth) classified {
	d.mu.Lock()
	if d.cls == nil {
		d.cls = s.classifyAll(d)
	}
	c := d.cls[ym]
	d.mu.Unlock()
	if c != nil {
		return *c
	}
	return classified{}
}

func (s *Service) classifyAll(d *data) map[civil.YearMonth]*classified {
	all := map[civil.YearMonth]*classified{}
	seqs := map[civil.YearMonth]int64{} // outflow order within each month, in transaction order
	at := func(m civil.YearMonth) *classified {
		c := all[m]
		if c == nil {
			c = &classified{}
			all[m] = c
		}
		return c
	}
	for _, t := range d.txns {
		kind := d.kinds[t.AccountID]
		if t.Pending || t.Hidden || (kind != "budget" && kind != "tracked") {
			continue
		}
		if len(t.Splits) > 0 {
			out := at(t.Month)
			for _, p := range t.Splits {
				part := p.PartNo
				amount := p.Amount + money.Cents(d.net.Expense[links.ExpenseKey(t.ID, &part)])
				if p.Amount < 0 && amount >= 0 {
					continue // fully reimbursed
				}
				seqs[t.Month]++
				s.outflow(out, seqs[t.Month], t, kind, p.Bucket, amount, t.ID+"#"+strconv.Itoa(p.PartNo), nil)
			}
			continue
		}
		// a payment linked to expenses is not income; only an unlinked remainder is a deposit
		if linked := d.net.Payment[t.ID]; t.Amount > 0 && linked > 0 {
			t.Amount -= money.Cents(linked)
			if t.Amount <= 0 {
				continue
			}
		}
		// netting lands in the expense's own month, whenever the payment arrived
		if t.Amount < 0 {
			if net := d.net.Expense[t.ID]; net > 0 {
				t.Amount += money.Cents(net)
				if t.Amount >= 0 {
					continue
				}
			}
		}
		reviewed := t.ReviewedAt != nil
		if t.Amount > 0 && t.Bucket == "savings" && kind == "tracked" {
			// a deposit into a savings account verifies planned savings (S7)
			seqs[t.Month]++
			c := at(t.Month)
			c.outflows = append(c.outflows, budget.Outflow{ID: t.ID, Seq: seqs[t.Month], Date: t.PostedOn, Bucket: budget.BucketSavings, Amount: t.Amount})
			continue
		}
		if t.Amount > 0 || t.Bucket == "income" {
			month, counts, provisional := s.depositMonth(d, t, reviewed)
			c := at(month)
			if counts {
				c.income = append(c.income, budget.IncomeItem{ID: t.ID, Amount: t.Amount, Type: t.CategoryID, Provisional: provisional})
			} else if t.Amount > 0 && !reviewed && t.Bucket != "neutral" {
				c.held += t.Amount
			}
			continue
		}
		seqs[t.Month]++
		s.outflow(at(t.Month), seqs[t.Month], t, kind, t.Bucket, t.Amount, t.ID, d.itemFor(t, t.Month))
	}
	return all
}

// depositMonth decides whether an inflow (or a reversal) counts and in which month (S3, S4).
func (s *Service) depositMonth(d *data, t ledger.Txn, reviewed bool) (month civil.YearMonth, counts, provisional bool) {
	month = t.Month
	var item *recurring.Item
	if t.Amount > 0 {
		item = d.itemFor(t, t.Month)
		if t.MonthOverride == nil && item != nil {
			if sch, ok := item.ScheduleAt(t.PostedOn); ok && sch.IntervalApproxDays() >= 28 {
				if nominal, ok := nearestOccurrence(sch, t.PostedOn); ok {
					month, _ = civil.NominalMonth(t.PostedOn, nominal, int(sch.IntervalApproxDays()))
				}
			}
		}
	}
	switch {
	case t.Bucket == "neutral":
		return month, false, false
	case t.Amount < 0:
		// a reversal or clawback nets against the original deposit's month (S4)
		if t.Bucket != "income" {
			return month, false, false
		}
		if t.MonthOverride == nil {
			if orig, ok := originalDeposit(d, t); ok {
				month = orig.Month
			}
		}
		return month, true, false
	case t.Bucket == "income" && (reviewed || item != nil):
		return month, true, !reviewed
	case item != nil && !reviewed && t.Bucket == "":
		return month, true, true // matches a known schedule: counts provisionally
	}
	return month, false, false
}

// nearestOccurrence finds the scheduled date closest to an actual one.
func nearestOccurrence(sch recurrence.Schedule, actual civil.Date) (civil.Date, bool) {
	occ := sch.Occurrences(actual.AddDays(-12), actual.AddDays(12), nil)
	best, found := civil.Date{}, false
	bestGap := 1 << 30
	for _, o := range occ {
		gap := o.Date.DaysSince(actual)
		if gap < 0 {
			gap = -gap
		}
		if gap < bestGap {
			best, bestGap, found = o.Date, gap, true
		}
	}
	return best, found
}

func originalDeposit(d *data, rev ledger.Txn) (ledger.Txn, bool) {
	key := normalize.MerchantKey(rev.Description)
	if key == "" {
		return ledger.Txn{}, false
	}
	var best ledger.Txn
	found := false
	for _, t := range d.txns {
		if t.ID == rev.ID || t.Amount <= 0 || t.Bucket != "income" || t.Hidden || t.Pending || t.PostedOn.After(rev.PostedOn) || rev.PostedOn.DaysSince(t.PostedOn) > 120 {
			continue
		}
		if t.Amount >= -rev.Amount && normalize.MerchantKey(t.Description) == key && (!found || t.PostedOn.After(best.PostedOn)) {
			best, found = t, true
		}
	}
	return best, found
}

func (s *Service) outflow(out *classified, seq int64, t ledger.Txn, kind, bucket string, amount money.Cents, id string, item *recurring.Item) {
	if amount >= 0 || kind != "budget" {
		return // refunds and credits are netted by links (M7); tracked accounts do not spend
	}
	if bucket == "neutral" {
		return
	}
	o := budget.Outflow{ID: id, Seq: seq, Date: t.PostedOn, Amount: -amount, FromDiscretionary: t.FromDiscretionary, Unreviewed: t.ReviewedAt == nil}
	switch {
	case strings.HasPrefix(t.Type, "goal:"):
		o.Bucket, o.GoalID = budget.BucketGoalPurchase, strings.TrimPrefix(t.Type, "goal:")
	case item != nil && item.Kind != recurrence.ItemIncome:
		o.Bucket, o.LineID = budget.BucketBills, item.ID
		if item.Kind == recurrence.ItemSubscription {
			o.Bucket = budget.BucketSubscriptions
		}
	case bucket == "bills":
		o.Bucket = budget.BucketBills
	case bucket == "subscriptions":
		o.Bucket = budget.BucketSubscriptions
	case bucket == "savings":
		o.Bucket = budget.BucketSavings
	default:
		o.Bucket = budget.BucketSpending
	}
	out.outflows = append(out.outflows, o)
}

// lines builds the engine's fixed lines from recurring items (S5, S6, S19.9).
func (s *Service) lines(d *data, ym civil.YearMonth) budget.FixedLines {
	in := recurring.LineInputs{Home: s.Home, LastActual: map[string]money.Cents{}, Paid: map[string]int{}}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.paid == nil {
		d.paid = map[string][]ledger.Txn{}
		for _, it := range d.items {
			if it.Kind == recurrence.ItemIncome {
				continue
			}
			for _, t := range d.txns {
				if !t.Hidden && !t.Pending && t.Amount < 0 && d.matches(it, t) {
					d.paid[it.ID] = append(d.paid[it.ID], t)
				}
			}
		}
	}
	cutoff := ym.First()
	for _, it := range d.items {
		if it.Kind == recurrence.ItemIncome {
			continue
		}
		var lastDate civil.Date
		for _, t := range d.paid[it.ID] {
			if !t.PostedOn.Before(cutoff) {
				continue
			}
			in.Paid[it.ID]++
			if !t.PostedOn.Before(lastDate) {
				lastDate = t.PostedOn
				in.LastActual[it.ID] = t.Amount.Abs()
			}
		}
	}
	return recurring.BuildLines(d.items, ym, in)
}

// causes explains a fall in what is available, for the absorption ledger (S2, S4).
func (s *Service) causes(d *data, ym civil.YearMonth, st []budget.StandingLine) []budget.Cause {
	var out []budget.Cause
	for _, l := range st {
		out = append(out, budget.Cause{Kind: "standing_lines", Label: fmt.Sprintf("standing lines added from the raise in %s", monthName(l.Since)), Amount: l.Amount, Ref: l.ID})
	}
	last, before := s.classify(d, ym.Prev()), s.classify(d, ym.Prev().Prev())
	var a, b money.Cents
	for _, it := range last.income {
		a += it.Amount
	}
	for _, it := range before.income {
		b += it.Amount
	}
	if drop := b - a; drop > 0 {
		expected := func(m civil.YearMonth) (e money.Cents) {
			for _, it := range d.items {
				if it.Kind == recurrence.ItemIncome && it.ActiveIn(m) {
					if sch, ok := it.ScheduleAt(m.Last()); ok {
						e += it.Amount * money.Cents(sch.ExpectedCount(m, s.Home))
					}
				}
			}
			return
		}
		if expected(ym.Prev().Prev())-expected(ym.Prev()) >= drop/2 && expected(ym.Prev().Prev()) > 0 {
			out = append(out, budget.Cause{Kind: "plan_dropped_expected", Label: "the plan dropped as scheduled", Amount: drop})
		} else {
			out = append(out, budget.Cause{Kind: "plan_dropped_unexpected", Label: "a paycheck did not arrive", Amount: drop})
		}
	}
	return out
}

func monthName(ym civil.YearMonth) string {
	return strings.ToLower(ym.M.String()) + " " + strconv.Itoa(ym.Y)
}

// Held is the sum of unreviewed deposits kept out of next month's plan for a month.
func (s *Service) Held(ctx context.Context, q events.DBTX, ym civil.YearMonth) (money.Cents, error) {
	d, err := s.load(ctx, q)
	if err != nil {
		return 0, err
	}
	return s.classify(d, ym).held, nil
}
