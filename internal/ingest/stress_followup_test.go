//go:build integration

package ingest_test

import (
	"context"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/provider"
)

// A settled row with no usable date is filed under the day it first arrived and stays there: the next pull,
// a day later, must not move it (and with it, possibly across a month boundary).
func TestS11_Stress_UnusableDateDoesNotDriftFromDayToDay(t *testing.T) {
	e := setup(t)
	bad := provider.Txn{ProviderID: "nodate", Posted: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), Amount: money.Cents(-900), Description: "MYSTERY", Payee: "P"}
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{bad}})
	posted := func() string {
		var d string
		if err := e.db.QueryRow(`SELECT posted_on::text FROM raw_transactions WHERE provider_txn_id='nodate'`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := posted()
	for i := 0; i < 40; i++ { // long enough to cross a month end
		e.now = e.now.Add(24 * time.Hour)
		e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{bad}})
	}
	if got := posted(); got != first {
		t.Fatalf("a row with no usable date moved from %s to %s as the days passed", first, got)
	}
}

// Rows that are left out are counted, and distinct rows are never merged by accident.
func TestS11_Stress_LeftOutRowsAreCounted(t *testing.T) {
	e := setup(t)
	res, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{{Account: acct("a1"), Txns: []provider.Txn{
		tx("same", 3, -100, "COFFEE"), tx("same", 3, -100, "COFFEE"), tx("", 4, -200, "NO ID"), tx("", 5, -300, "ALSO NO ID"), tx("fine", 6, -400, "TEA")}}}, RequestedPending: true},
		ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Inserted != 2 || res.Skipped != 3 {
		t.Fatalf("two kept, one repeat and two without ids reported as left out: %+v", res)
	}
}
