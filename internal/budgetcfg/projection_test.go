package budgetcfg

import (
	"testing"

	"github.com/alec-jensen/sofar/internal/civil"
)

func TestS19_11_GoalProjectionWhatIfAndMilestones(t *testing.T) {
	td := "2027-03"
	g := Goal{ID: "g", Name: "laptop", Versions: []GoalVersion{{From: "2026-01", Target: 200000, Monthly: 20000, TargetDate: &td}}}
	ym := civil.YearMonth{Y: 2026, M: 10}
	p, ok := g.Project(ym, 40000, 0, 0)
	if !ok || p.Baseline == nil || p.Baseline.String() != "2027-06" {
		t.Fatalf("(2000 - 400) / 200 = 8 months from october: %+v", p)
	}
	if p.OnTrack == nil || *p.OnTrack {
		t.Fatal("june is after the march target")
	}
	w, _ := g.Project(ym, 40000, 10000, 30000)
	if w.WhatIf == nil || w.WhatIf.String() != "2027-03" || w.MonthsSooner != 3 {
		t.Fatalf("an extra $100 a month and $300 now: (2000-700)/300 = 5 months: %+v", w)
	}
	var fifty *Milestone
	for i := range w.Milestones {
		if w.Milestones[i].Percent == 25 && !w.Milestones[i].Reached {
			t.Fatal("700 of 2000 is past a quarter")
		}
		if w.Milestones[i].Percent == 50 {
			fifty = &w.Milestones[i]
		}
	}
	if fifty == nil || fifty.Month.String() != "2026-11" || fifty.Reached {
		t.Fatalf("%+v", w.Milestones)
	}
	if none, _ := (Goal{Versions: []GoalVersion{{From: "2026-01", Target: 1000}}}).Project(ym, 0, 0, 0); none.Baseline != nil {
		t.Fatal("no monthly amount, no finish date")
	}
	if _, ok := (Goal{}).Project(ym, 0, 0, 0); ok {
		t.Fatal("no version in force")
	}
}
