//go:build integration

package recompute_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
)

func counts(e *env) (ev, snaps, txns int) {
	e.db.QueryRow(`SELECT count(*) FROM events`).Scan(&ev)
	e.db.QueryRow(`SELECT count(*) FROM month_snapshots`).Scan(&snaps)
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions`).Scan(&txns)
	return
}

func TestS19_1_SandboxNeverWrites(t *testing.T) {
	e := setup(t)
	e.seed()
	if _, err := e.rec.Recompute(context.Background()); err != nil {
		t.Fatal(err)
	}
	ev, sn, tx := counts(e)
	var hashes = e.hashes()
	res, err := e.rec.Scenarios(context.Background(), 12, []recompute.Scenario{
		{Name: "lose my job", Kind: recompute.ScenarioLoseIncome, Offset: 1},
		{Name: "a raise", Kind: recompute.ScenarioRaise, Amount: 50000, Offset: 0},
		{Name: "new bill", Kind: recompute.ScenarioNewBill, Amount: 30000, Offset: 0},
		{Name: "a laptop", Kind: recompute.ScenarioBigPurchase, Amount: 120000, Offset: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 5 || len(res[0].Months) != 12 {
		t.Fatalf("a baseline and four what-ifs over twelve months: %d", len(res))
	}
	ev2, sn2, tx2 := counts(e)
	if ev != ev2 || sn != sn2 || tx != tx2 {
		t.Fatal("the sandbox wrote something")
	}
	for i, h := range e.hashes() {
		if h != hashes[i] {
			t.Fatal("a stored month changed")
		}
	}
	by := map[string]recompute.ScenarioResult{}
	for _, r := range res {
		by[r.Name] = r
	}
	base := by["as it is"].Months
	if by["a raise"].Months[3].Plan <= base[3].Plan {
		t.Fatalf("a raise raises later plans: %v vs %v", by["a raise"].Months[3].Plan, base[3].Plan)
	}
	if by["lose my job"].Months[4].Plan != 0 || base[4].Plan == 0 {
		t.Fatalf("losing income zeroes the plan from the month after: %v %v", by["lose my job"].Months[4].Plan, base[4].Plan)
	}
	if by["new bill"].Months[2].SpendBase >= base[2].SpendBase && by["new bill"].Months[2].SpendLeft >= base[2].SpendLeft {
		t.Fatal("a new bill leaves less to spend")
	}
	if by["a laptop"].Months[2].SpendLeft >= base[2].SpendLeft || by["a laptop"].Months[1].SpendLeft != base[1].SpendLeft {
		t.Fatal("a purchase only touches its own month")
	}
}

func TestS19_1_ExtraPaycheckScenario(t *testing.T) {
	e := rsetup(t)
	e.salary(400000, "2026-02", "2026-03", "2026-04", "2026-05")
	e.tx(func(tx *sql.Tx) {
		if _, err := e.items.Create(context.Background(), tx, events.ActorUser, recurring.Params{Kind: recurrence.ItemIncome, Name: "ACME PAYROLL", Amount: 200000,
			Schedule: recurrence.Schedule{Kind: recurrence.KindInterval, IntervalDays: 14, Anchor: dd("2026-05-01"), EffectiveFrom: dd("2026-01-01")}, ActiveFrom: dd("2026-01-01")}); err != nil {
			t.Fatal(err)
		}
	})
	e.rec.Recompute(context.Background())
	res, err := e.rec.Scenarios(context.Background(), 6, []recompute.Scenario{{Name: "third paycheck", Kind: recompute.ScenarioExtraPaycheck, Offset: 1}})
	if err != nil {
		t.Fatal(err)
	}
	base, extra := res[0].Months, res[1].Months
	if extra[2].Plan != base[2].Plan+200000 {
		t.Fatalf("a month with three paychecks lifts the plan that follows by one paycheck: %v vs %v", extra[2].Plan, base[2].Plan)
	}
	if extra[3].Plan != base[3].Plan || extra[1].Plan != base[1].Plan {
		t.Fatal("and only that one month")
	}
	if _, err := e.rec.Scenarios(context.Background(), 4, []recompute.Scenario{{Name: "x", Kind: recompute.ScenarioRaise, Offset: 9}}); err == nil {
		t.Fatal("a scenario starts inside the window")
	}
	if _, err := e.rec.Scenarios(context.Background(), 0, nil); err == nil {
		t.Fatal("window bounds")
	}
}
