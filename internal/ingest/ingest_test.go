//go:build integration

package ingest_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	led  *ledger.Service
	svc  *ingest.Service
	conn string
	now  time.Time
}

func setup(t *testing.T) *env {
	t.Helper()
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	e := &env{t: t, db: db, led: led, now: time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)}
	e.svc = ingest.New(db, reg, time.UTC)
	e.svc.Now = func() time.Time { return e.now }
	if err := db.QueryRow(`INSERT INTO connections (access_sealed, budget_key, bridge_host) VALUES ('\x00', 'k', 'x') RETURNING id`).Scan(&e.conn); err != nil {
		t.Fatal(err)
	}
	return e
}

func day(n int) time.Time { return time.Date(2026, 9, 1, 15, 0, 0, 0, time.UTC).AddDate(0, 0, n) }

func acct(id string) provider.Account {
	bal := money.Cents(100000)
	return provider.Account{ProviderID: id, ConnID: "c1", Name: "Checking (1234)", Institution: "Demo CU", Currency: "USD", Balance: &bal}
}

func tx(id string, d int, cents int64, desc string) provider.Txn {
	return provider.Txn{ProviderID: id, Posted: day(d), Amount: money.Cents(cents), Description: desc, Payee: "Payee"}
}

func (e *env) apply(full bool, batch ...provider.AccountBatch) ingest.Result {
	e.t.Helper()
	res, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: batch, RequestedPending: true}, ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: full})
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func (e *env) rows() map[string]string {
	rs, err := e.db.Query(`SELECT provider_txn_id, concat_ws('|', id::text, posted_on::text, amount, description, payee, pending, coalesce(missing_from_bank_at::text,''), coalesce(retired_at::text,''), coalesce(possible_duplicate_of::text,'')) FROM raw_transactions`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rs.Close()
	out := map[string]string{}
	for rs.Next() {
		var k, v string
		rs.Scan(&k, &v)
		out[k] = v
	}
	return out
}

func (e *env) idOf(pid string) string {
	var id string
	if err := e.db.QueryRow(`SELECT id FROM raw_transactions WHERE provider_txn_id=$1`, pid).Scan(&id); err != nil {
		e.t.Fatalf("%s: %v", pid, err)
	}
	return id
}

func (e *env) label(id, category string) {
	e.t.Helper()
	t, _ := e.db.Begin()
	defer t.Rollback()
	if _, err := e.led.Apply(context.Background(), t, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &category}, ""); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.led.Apply(context.Background(), t, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, ""); err != nil {
		e.t.Fatal(err)
	}
	t.Commit()
}

