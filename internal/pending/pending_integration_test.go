//go:build integration

package pending_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/pending"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	led  *ledger.Service
	rec  *recompute.Service
	svc  *pending.Service
	cat  *categorize.Service
	acct string
	now  time.Time
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	e := &env{t: t, db: db, led: led, now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)}
	e.rec = recompute.New(db, reg, led, time.UTC)
	e.rec.Now = func() time.Time { return e.now }
	e.cat = categorize.New(db, led, reg)
	e.cat.Now = e.rec.Now
	e.acct = testkit.Account(t, db, "checking")
	e.svc = pending.New(db, time.UTC)
	e.svc.Now = e.rec.Now
	return e
}

func (e *env) add(date string, cents int64, desc string, pend bool) string {
	return testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc, Pending: pend})
}

func (e *env) reviewed(date string, cents int64, desc, cat string) {
	id := e.add(date, cents, desc, false)
	ctx := context.Background()
	tx, _ := e.db.Begin()
	c := cat
	e.led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
	e.led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "")
	tx.Commit()
}

func TestS19_24_PendingExcludedFromPlanAndPrompts(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.reviewed("2026-09-01", 400000, "PAYROLL", "salary")
	e.reviewed("2026-09-05", -10000, "KROGER", "groceries")
	e.reviewed("2026-10-02", -5000, "KROGER", "groceries")
	if _, err := e.rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	snap, _ := e.rec.GetSnapshot(ctx, e.db, civil.YearMonth{Y: 2026, M: 10})
	left := snap.State.SpendLeft
	// a big pending purchase and a pending deposit change nothing in the plan, and trigger no overspend
	e.add("2026-10-19", -900000, "BIG PENDING HOLD", true)
	e.add("2026-10-19", 500000, "PENDING DEPOSIT", true)
	if _, err := e.rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	snap2, _ := e.rec.GetSnapshot(ctx, e.db, civil.YearMonth{Y: 2026, M: 10})
	if snap2.State.SpendLeft != left || snap2.State.OverspendOpen != 0 || snap2.State.Income != snap.State.Income || snap2.State.InputHash != snap.State.InputHash {
		t.Fatalf("pending never touches the plan: %v vs %v", snap2.State.SpendLeft, left)
	}
}

func TestS19_24_PendingExcludedFromLearning(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-10-19", -3000, "NEW PLACE ABC", true)
	posted := e.add("2026-10-18", -2000, "OTHER SHOP", false)
	q, err := e.cat.Queue(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range q {
		if it.Txn.Pending {
			t.Fatalf("a pending item is not on the review queue, so it cannot be labelled or learned from: %+v", it)
		}
	}
	if len(q) != 1 || q[0].Txn.ID != posted {
		t.Fatalf("%+v", q)
	}
}

func TestS19_24_SafeToSpendAfterPending(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-10-19", -4500, "COFFEE ROASTERS", true)
	e.add("2026-10-19", -2500, "GAS STATION", true)
	e.add("2026-10-19", 10000, "PENDING IN", true)
	e.add("2026-10-18", -999, "A POSTED ONE", false)
	st, err := e.svc.Strip(ctx)
	if err != nil || len(st.Items) != 3 || st.Out != 7000 || st.In != 10000 {
		t.Fatalf("%+v %v", st, err)
	}
	if got := pending.SafeAfterPending(150000, st.Out); got != 143000 {
		t.Fatalf("pending money coming in is not counted on: %d", got)
	}
}

func TestS19_24_DroppedAfterPeriodAndVanishedHolds(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-10-19", -1000, "FRESH HOLD", true)
	e.add("2026-09-20", -2000, "OLD HOLD THAT NEVER POSTED", true)
	gone := e.add("2026-10-18", -3000, "HOLD THE BANK STOPPED SHOWING", true)
	e.db.Exec(`UPDATE raw_transactions SET missing_from_bank_at = now() WHERE id=$1`, gone)
	st, _ := e.svc.Strip(ctx)
	if len(st.Items) != 1 || st.Items[0].Description != "FRESH HOLD" || st.Out != 1000 {
		t.Fatalf("%+v", st)
	}
	if len(st.Dropped) != 1 || st.Dropped[0].Note == "" || len(st.Vanished) != 1 || st.Vanished[0].Note == "" {
		t.Fatalf("each leaves with a note: %+v", st)
	}
	if err := e.svc.SetDropDays(ctx, 60); err != nil {
		t.Fatal(err)
	}
	if st, _ = e.svc.Strip(ctx); len(st.Dropped) != 0 || len(st.Items) != 2 {
		t.Fatalf("the period is the owner's: %+v", st)
	}
	if e.svc.SetDropDays(ctx, 0) == nil || e.svc.SetDropDays(ctx, 99) == nil {
		t.Fatal("1 to 60 days")
	}
}

func TestS19_24_WorksWithNoPendingData(t *testing.T) {
	e := setup(t)
	st, err := e.svc.Strip(context.Background())
	if err != nil || len(st.Items) != 0 || st.Out != 0 || pending.SafeAfterPending(5000, st.Out) != 5000 {
		t.Fatalf("a bank that never returns pending items is simply an empty strip: %+v %v", st, err)
	}
}
