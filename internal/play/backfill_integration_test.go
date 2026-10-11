//go:build integration

package play_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alec-jensen/sofar/internal/play"
)

func (e *env) awards() map[string]bool {
	rows, err := e.db.Query(`SELECT key FROM play_awards`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		rows.Scan(&k)
		out[k] = true
	}
	return out
}

// S19.25: turning the grove on starts from now. Badges for what was done before are an opt-in, once, and never growth.
func TestS19_25_BadgeBackfillIsOptInOnceAndNeverGrowth(t *testing.T) {
	e := setup(t, "")
	ctx := context.Background()
	e.repo.count = play.Counters{GoalsCompleted: 1, Imports: 2, MerchantsTaught: 40}
	e.repo.months = nil
	if _, err := e.svc.SetSettings(ctx, play.Settings{Level: play.LevelFull, Intensity: 2, Taper: true, TendedWeekDays: 4}); err != nil {
		t.Fatal(err)
	}
	e.at(start.AddDays(3))
	e.settle()
	if a := e.awards(); a["money_goal_done"] || a["explorer_import"] || a["teach_first"] {
		t.Fatalf("what was done before the grove was turned on earns no badge on its own: %v", a)
	}
	// something new after turning it on does
	e.repo.count.GoalsCompleted = 2
	e.settle()
	if !e.awards()["money_goal_done"] {
		t.Fatal("a goal reached since turning it on earns the badge")
	}
	before := e.growth()
	got, err := e.svc.Backfill(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := e.awards()
	if !a["explorer_import"] || !a["teach_first"] || len(got) == 0 {
		t.Fatalf("the backfill grants the earlier ones: %v %v", got, a)
	}
	if e.growth() != before {
		t.Fatal("a backfill grants badges and never growth")
	}
	if _, err = e.svc.Backfill(ctx); !errors.Is(err, play.ErrBackfilled) {
		t.Fatalf("once only: %v", err)
	}
}

func TestS19_25_BackfillRefusedWhileOff(t *testing.T) {
	e := setup(t, play.LevelOff)
	if _, err := e.svc.Backfill(context.Background()); !errors.Is(err, play.ErrBackfilled) {
		t.Fatalf("%v", err)
	}
}
