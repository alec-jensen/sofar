package recompute

import (
	"context"
	"fmt"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
)

// Scenario kinds (S19.1 sandbox).
const (
	ScenarioLoseIncome    = "lose_income"
	ScenarioRaise         = "raise"
	ScenarioNewBill       = "new_bill"
	ScenarioBigPurchase   = "big_purchase"
	ScenarioExtraPaycheck = "extra_paycheck"
)

// Scenario is one what-if. Offset is months from the current month (0 is this month).
type Scenario struct {
	Name   string
	Kind   string
	Amount money.Cents // a monthly amount (raise, bill) or a one-time one (purchase); unused for lose_income
	Offset int
}

// MonthFigures is one projected month.
type MonthFigures struct {
	Month     civil.YearMonth
	Plan      money.Cents
	SpendBase money.Cents
	SpendLeft money.Cents
	Pot       money.Cents
	Savings   money.Cents
	EF        money.Cents
	Overspend money.Cents
}

// ScenarioResult is a baseline or a what-if over the projection window.
type ScenarioResult struct {
	Name   string
	Months []MonthFigures
}

// incomeIn sums scheduled income for a month from the recurring items.
func (s *Service) incomeIn(items []recurring.Item, ym civil.YearMonth) money.Cents {
	var total money.Cents
	for _, it := range items {
		if it.Kind != recurrence.ItemIncome || !it.ActiveIn(ym) {
			continue
		}
		sch, ok := it.ScheduleAt(ym.Last())
		if !ok {
			continue
		}
		total += money.Cents(len(sch.Occurrences(ym.First(), ym.Last(), s.Home))) * it.Amount
	}
	return total
}

func (s *Service) largestPaycheck(items []recurring.Item) money.Cents {
	var best money.Cents
	for _, it := range items {
		if it.Kind == recurrence.ItemIncome && it.Amount > best {
			best = it.Amount
		}
	}
	return best
}

// Scenarios runs the baseline and each what-if over the next `months` months in
// memory, chaining ComputeMonth from the current month's stored predecessor.
// It writes nothing, ever: the sandbox is a copy of the inputs (S19.1).
func (s *Service) Scenarios(ctx context.Context, months int, list []Scenario) ([]ScenarioResult, error) {
	if months < 1 || months > 24 {
		return nil, fmt.Errorf("recompute: months is 1 to 24")
	}
	if len(list) > 6 {
		return nil, fmt.Errorf("recompute: compare at most six scenarios")
	}
	d, err := s.load(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	cur := s.today().Month()
	var prev *budget.MonthState
	if snap, err := s.GetSnapshot(ctx, s.DB, cur.Prev()); err == nil {
		st := snap.State
		prev = &st
	}
	// trailing average spending, so a projected month carries a realistic pace
	var avg money.Cents
	var n int64
	for i := 1; i <= 3; i++ {
		var spent money.Cents
		for _, o := range s.classify(d, cur.AddMonths(-i)).outflows {
			if o.Bucket == budget.BucketSpending {
				spent += o.Amount
			}
		}
		if spent > 0 {
			avg += spent
			n++
		}
	}
	if n > 0 {
		avg /= money.Cents(n)
	}
	base, err := s.assemble(ctx, s.DB, d, cur)
	if err != nil {
		return nil, err
	}
	paycheck := s.largestPaycheck(d.items)

	run := func(name string, sc *Scenario) (ScenarioResult, error) {
		res := ScenarioResult{Name: name}
		p := prev
		for i := 0; i < months; i++ {
			ym := cur.AddMonths(i)
			in, err := s.assemble(ctx, s.DB, d, ym)
			if err != nil {
				return res, err
			}
			in.Events = append([]budget.Event(nil), in.Events...)
			in.Lines.Bills = append([]budget.Line(nil), in.Lines.Bills...)
			if i > 0 {
				// a future month: no events, spending at the trailing pace, income from schedules
				in.Events, in.Outflows, in.Income, in.Today = nil, nil, nil, nil
				in.TrailingOutflow = base.TrailingOutflow
				if i > 1 {
					// scheduled income when there is a schedule, else last month's pace
					if expected := s.incomeIn(d.items, ym.Prev()); expected > 0 {
						in.PrevIncome = expected
					} else {
						in.PrevIncome = base.PrevIncome
					}
				}
				if avg > 0 {
					in.Outflows = []budget.Outflow{{ID: "pace", Seq: 1, Date: ym.First().AddDays(14), Bucket: budget.BucketSpending, Amount: avg}}
				}
			}
			if sc != nil {
				switch sc.Kind {
				case ScenarioLoseIncome:
					if i > sc.Offset {
						in.PrevIncome = 0
					}
				case ScenarioRaise:
					if i > sc.Offset {
						in.PrevIncome += sc.Amount
					}
				case ScenarioExtraPaycheck:
					if i == sc.Offset+1 {
						in.PrevIncome += paycheck
					}
				case ScenarioNewBill:
					if i >= sc.Offset {
						in.Lines.Bills = append(in.Lines.Bills, budget.Line{ID: "scenario-bill", Label: sc.Name, Amount: sc.Amount})
					}
				case ScenarioBigPurchase:
					if i == sc.Offset {
						in.Outflows = append(append([]budget.Outflow(nil), in.Outflows...), budget.Outflow{ID: "scenario-purchase", Seq: 1 << 40, Date: ym.First().AddDays(10), Bucket: budget.BucketSpending, Amount: sc.Amount})
					}
				}
			}
			st := budget.ComputeMonth(p, in)
			res.Months = append(res.Months, MonthFigures{Month: ym, Plan: st.Plan, SpendBase: st.SpendBase, SpendLeft: st.SpendLeft, Pot: st.Pot,
				Savings: st.Envelopes[budget.EnvSavings], EF: st.Envelopes[budget.EnvEF], Overspend: st.OverspendOpen})
			stc := st
			p = &stc
		}
		return res, nil
	}
	out := make([]ScenarioResult, 0, len(list)+1)
	b, err := run("as it is", nil)
	if err != nil {
		return nil, err
	}
	out = append(out, b)
	for i := range list {
		sc := list[i]
		if sc.Offset < 0 || sc.Offset >= months {
			return nil, fmt.Errorf("recompute: a scenario starts within the window")
		}
		r, err := run(sc.Name, &sc)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