func (e *env) category(id string) string {
	g, err := e.led.Get(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return g.CategoryID
}

func TestA9_Inv11_SamePullTwiceIdenticalLedger(t *testing.T) {
	e := setup(t)
	rapid.Check(t, func(rt *rapid.T) {
		if _, err := e.db.Exec(`DELETE FROM link_events; DELETE FROM links; DELETE FROM txn_id_aliases; DELETE FROM account_coverage; DELETE FROM balance_snapshots; DELETE FROM events; DELETE FROM raw_transactions; DELETE FROM accounts`); err != nil {
			rt.Fatal(err)
		}
		n := rapid.IntRange(0, 25).Draw(rt, "n")
		var txs []provider.Txn
		for i := 0; i < n; i++ {
			t := tx(fmt.Sprintf("id-%d", i), rapid.IntRange(0, 30).Draw(rt, "day"), int64(rapid.IntRange(-9000, 9000).Draw(rt, "cents")), rapid.SampledFrom([]string{"COFFEE", "GROCERY STORE", "ACME PAYROLL", "SHELL OIL 55"}).Draw(rt, "desc"))
			t.Pending = rapid.IntRange(0, 9).Draw(rt, "pend") == 0
			if t.Pending {
				t.Posted = time.Time{}
			}
			txs = append(txs, t)
		}
		batch := provider.AccountBatch{Account: acct("a1"), Txns: txs}
		e.apply(true, batch)
		first := e.rows()
		second := e.apply(true, batch)
		after := e.rows()
		if second.Inserted+second.Updated+second.Healed+second.Posted+second.Retired+second.Vanished+second.BankEdits != 0 {
			rt.Fatalf("the same pull again changes nothing: %+v", second)
		}
		if len(first) != len(after) {
			rt.Fatalf("%d rows vs %d", len(first), len(after))
		}
		for k, v := range first {
			if after[k] != v {
				rt.Fatalf("row %s changed: %s vs %s", k, v, after[k])
			}
		}
	})
}

func TestS11_IdRotationHealKeepsOverlay(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("old-1", 3, -2500, "GROCERY STORE"), tx("keep", 4, -100, "COFFEE")}})
	id := e.idOf("old-1")
	e.label(id, "groceries")
	// the bank rotates the id and no longer returns the old one
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("new-1", 3, -2500, "GROCERY STORE"), tx("keep", 4, -100, "COFFEE")}})
	if res.Healed != 1 || res.Inserted != 0 {
		t.Fatalf("healed, not duplicated: %+v", res)
	}
	if e.idOf("new-1") != id || e.category(id) != "groceries" {
		t.Fatal("the row and its overlay were kept")
	}
	var n int
	e.db.QueryRow(`SELECT count(*) FROM txn_id_aliases WHERE old_id='old-1' AND new_id='new-1'`).Scan(&n)
	if n != 1 || len(e.rows()) != 2 {
		t.Fatalf("an alias remembers the old id: %d, rows %d", n, len(e.rows()))
	}
	// the old id coming back later still resolves to the same row
	res = e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("old-1", 3, -2500, "GROCERY STORE")}})
	if res.Inserted != 0 || len(e.rows()) != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestS11_IdRotationNotHealedWhenOldIdStillReturned(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY STORE")}})
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY STORE"), tx("b", 3, -2500, "GROCERY STORE")}})
	if res.Healed != 0 || res.Inserted != 1 || res.Duplicates != 1 {
		t.Fatalf("two real purchases, the second flagged as a possible duplicate: %+v", res)
	}
	var dup sql.NullString
	e.db.QueryRow(`SELECT possible_duplicate_of::text FROM raw_transactions WHERE provider_txn_id='b'`).Scan(&dup)
	if !dup.Valid || dup.String != e.idOf("a") {
		t.Fatalf("flagged, never merged: %+v", dup)
	}
}

func TestS11_BankEditKeepsCategory(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY STORE #12")}})
	id := e.idOf("a")
	e.label(id, "groceries")
	edited := tx("a", 3, -2750, "GROCERY STORE #12 ADJUSTED")
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{edited}})
	if res.Updated != 1 || res.BankEdits != 1 {
		t.Fatalf("%+v", res)
	}
	g, _ := e.led.Get(context.Background(), id)
	if g.Amount != -2750 || g.Description != "GROCERY STORE #12 ADJUSTED" || g.CategoryID != "groceries" || g.ReviewedAt == nil {
		t.Fatalf("the bank's columns changed in place and the user's decisions stayed: %+v", g)
	}
	var evs int
	e.db.QueryRow(`SELECT count(*) FROM events WHERE kind='ingest.bank_edit' AND subject_id=$1`, id).Scan(&evs)
	if evs != 1 {
		t.Fatal("the change is logged with old and new values")
	}
}

func TestS11_VanishedFlaggedNotDeleted(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY"), tx("b", 4, -100, "COFFEE")}})
	id := e.idOf("a")
	e.label(id, "groceries")
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("b", 4, -100, "COFFEE")}})
	if res.Vanished != 1 {
		t.Fatalf("%+v", res)
	}
	g, err := e.led.Get(context.Background(), id)
	if err != nil || !g.MissingFromBank || g.CategoryID != "groceries" {
		t.Fatalf("kept and flagged, never deleted: %+v %v", g, err)
	}
	// a pull that was not a complete window flags nothing
	e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{}})
	if g, _ = e.led.Get(context.Background(), e.idOf("b")); g.MissingFromBank {
		t.Fatal("an incomplete window proves nothing")
	}
	// and it comes back when the bank returns it
	res = e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY"), tx("b", 4, -100, "COFFEE")}})
	if g, _ = e.led.Get(context.Background(), id); g.MissingFromBank || res.Returned != 1 {
		t.Fatalf("%+v %+v", g, res)
	}
}

func pendingTx(id string, d int, cents int64, desc string) provider.Txn {
	return provider.Txn{ProviderID: id, Amount: money.Cents(cents), Description: desc, Pending: true, TransactedAt: day(d)}
}

