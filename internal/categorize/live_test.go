//go:build integration

package categorize_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/events"
)

// The stored suggestion is refreshed only by the nightly job. A transaction that just synced has none, and one
// whose merchant was taught a minute ago has a stale one. A one-tap confirm must record what the card shows (the
// live suggestion), not a missing or stale row (S18a: suggestions stay live until confirmed).
func TestS18a_ConfirmUsesTheLiveSuggestionNotTheStoredRow(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	// a merchant nothing knows still has to be chosen by the user
	d := e.buy("ZXQ HOLDINGS 4412", "2026-09-04", 5000, "", false)
	e.tx(func(tx *sql.Tx) {
		_, err := e.svc.Confirm(ctx, tx, events.ActorUser, categorize.ReviewInput{TxnID: d, Scope: categorize.ScopeThisTime})
		if !errors.Is(err, categorize.ErrInvalid) {
			t.Fatalf("nothing to confirm on an unknown merchant: %v", err)
		}
	})

	a := e.buy("TORCHYS TACOS #1", "2026-09-01", 1500, "", false)
	b := e.buy("TORCHYS TACOS #2", "2026-09-02", 1700, "", false)
	c := e.buy("TORCHYS TACOS #3", "2026-09-03", 1900, "", false)
	e.review(a, "dining_out", categorize.ScopeMerchant, nil)
	e.review(b, "dining_out", categorize.ScopeMerchant, nil)

	// no Refresh has run: there is no stored row for c
	var n int
	e.db.QueryRow(`SELECT count(*) FROM suggestions WHERE txn_id=$1`, c).Scan(&n)
	if n != 0 {
		t.Fatalf("setup: expected no stored suggestion, found %d", n)
	}
	var res categorize.ReviewResult
	e.tx(func(tx *sql.Tx) {
		var err error
		if res, err = e.svc.Confirm(ctx, tx, events.ActorUser, categorize.ReviewInput{TxnID: c, Scope: categorize.ScopeThisTime, SessionID: "s", DwellMS: 3000}); err != nil {
			t.Fatalf("confirming a taught merchant with no stored row: %v", err)
		}
	})
	if got, _ := e.led.Get(ctx, c); got.CategoryID != "dining_out" {
		t.Fatalf("confirm recorded %q", got.CategoryID)
	}
	var sugg, src string
	e.db.QueryRow(`SELECT suggested, source FROM label_events WHERE txn_id=$1`, c).Scan(&sugg, &src)
	if sugg != "dining_out" || src == "none" || res.LabelID == 0 {
		t.Fatalf("the label records what was suggested so first-pass accuracy is honest: %q %q", sugg, src)
	}

}
