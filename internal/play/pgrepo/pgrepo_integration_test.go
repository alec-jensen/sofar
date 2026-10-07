//go:build integration

package pgrepo_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/play"
	"github.com/alec-jensen/sofar/internal/play/pgrepo"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/testkit"
)

func seed(t *testing.T, db *sql.DB, now time.Time) (*recompute.Service, string) {
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	rec := recompute.New(db, reg, led, time.UTC)
	rec.Now = func() time.Time { return now }
	acct := testkit.Account(t, db, "checking")
	ctx := context.Background()
	add := func(date string, cents int64, desc, cat string) string {
		id := testkit.RawTxn(t, db, acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
		tx, _ := db.Begin()
		c := cat
		led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
		led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "")
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, m := range []string{"2026-08", "2026-09"} {
		add(m+"-01", 400000, "PAYROLL", "salary")
		id := add(m+"-05", -10000, "KROGER #12", "groceries")
		db.Exec(`INSERT INTO label_events (txn_id, suggested, source, final, scope, weight, dwell_ms, merchant_key, amount, label_source, at) VALUES ($1,'groceries','rule','groceries','merchant',1,3000,'kroger',10000,'user',$2)`, id, now.Add(-12*time.Hour))
	}
	db.Exec(`INSERT INTO label_events (txn_id, suggested, source, final, scope, weight, dwell_ms, merchant_key, amount, label_source, at)
		SELECT id, 'dining_out','model','groceries','merchant',3,4000,'kroger',100,'user',$1 FROM raw_transactions LIMIT 1`, now.Add(-10*time.Hour))
	if _, err := rec.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	return rec, acct
}

func snapshots(t *testing.T, db *sql.DB) map[string]string {
	rows, err := db.Query(`SELECT month::text, input_hash || '|' || state::text FROM month_snapshots ORDER BY month`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var m, s string
		rows.Scan(&m, &s)
		out[m] = s
	}
	return out
}

func TestS19_25_T2_BudgetStateIdenticalWithAndWithoutPlay(t *testing.T) {
	db := testkit.DB(t)
	now := time.Date(2026, 10, 5, 3, 0, 0, 0, time.UTC)
	rec, _ := seed(t, db, now)
	before := snapshots(t, db)
	if len(before) < 2 {
		t.Fatal("seeded months")
	}
	ctx := context.Background()
	svc := play.New(&pgrepo.Repo{DB: db}, db, time.UTC)
	svc.Now = func() time.Time { return now }
	if _, err := svc.SetSettings(ctx, play.Settings{Level: play.LevelFull, Intensity: 2, Taper: true, TendedWeekDays: 4}); err != nil {
		t.Fatal(err)
	}
	now2 := now.AddDate(0, 0, 9)
	svc.Now = func() time.Time { return now2 }
	if _, err := svc.Settle(ctx); err != nil {
		t.Fatal(err)
	}
	if o, err := svc.Get(ctx); err != nil || o.Grove == nil {
		t.Fatalf("%v %+v", err, o)
	}
	rec.Now = func() time.Time { return now }
	if _, err := rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	after := snapshots(t, db)
	for m, s := range before {
		if after[m] != s {
			t.Fatalf("month %s changed with the grove on", m)
		}
	}
	// and with play off nothing is computed at all
	svc.SetSettings(ctx, play.Settings{Level: play.LevelOff, Intensity: 2, TendedWeekDays: 4})
}

func TestS19_25_SettleRunsWithOnlySelectOnBudgetTables(t *testing.T) {
	db := testkit.DB(t)
	now := time.Date(2026, 10, 5, 3, 0, 0, 0, time.UTC)
	seed(t, db, now)
	ctx := context.Background()
	// a role that can read everything and write only the play tables
	for _, q := range []string{
		`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'play_ro') THEN CREATE ROLE play_ro NOLOGIN; END IF; END $$`, // roles belong to the cluster, so a second run finds the first one's
		`GRANT USAGE ON SCHEMA public TO play_ro`,
		`GRANT SELECT ON ALL TABLES IN SCHEMA public TO play_ro`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, `SET ROLE play_ro`); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, `DELETE FROM raw_transactions`); err == nil {
		t.Fatal("the test role must not be able to write budget tables, or this proves nothing")
	}
	if _, err = conn.ExecContext(ctx, `INSERT INTO events (actor, kind, subject_type, subject_id, payload) VALUES ('user','x','x','x','{}')`); err == nil {
		t.Fatal("nor the event log")
	}
	repo := &pgrepo.Repo{Q: conn}
	svc := play.New(repo, db, time.UTC)
	now2 := now.AddDate(0, 0, 9)
	svc.Now = func() time.Time { return now2 }
	if _, err = svc.SetSettings(ctx, play.Settings{Level: play.LevelFull, Intensity: 2, Taper: true, TendedWeekDays: 4}); err != nil {
		t.Fatal(err)
	}
	// start play earlier so the seeded days count
	db.Exec(`UPDATE play_settings SET enabled_on = '2026-09-30'`)
	res, err := svc.Settle(ctx)
	if err != nil {
		t.Fatalf("settle through a read-only role: %v", err)
	}
	if res.Days == 0 {
		t.Fatalf("%+v", res)
	}
	o, err := svc.Get(ctx)
	if err != nil || o.Fluency == nil || o.Grove == nil {
		t.Fatalf("%v %+v", err, o)
	}
	var growth int
	db.QueryRow(`SELECT coalesce(sum(growth),0) FROM play_xp_events`).Scan(&growth)
	if growth == 0 {
		t.Fatalf("the seeded labels from yesterday and the day before grew the grove: %d", growth)
	}
}

func TestS19_25_RepoFactsFromTheLedger(t *testing.T) {
	db := testkit.DB(t)
	now := time.Date(2026, 10, 5, 3, 0, 0, 0, time.UTC)
	seed(t, db, now)
	ctx := context.Background()
	r := &pgrepo.Repo{DB: db}
	today := civil.DateOf(now)
	c, err := r.Counters(ctx, today)
	if err != nil || c.MerchantsTaught != 1 || c.MistakesCaught != 1 || c.DataDays < 30 || c.LabelsLast30 != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	f, err := r.Facts(ctx, today)
	if err != nil || f.EFTargetSet {
		t.Fatalf("%+v %v", f, err)
	}
	ms, err := r.MonthHealths(ctx, civil.YearMonth{Y: 2026, M: 8}, civil.YearMonth{Y: 2026, M: 9})
	if err != nil || len(ms) != 2 || ms[0].Txns != 2 || ms[0].Unreviewed != 0 {
		t.Fatalf("%+v %v", ms, err)
	}
	d, err := r.DayTxns(ctx, now.AddDate(-1, 0, 0), now.AddDate(1, 0, 0))
	if err != nil || d.New != 4 || d.Reviewed != 4 {
		t.Fatalf("%+v %v", d, err)
	}
	acts, err := r.Actions(ctx, now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, a := range acts {
		kinds[a.Kind]++
	}
	if kinds["confirm"] != 2 || kinds["correction"] != 1 || kinds["teach_merchant"] < 1 {
		t.Fatalf("%v", kinds)
	}
}