func TestS19_24_PendingReconcilesOnPostWithTip(t *testing.T) {
	e := setup(t)
	e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{pendingTx("p-1", 10, -2000, "MCDONALDS F1234")}})
	id := e.idOf("p-1")
	e.label(id, "dining_out")
	// a link on the pending row, larger than the final posted amount will allow later
	var pay string
	e.db.QueryRow(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description) SELECT account_id, 'venmo', '2026-09-11', 1500, 'VENMO' FROM raw_transactions WHERE id=$1 RETURNING id`, id).Scan(&pay)
	e.db.Exec(`INSERT INTO links (payment_txn_id, expense_txn_id, amount, state, created_by) VALUES ($1,$2,1000,'tentative','user')`, pay, id)
	// it posts two days later under a new id with a tip
	posted := tx("t-9", 12, -2300, "MCDONALDS F1234")
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{posted}})
	if res.Posted != 1 || res.Inserted != 0 {
		t.Fatalf("the pending row became the posted row: %+v", res)
	}
	if e.idOf("t-9") != id {
		t.Fatal("same row, so the label, suggestion and links carried over")
	}
	g, _ := e.led.Get(context.Background(), id)
	if g.Pending || g.Amount != -2300 || g.CategoryID != "dining_out" || g.ReviewedAt == nil || g.PostedOn.String() != "2026-09-13" {
		t.Fatalf("%+v", g)
	}
	var lamt int64
	var state string
	e.db.QueryRow(`SELECT amount, state FROM links WHERE expense_txn_id=$1`, id).Scan(&lamt, &state)
	if lamt != 1000 || state != "tentative" {
		t.Fatalf("the link rode along: %d %s", lamt, state)
	}
	if len(e.rows()) != 2 {
		t.Fatalf("no extra rows: %v", e.rows())
	}
	// a posted amount that is too different is not the same purchase
	e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{pendingTx("p-2", 20, -2000, "TACO PLACE")}})
	res = e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("t-10", 21, -9000, "TACO PLACE")}})
	if res.Posted != 0 || res.Inserted != 1 {
		t.Fatalf("a different amount is a different purchase: %+v", res)
	}
}

func TestS19_24_PendingLinkShrinksWhenPostedAmountIsSmaller(t *testing.T) {
	e := setup(t)
	e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{pendingTx("p-1", 10, -2000, "DINER")}})
	id := e.idOf("p-1")
	var pay string
	e.db.QueryRow(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description) SELECT account_id, 'venmo', '2026-09-11', 1900, 'VENMO' FROM raw_transactions WHERE id=$1 RETURNING id`, id).Scan(&pay)
	e.db.Exec(`INSERT INTO links (payment_txn_id, expense_txn_id, amount, state, created_by) VALUES ($1,$2,1900,'tentative','user')`, pay, id)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("t-1", 11, -1700, "DINER")}})
	var lamt int64
	e.db.QueryRow(`SELECT amount FROM links WHERE expense_txn_id=$1`, id).Scan(&lamt)
	if lamt != 1700 {
		t.Fatalf("a link never exceeds its expense: %d", lamt)
	}
}

func TestS19_24_PendingNeverPostsIsRetiredAfterTheDropPeriod(t *testing.T) {
	e := setup(t)
	e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{pendingTx("p-1", 10, -2000, "GONE")}})
	id := e.idOf("p-1")
	if res := e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{}}); res.Retired != 0 {
		t.Fatal("not yet")
	}
	e.db.Exec(`UPDATE raw_transactions SET first_seen_at = $1`, e.now.AddDate(0, 0, -15))
	if res := e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{}}); res.Retired != 1 {
		t.Fatalf("%+v", res)
	}
	if _, err := e.led.Get(context.Background(), id); err == nil {
		t.Fatal("a retired pending row is out of the ledger")
	}
	var reason string
	e.db.QueryRow(`SELECT retired_reason FROM raw_transactions WHERE id=$1`, id).Scan(&reason)
	if reason != "never_posted" {
		t.Fatal(reason)
	}
}

