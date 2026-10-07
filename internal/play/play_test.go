package play

import (
	"strings"
	"testing"

	"github.com/alec-jensen/sofar/internal/civil"
)

func TestS19_25_T9_CopyLint(t *testing.T) {
	for _, s := range AllCopy() {
		if bad := Lint(s); len(bad) > 0 {
			t.Errorf("%q: %v", s, bad)
		}
	}
	for _, bad := range []string{"you failed to review", "streak broken", "you lost your streak", "you are behind", "a missed week", "well done!", "Great job"} {
		if len(Lint(bad)) == 0 {
			t.Errorf("%q should not pass the lint", bad)
		}
	}
}

func TestS19_25_QuestsNeverSuggestRestriction(t *testing.T) {
	f := Facts{PotUnallocated: 5000, OverdueReceivables: 1, UnresolvedDrift: 1, UnreviewedOld: 3, NewMerchants: 6, Subscriptions: 4, PossibleMistakes: 1}
	got := opportunities(f, Counters{})
	if len(got) == 0 {
		t.Fatal("real opportunities make quests")
	}
	for kind, title := range QuestTitles {
		for _, w := range []string{"spend less", "cut", "no ", "limit", "budget", "save more", "stop", "avoid", "skip"} {
			if strings.Contains(" "+title+" ", w) && w != "no " {
				t.Errorf("%s: %q asks for restraint", kind, title)
			}
		}
	}
	if len(opportunities(Facts{EFTargetSet: true}, Counters{})) != 0 {
		t.Fatal("nothing to do, nothing suggested")
	}
}

func TestS19_25_LevelsFollowTheThresholds(t *testing.T) {
	for xp, want := range map[int]int{0: 0, 99: 0, 100: 1, 299: 1, 300: 2, 6000: 6, 48000: 9, 99999: 9} {
		if got, _ := LevelFor(xp); got != want {
			t.Errorf("%d: %d", xp, got)
		}
	}
	if _, next := LevelFor(150); next != 300 {
		t.Fatal(next)
	}
	if _, next := LevelFor(50000); next != 0 {
		t.Fatal("the top has no next")
	}
}

func TestS19_25_T7_HiddenShareWithholdsCleanBooks(t *testing.T) {
	ok := MonthHealth{Month: civil.YearMonth{Y: 2026, M: 9}, Txns: 100, Hidden: 5}
	if !CleanBooks(ok) {
		t.Fatal("a tidy month with an ordinary hidden share earns it")
	}
	if CleanBooks(MonthHealth{Txns: 60, Hidden: 40}) {
		t.Fatal("hiding 40% of the month is not tidying: withheld")
	}
	if CleanBooks(MonthHealth{Txns: 100, Unreviewed: 1}) || CleanBooks(MonthHealth{Txns: 100, Drift: true}) || CleanBooks(MonthHealth{Txns: 4}) {
		t.Fatal("unreviewed, drift and tiny months do not")
	}
}

func TestS19_25_T8_GoalCompleteMatureTreeAndAward(t *testing.T) {
	f := Facts{Goals: []Goal{{ID: "a", Name: "laptop", Percent: 100, Done: true}, {ID: "b", Name: "trip", Percent: 40, Borrowed: true}, {ID: "c", Name: "old", Percent: 20, Abandoned: true}, {ID: "d", Name: "new", Percent: 5}}}
	g := BuildGrove(f, Counters{GoalsCompleted: 1}, State{TendedWeeks: 3}, 120, civil.Date{Y: 2026, M: 10, D: 5})
	stages := map[string]string{}
	var plaque string
	for _, tr := range g.Trees {
		stages[tr.ID] = tr.Stage
		if tr.Plaque != "" {
			plaque = tr.Plaque
		}
	}
	if stages["a"] != "mature" || plaque != "laptop" || stages["b"] != "pruned" || stages["c"] != "wild" || stages["d"] != "sprout" {
		t.Fatalf("%v plaque %q", stages, plaque)
	}
	if g.Season != "autumn" || g.Level != 1 || g.Ring != 3 {
		t.Fatalf("%+v", g)
	}
	var def AwardDef
	for _, d := range AwardDefs {
		if d.Key == "money_goal_done" {
			def = d
		}
	}
	if !def.Earned(AwardFacts{Counters: Counters{GoalsCompleted: 1}}) {
		t.Fatal("a completed goal earns its award")
	}
	if strings.Contains(g.Text, "fail") || strings.Contains(strings.ToLower(g.Text), "lost") || len(Lint(g.Text)) > 0 {
		t.Fatalf("the screen reader text follows the copy rules: %q", g.Text)
	}
}

func TestS19_25_FluencyTiers(t *testing.T) {
	for _, c := range []struct {
		acc  int
		want string
	}{{50, "learning"}, {70, "getting"}, {85, "good"}, {90, "fluent"}, {95, "native"}} {
		got := FluencyOf(Counters{LabelsLast30: 100, AcceptedLast30: c.acc})
		if got.Tier != c.want || got.Accuracy != c.acc {
			t.Errorf("%d: %+v", c.acc, got)
		}
	}
	if f := FluencyOf(Counters{LabelsLast30: 5, AcceptedLast30: 5}); f.Tier != "learning" || f.Accuracy != -1 {
		t.Fatalf("too few labels to say: %+v", f)
	}
}

func TestS19_25_WeekStartIsMondayAndDSTSafe(t *testing.T) {
	for _, d := range []civil.Date{{Y: 2026, M: 3, D: 8}, {Y: 2026, M: 3, D: 9}, {Y: 2026, M: 11, D: 1}, {Y: 2026, M: 11, D: 2}} {
		ws := weekStart(d)
		if ws.Weekday().String() != "Monday" || d.DaysSince(ws) < 0 || d.DaysSince(ws) > 6 {
			t.Errorf("%v -> %v", d, ws)
		}
	}
}
