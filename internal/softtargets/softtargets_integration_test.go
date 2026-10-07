//go:build integration

package softtargets_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/reports"
	"github.com/alec-jensen/sofar/internal/softtargets"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	led  *ledger.Service
	rec  *recompute.Service
	svc  *softtargets.Service
	acct string
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	rec := recompute.New(db, reg, led, time.UTC)
	now := func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	rec.Now = now
	rep := reports.New(db, rec, time.UTC)
	rep.Now = now
	e := &env{t: t, db: db, led: led, rec: rec, acct: testkit.Account(t, db, "checking")}
	e.svc = softtargets.New(db, rep, time.UTC)
	e.svc.Now = now
	return e
}

func (e *env) add(date string, cents int64, desc, cat string, tags ...string) {
	id := testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
	ctx := context.Background()
	tx, _ := e.db.Begin()
	c := cat
	e.led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
	e.led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "")
	if len(tags) > 0 {
		e.led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetTags, ledger.SetTags{TxnID: id, Tags: tags}, "")
	}
	tx.Commit()
}

func snapshots(db *sql.DB) map[string]string {
	rows, _ := db.Query(`SELECT month::text, input_hash || state::text FROM month_snapshots ORDER BY month`)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var m, s string
		rows.Scan(&m, &s)
		out[m] = s
	}
	return out
}

func TestS19_23_ProgressHistoryAndSuggestedTarget(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for _, m := range []string{"2026-07", "2026-08", "2026-09"} {
		e.add(m+"-05", -30000, "KROGER", "groceries")
	}
	e.add("2026-10-03", -42000, "KROGER", "groceries")
	e.add("2026-10-05", -9000, "UBER", "auto_transit", "work")
	tg, err := e.svc.Create(ctx, "category", "groceries", "monthly", 50000, 80)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := e.svc.Create(ctx, "tag", "Work", "rolling30", 10000, 90)
	l, err := e.svc.List(ctx)
	if err != nil || len(l) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	g := l[0]
	if g.ID != tg.ID || g.Spent != 42000 || g.Pct != 84 || !g.Alert || g.Suggested != 30000 || len(g.History) != 6 {
		t.Fatalf("84%% of $500 is past the 80%% alert; the trailing three months averaged $300: %+v", g)
	}
	if w := l[1]; w.ID != tag.ID || w.Spent != 9000 || w.Pct != 90 || !w.Alert || w.Ref != "work" {
		t.Fatalf("%+v", w)
	}
	if v, err := e.svc.Suggest(ctx, "category", "groceries"); err != nil || v != 30000 {
		t.Fatalf("%d %v", v, err)
	}
	if _, err = e.svc.Create(ctx, "mood", "x", "monthly", 100, 90); err == nil {
		t.Fatal("scope")
	}
	if _, err = e.svc.Create(ctx, "category", "x", "yearly", 100, 90); err == nil {
		t.Fatal("period")
	}
	if err = e.svc.Delete(ctx, tg.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ = e.svc.List(ctx); len(l) != 1 {
		t.Fatal("deleted")
	}
}

func TestS19_23_SoftTargetsNeverChangeMath(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-08-01", 400000, "PAYROLL", "salary")
	e.add("2026-09-01", 400000, "PAYROLL", "salary")
	e.add("2026-09-05", -50000, "KROGER", "groceries")
	e.add("2026-10-05", -60000, "KROGER", "groceries")
	if _, err := e.rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	before := snapshots(e.db)
	if len(before) < 3 {
		t.Fatal("months")
	}
	for _, c := range [][3]string{{"category", "groceries", "monthly"}, {"group", "food & dining", "monthly"}, {"tag", "trip", "rolling30"}} {
		if _, err := e.svc.Create(ctx, c[0], c[1], c[2], 1000, 10); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.svc.List(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	after := snapshots(e.db)
	for m, s := range before {
		if after[m] != s {
			t.Fatalf("month %s changed when soft targets were added: they must never be an input to the plan", m)
		}
	}
}