func TestS13_RelinkMapsByInstitutionNameMask(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("old-acct"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY")}})
	var oldID string
	e.db.QueryRow(`SELECT id FROM accounts`).Scan(&oldID)
	// the owner re-links: a new connection and new ids, same institution, name and mask
	if err := e.db.QueryRow(`INSERT INTO connections (access_sealed, budget_key, bridge_host) VALUES ('\x00', 'k2', 'x') RETURNING id`).Scan(&e.conn); err != nil {
		t.Fatal(err)
	}
	res := e.apply(true, provider.AccountBatch{Account: acct("new-acct"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY"), tx("b", 4, -100, "COFFEE")}})
	var n int
	e.db.QueryRow(`SELECT count(*) FROM accounts`).Scan(&n)
	if n != 1 || res.Inserted != 1 {
		t.Fatalf("history merged rather than duplicated: accounts %d %+v", n, res)
	}
	var id, pid string
	e.db.QueryRow(`SELECT id, provider_account_id FROM accounts`).Scan(&id, &pid)
	if id != oldID || pid != "new-acct" {
		t.Fatalf("same account, new provider id: %s %s", id, pid)
	}
	// an account with another mask is a different account
	other := acct("other")
	other.Name = "Checking (9999)"
	e.apply(true, provider.AccountBatch{Account: other})
	e.db.QueryRow(`SELECT count(*) FROM accounts`).Scan(&n)
	if n != 2 {
		t.Fatalf("%d", n)
	}
}

func TestS11_HiddenNeverReimported(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY")}})
	id := e.idOf("a")
	t1, _ := e.db.Begin()
	if _, err := e.led.Apply(context.Background(), t1, events.ActorUser, id, ledger.KindHide, ledger.Hide{TxnID: id}, ""); err != nil {
		t.Fatal(err)
	}
	t1.Commit()
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY")}})
	if res.Skipped != 1 || res.Inserted != 0 || len(e.rows()) != 1 {
		t.Fatalf("a hidden transaction is never imported again: %+v", res)
	}
}

func TestS15_PartialFailureKeepsSuccessfulAccounts(t *testing.T) {
	e := setup(t)
	b := provider.Batch{
		Accounts: []provider.AccountBatch{
			{Account: acct("good"), Txns: []provider.Txn{tx("g1", 3, -100, "COFFEE")}},
			{Account: acct("bad"), Txns: []provider.Txn{tx("b1", 3, -100, "COFFEE")}},
		},
		Errors: []provider.ProviderError{{Code: "act.fail", Kind: provider.KindAccount, AccountID: "bad", Message: "x"}},
	}
	b.Accounts[1].Account.Name = "Savings (5555)"
	res, err := e.svc.Apply(context.Background(), b, ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Accounts != 1 || res.Inserted != 1 || len(res.SkippedAccounts) != 1 || res.SkippedAccounts[0] != "bad" {
		t.Fatalf("what succeeded is kept, the failing account is left alone: %+v", res)
	}
}

func TestS19_2_CoverageAndBalanceSnapshots(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY"), tx("b", 9, -100, "COFFEE")}})
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("c", 1, -100, "OLDER")}})
	var earliest string
	e.db.QueryRow(`SELECT earliest_date::text FROM account_coverage`).Scan(&earliest)
	if earliest != "2026-09-02" {
		t.Fatalf("the earliest data date only moves earlier: %s", earliest)
	}
	var snaps int
	e.db.QueryRow(`SELECT count(*) FROM balance_snapshots WHERE balance=100000`).Scan(&snaps)
	if snaps != 2 {
		t.Fatalf("a snapshot per pull: %d", snaps)
	}
	var kind, sub string
	e.db.QueryRow(`SELECT kind, subtype FROM accounts`).Scan(&kind, &sub)
	if kind != "tracked" || sub != "checking" {
		t.Fatalf("a new account is tracked until the owner confirms it: %s %s", kind, sub)
	}
}

// A review the user made while offline arrives after a sync already touched the
// row: the decision stays, whatever order they land in (S16).
func TestS16_ReviewDecisionBeatsSyncUpdate(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2500, "GROCERY STORE")}})
	id := e.idOf("a")
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2600, "GROCERY STORE")}}) // sync update first
	e.label(id, "groceries")                                                                                            // the queued review lands after
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("a", 3, -2700, "GROCERY STORE")}}) // and another update
	g, _ := e.led.Get(context.Background(), id)
	if g.CategoryID != "groceries" || g.ReviewedAt == nil || g.Amount != -2700 {
		t.Fatalf("the explicit decision stands and the bank's numbers follow: %+v", g)
	}
}
