//go:build integration

package health_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/health"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/manual"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *health.Service
	led  *ledger.Service
	rec  *recompute.Service
	acct string
	now  time.Time
}

func setup(t *testing.T) *env {
	t.Helper()
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	e := &env{t: t, db: db, led: led, now: time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)}
	e.rec = recompute.New(db, reg, led, time.UTC)
	e.rec.Now = func() time.Time { return e.now }
	e.svc = health.New(db, e.rec, manual.New(db, reg, led), time.UTC)
	e.svc.Now = func() time.Time { return e.now }
	e.acct = testkit.Account(t, db, "checking")
	return e
}

func (e *env) snapshot(at time.Time, balance int64) {
	if _, err := e.db.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1,$2,$3)`, e.acct, balance, at); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) seen(at time.Time, amount int64, desc string) string {
	var id string
	if err := e.db.QueryRow(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, first_seen_at) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, e.acct, desc+at.String(), at.Format("2006-01-02"), amount, desc, at).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func TestS19_2_NoDriftWhenTheLedgerExplainsTheBalance(t *testing.T) {
	e := setup(t)
	d1, d2 := e.now.AddDate(0, 0, -5), e.now
	e.snapshot(d1, 100000)
	e.seen(d1.Add(time.Hour), -2500, "COFFEE")
	e.seen(d1.Add(2*time.Hour), 50000, "PAYROLL")
	e.snapshot(d2, 147500)
	got, err := e.svc.Drifts(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestS19_2_DriftOnSimulatedGap(t *testing.T) {
	e := setup(t)
	d1, d2 := e.now.AddDate(0, 0, -5), e.now
	e.snapshot(d1, 100000)
	e.seen(d1.Add(time.Hour), -2500, "COFFEE")
	e.snapshot(d2, 90000) // the bank also took $75 that sofar never saw
	got, _ := e.svc.Drifts(context.Background())
	if len(got) != 1 || got[0].Difference != -7500 || got[0].Cause != health.CauseMissing {
		t.Fatalf("a transaction the bank counted never arrived: %+v", got)
	}
	// the one-tap fix is a neutral adjustment, and afterwards the books agree
	var id string
	tx, _ := e.db.Begin()
	id, err := e.svc.Reconcile(context.Background(), tx, events.ActorUser, e.acct, e.led)
	if err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	g, _ := e.led.Get(context.Background(), id)
	if g.Amount != -7500 || g.CategoryID != "excluded" || g.Bucket != "neutral" {
		t.Fatalf("a neutral adjustment that never moves the budget: %+v", g)
	}
}

func TestS19_2_DriftOnDuplicate(t *testing.T) {
	e := setup(t)
	d1, d2 := e.now.AddDate(0, 0, -5), e.now
	e.snapshot(d1, 100000)
	e.seen(d1.Add(time.Hour), -4200, "GROCERY")
	dup := e.seen(d1.Add(2*time.Hour), -4200, "GROCERY AGAIN")
	e.db.Exec(`UPDATE raw_transactions SET possible_duplicate_of = (SELECT id FROM raw_transactions WHERE description='GROCERY') WHERE id=$1`, dup)
	e.snapshot(d2, 95800) // only one of the two was real
	got, _ := e.svc.Drifts(context.Background())
	if len(got) != 1 || got[0].Difference != 4200 || got[0].Cause != health.CauseDuplicate {
		t.Fatalf("%+v", got)
	}
}

func TestS19_2_PendingExplainsADrift(t *testing.T) {
	e := setup(t)
	d1, d2 := e.now.AddDate(0, 0, -3), e.now
	e.snapshot(d1, 100000)
	e.snapshot(d2, 97760)
	if _, err := e.db.Exec(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, pending) VALUES ($1,'p','2026-10-05',-2240,'MCDONALDS',true)`, e.acct); err != nil {
		t.Fatal(err)
	}
	got, _ := e.svc.Drifts(context.Background())
	if len(got) != 1 || got[0].Cause != health.CausePending {
		t.Fatalf("%+v", got)
	}
}

func TestS19_2_AssignedVsHeldNeverChangesMath(t *testing.T) {
	e := setup(t)
	for _, m := range []string{"2026-08", "2026-09"} {
		var id string
		e.db.QueryRow(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description) VALUES ($1,$2,$3,400000,'PAYROLL') RETURNING id`, e.acct, m, m+"-01").Scan(&id)
		c := "salary"
		tx, _ := e.db.Begin()
		e.led.Apply(context.Background(), tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
		e.led.Apply(context.Background(), tx, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "")
		tx.Commit()
	}
	e.rec.Recompute(context.Background())
	var hashes [2]string
	read := func(i int) {
		rows, _ := e.db.Query(`SELECT string_agg(input_hash || state::text, ',' ORDER BY month) FROM month_snapshots`)
		rows.Next()
		rows.Scan(&hashes[i])
		rows.Close()
	}
	read(0)
	e.snapshot(e.now, 123456)
	a, err := e.svc.AssignedVsHeld(context.Background())
	if err != nil || !a.Known || a.Held != 123456 || a.Gap != a.Held-a.Assigned {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err = e.svc.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	read(1)
	if hashes[0] != hashes[1] {
		t.Fatal("looking at the gap changed a month")
	}
}

func TestS19_2_ReportCoversTheDataHealthPage(t *testing.T) {
	e := setup(t)
	e.snapshot(e.now.AddDate(0, 0, -4), -5000) // stale and negative
	e.db.Exec(`INSERT INTO account_coverage (account_id, earliest_date, gap_from, gap_to) VALUES ($1,'2026-08-01','2026-09-01','2026-09-10')`, e.acct)
	e.db.Exec(`INSERT INTO balance_snapshots (account_id, balance, available, pulled_at) VALUES ($1,100000,92000,$2)`, e.acct, e.now.AddDate(0, 0, -4).Add(time.Minute))
	e.seen(e.now, -100, "X")
	e.db.Exec(`INSERT INTO connections (access_sealed, budget_key, bridge_host, status) VALUES ('\x00','k','h','auth_failed')`)
	r, err := e.svc.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a := r.Accounts[0]
	if !a.Stale || a.GapFrom == nil || a.Earliest == nil || a.HiddenPending != 8000 || r.StaleAccounts != 1 || r.FailingConns != 1 || r.ReviewBacklog != 1 {
		t.Fatalf("%+v %+v", a, r)
	}
}

func TestS19_2_DuplicateConnectionsAreFound(t *testing.T) {
	e := setup(t)
	for _, c := range []string{"c1", "c2"} {
		if _, err := e.db.Exec(`INSERT INTO accounts (provider, connection_id, provider_account_id, name, institution, mask, kind) VALUES ('simplefin',$1,$1,'Checking (1234)','Demo CU','1234','budget')`, c); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := e.svc.Build(context.Background())
	if len(r.DuplicateConns) != 1 || len(r.DuplicateConns[0]) != 2 {
		t.Fatalf("%v", r.DuplicateConns)
	}
}
