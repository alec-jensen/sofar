package recompute

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recurring"
)

// loadAsOf reads everything a recompute reads, as it stood at a time (S19.8): transactions the app had
// seen by then with the decisions made by then, budget events and plan overrides, recurring items,
// links and config versions. It writes nothing.
func (s *Service) loadAsOf(ctx context.Context, q events.DBTX, at time.Time) (*data, error) {
	d := &data{today: civil.DateOf(at.In(s.Home)), asOf: at}
	d.taxBP = s.taxBP(ctx, q)
	var err error
	if d.kinds, err = s.accountKinds(ctx, q); err != nil {
		return nil, err
	}
	txns, err := s.Ledger.ViewAsOf(ctx, at)
	if err != nil {
		return nil, err
	}
	// ViewAsOf is newest first like View; the engine wants oldest first
	sort.SliceStable(txns, func(i, j int) bool {
		if txns[i].PostedOn != txns[j].PostedOn {
			return txns[i].PostedOn.Before(txns[j].PostedOn)
		}
		return txns[i].ID < txns[j].ID
	})
	d.txns = txns
	if err = s.convertForeign(ctx, q, d); err != nil {
		return nil, err
	}
	if d.items, err = recurring.ListItemsAsOf(ctx, q, at); err != nil {
		return nil, err
	}
	if d.links, err = recurring.Links(ctx, q); err != nil {
		return nil, err
	}
	if d.net, err = links.LoadNetAsOf(ctx, q, at); err != nil {
		return nil, err
	}
	if d.cfg, err = budgetcfg.VersionsAsOf(ctx, q, at); err != nil {
		return nil, err
	}
	if d.goals, err = budgetcfg.ListGoalsAsOf(ctx, q, at); err != nil {
		return nil, err
	}
	evs, err := events.Effective(ctx, q, events.Filter{SubjectType: SubjectMonth, Kinds: []string{KindBudgetEvent}, AsOf: at})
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

// AsOf computes a month the way the app would have shown it at a past time, walking every month from the
// first one with data. It reads the event log and the timestamps on what was recorded, and writes nothing.
// What it cannot know (the bank's later edits to a row, a goal edited since) is today's.
func (s *Service) AsOf(ctx context.Context, ym civil.YearMonth, at time.Time) (budget.MonthState, error) {
	var zero budget.MonthState
	if at.After(s.Now()) {
		return zero, fmt.Errorf("recompute: that time has not happened yet")
	}
	d, err := s.loadAsOf(ctx, s.DB, at)
	if err != nil {
		return zero, err
	}
	if len(d.txns) == 0 {
		return zero, fmt.Errorf("recompute: there was no data yet at that time")
	}
	first := civil.YearMonth{}
	for i, t := range d.txns {
		m := t.PostedOn.Month()
		if t.TransactedOn != nil && t.TransactedOn.Month().Before(m) {
			m = t.TransactedOn.Month()
		}
		if i == 0 || m.Before(first) {
			first = m
		}
	}
	if ym.Before(first) {
		return zero, fmt.Errorf("recompute: there was no data for that month yet at that time")
	}
	if d.today.Month().Before(ym) {
		return zero, fmt.Errorf("recompute: that month had not started at that time")
	}
	var prev *budget.MonthState
	for m := first; !ym.Before(m); m = m.Next() {
		in, err := s.assemble(ctx, s.DB, d, m)
		if err != nil {
			return zero, err
		}
		st := budget.ComputeMonth(prev, in)
		prev = &st
	}
	return *prev, nil
}

// Change is one number that differs between two states of a month.
type Change struct {
	Field string      `json:"field"`
	Label string      `json:"label"`
	Then  money.Cents `json:"then"`
	Now   money.Cents `json:"now"`
}

// Diff lists the headline numbers that differ between a past state and a later one.
func Diff(then, now budget.MonthState) []Change {
	rows := []struct {
		f, label string
		a, b     money.Cents
	}{
		{"plan", "plan", then.Plan, now.Plan},
		{"fixed", "fixed costs", then.Fixed, now.Fixed},
		{"spend_base", "spend base", then.SpendBase, now.SpendBase},
		{"pot", "uncategorized", then.Pot, now.Pot},
		{"pot_unallocated", "still uncategorized", then.PotUnallocated, now.PotUnallocated},
		{"overcommitted", "overcommitted", then.Overcommitted, now.Overcommitted},
		{"spend_left", "safe to spend", then.SpendLeft, now.SpendLeft},
		{"per_day", "per day", then.PerDay, now.PerDay},
		{"overspend_open", "overspend", then.OverspendOpen, now.OverspendOpen},
		{"income", "income", then.Income, now.Income},
		{"savings_planned", "savings planned", then.SavingsPlanned, now.SavingsPlanned},
		{"savings_verified", "savings verified", then.SavingsVerified, now.SavingsVerified},
		{"ef_target", "emergency fund target", then.EFTarget, now.EFTarget},
	}
	var out []Change
	for _, r := range rows {
		if r.a != r.b {
			out = append(out, Change{Field: r.f, Label: r.label, Then: r.a, Now: r.b})
		}
	}
	return out
}
