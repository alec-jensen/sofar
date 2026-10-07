package budgetcfg

import (
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Milestone is a point along the way to a goal.
type Milestone struct {
	Percent int             `json:"percent"`
	Month   civil.YearMonth `json:"month"`
	Reached bool            `json:"reached"`
}

// Projection says when a goal finishes at its monthly amount, and when it would with a what-if.
// It is arithmetic over the goal's own settings; it never changes a plan (S19.11).
type Projection struct {
	Balance      money.Cents      `json:"balance"`
	Target       money.Cents      `json:"target"`
	Monthly      money.Cents      `json:"monthly"`
	Baseline     *civil.YearMonth `json:"baseline_finish"`
	WhatIf       *civil.YearMonth `json:"what_if_finish"`
	MonthsSooner int              `json:"months_sooner"`
	TargetDate   *civil.YearMonth `json:"target_date"`
	OnTrack      *bool            `json:"on_track"`
	Milestones   []Milestone      `json:"milestones"`
}

// monthsToReach returns how many months from now until amount is reached, or false if it never is.
func monthsToReach(have, per, goal money.Cents) (int, bool) {
	if have >= goal {
		return 0, true
	}
	if per <= 0 {
		return 0, false
	}
	return int((goal - have + per - 1) / per), true
}

// Project computes a goal's finish at its current monthly amount and with extra every month and a
// one-time lump added now, plus the months at 25, 50, 75 and 100 percent.
func (g Goal) Project(ym civil.YearMonth, balance, extra, lump money.Cents) (Projection, bool) {
	v, ok := g.At(ym)
	if !ok || v.Target <= 0 {
		return Projection{}, false
	}
	p := Projection{Balance: balance, Target: v.Target, Monthly: v.Monthly, Milestones: []Milestone{}}
	if n, ok := monthsToReach(balance, v.Monthly, v.Target); ok {
		m := ym.AddMonths(n)
		p.Baseline = &m
	}
	per := v.Monthly + extra
	if n, ok := monthsToReach(balance+lump, per, v.Target); ok {
		m := ym.AddMonths(n)
		p.WhatIf = &m
	}
	if p.Baseline != nil && p.WhatIf != nil {
		p.MonthsSooner = (p.Baseline.Y*12 + int(p.Baseline.M)) - (p.WhatIf.Y*12 + int(p.WhatIf.M))
	}
	if v.TargetDate != nil {
		if td, err := civil.ParseYearMonth(*v.TargetDate); err == nil {
			p.TargetDate = &td
			if p.Baseline != nil {
				b := !p.Baseline.After(td)
				p.OnTrack = &b
			} else {
				b := false
				p.OnTrack = &b
			}
		}
	}
	for _, pc := range []int{25, 50, 75, 100} {
		at := v.Target * money.Cents(pc) / 100
		if pc == 100 {
			at = v.Target
		}
		n, ok := monthsToReach(balance+lump, per, at)
		if !ok {
			continue
		}
		p.Milestones = append(p.Milestones, Milestone{Percent: pc, Month: ym.AddMonths(n), Reached: balance+lump >= at})
	}
	return p, true
}
