//go:build integration

package splits_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/splits"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *splits.Service
	led  *ledger.Service
	lk   *links.Service
	acct string
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	lk := links.New(db, reg)
	e := &env{t: t, db: db, led: led, lk: lk, acct: testkit.Account(t, db, "checking")}
	e.svc = splits.New(db, led, lk)
	return e
}

func (e *env) tx(fn func(tx *sql.Tx)) {
	e.t.Helper()
	tx, err := e.db.Begin()
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback()
	fn(tx)
	if err = tx.Commit(); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) add(date string, cents int64, desc string) string {
	return testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
}

func (e *env) split(id string, total int64, shares ...splits.Share) {
	e.t.Helper()
	parts := splits.Parts(money.Cents(total), shares)
	e.tx(func(tx *sql.Tx) {
		if _, err := e.led.Apply(context.Background(), tx, events.ActorUser, id, ledger.KindSplit, ledger.Split{TxnID: id, Parts: parts}, ""); err != nil {
			e.t.Fatal(err)
		}
	})
}

func (e *env) tag(id string, tags ...string) {
	e.tx(func(tx *sql.Tx) {
		if _, err := e.led.Apply(context.Background(), tx, events.ActorUser, id, ledger.KindSetTags, ledger.SetTags{TxnID: id, Tags: tags}, ""); err != nil {
			e.t.Fatal(err)
		}
	})
}

func TestS19_6_LearnedSplitIsSuggestedNeverApplied(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.add("2026-08-02", -10000, "COSTCO WHSE #123")
	b := e.add("2026-09-02", -20000, "COSTCO WHSE #456")
	next := e.add("2026-10-02", -15000, "COSTCO WHSE #789")
	if s, _ := e.svc.Suggest(ctx, next); s != nil {
		t.Fatalf("nothing learned from nothing: %+v", s)
	}
	e.split(a, -10000, splits.Share{CategoryID: "groceries", Percent: 70}, splits.Share{CategoryID: "home_household", Percent: 30})
	if s, _ := e.svc.Suggest(ctx, next); s != nil {
		t.Fatalf("one example is not a pattern: %+v", s)
	}
	e.split(b, -20000, splits.Share{CategoryID: "groceries", Percent: 72}, splits.Share{CategoryID: "home_household", Percent: 28})
	s, err := e.svc.Suggest(ctx, next)
	if err != nil || s == nil || s.Evidence != 2 || len(s.Shares) != 2 || s.Shares[0].CategoryID != "groceries" || s.Shares[0].Percent != 71 || s.Shares[1].Percent != 29 {
		t.Fatalf("two similar splits make a suggestion, averaged: %+v %v", s, err)
	}
	if tx, _ := e.led.Get(ctx, next); len(tx.Splits) != 0 {
		t.Fatal("suggesting never applies")
	}
	// wildly different shares are not one pattern
	c := e.add("2026-07-02", -10000, "COSTCO WHSE #1")
	e.split(c, -10000, splits.Share{CategoryID: "groceries", Percent: 20}, splits.Share{CategoryID: "home_household", Percent: 80})
	s, _ = e.svc.Suggest(ctx, next)
	if s != nil {
		t.Fatalf("an inconsistent history stops the suggestion rather than guessing: %+v", s)
	}
}

func TestS19_6_RefundAllocatedAcrossParts(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	exp := e.add("2026-10-02", -20000, "COSTCO WHSE")
	e.split(exp, -20000, splits.Share{CategoryID: "groceries", Percent: 70}, splits.Share{CategoryID: "home_household", Percent: 30})
	refund := e.add("2026-10-09", 5001, "COSTCO REFUND")
	var got []splits.Allocation
	e.tx(func(tx *sql.Tx) {
		var err error
		if got, err = e.svc.AllocateRefund(ctx, tx, events.ActorUser, refund, exp); err != nil {
			t.Fatal(err)
		}
	})
	if len(got) != 2 || got[0].Amount != 3501 || got[1].Amount != 1500 || got[0].PartNo != 1 || got[1].PartNo != 2 {
		t.Fatalf("a $50.01 refund lands 70/30 on the parts, the spare cent on the first: %+v", got)
	}
	var n int
	e.db.QueryRow(`SELECT count(*) FROM links WHERE expense_txn_id=$1 AND state='tentative' AND part_no IS NOT NULL`, exp).Scan(&n)
	if n != 2 {
		t.Fatalf("a link per part, tentative for the owner to look at: %d", n)
	}
	// a second, bigger refund can only fill what is left; the rest stays on the refund
	big := e.add("2026-10-10", 30000, "COSTCO REFUND 2")
	e.tx(func(tx *sql.Tx) {
		var err error
		if got, err = e.svc.AllocateRefund(ctx, tx, events.ActorUser, big, exp); err != nil {
			t.Fatal(err)
		}
	})
	var total int64
	for _, a := range got {
		total += a.Amount
	}
	if total != 20000-5001 {
		t.Fatalf("only what the expense still has left is placed: %d", total)
	}
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.AllocateRefund(ctx, tx, events.ActorUser, big, exp); err == nil {
			t.Fatal("nothing left to refund on that expense")
		}
	})
	// an unsplit expense gets one link
	plain := e.add("2026-10-03", -3000, "RETURNED SHIRT")
	back := e.add("2026-10-11", 3000, "STORE REFUND")
	e.tx(func(tx *sql.Tx) {
		var err error
		if got, err = e.svc.AllocateRefund(ctx, tx, events.ActorUser, back, plain); err != nil || len(got) != 1 || got[0].Amount != 3000 {
			t.Fatalf("%+v %v", got, err)
		}
	})
	if _, err := e.led.Get(ctx, plain); err != nil {
		t.Fatal(err)
	}
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.AllocateRefund(ctx, tx, events.ActorUser, plain, back); err == nil {
			t.Fatal("an expense is not a refund")
		}
	})
}

func TestS19_6_TagsTypedAndLearned(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for i := 1; i <= 4; i++ {
		id := e.add(fmt.Sprintf("2026-09-0%d", i), -1500, "UBER TRIP")
		if i <= 3 {
			e.tag(id, "Work", "trip")
		}
	}
	next := e.add("2026-10-02", -1800, "UBER TRIP")
	sug, err := e.svc.SuggestTags(ctx, next)
	if err != nil || len(sug) != 2 {
		t.Fatalf("three of four at this merchant carry each tag: %+v %v", sug, err)
	}
	e.tag(next, "work")
	if sug, _ = e.svc.SuggestTags(ctx, next); len(sug) != 1 || sug[0].Tag != "trip" {
		t.Fatalf("a tag already there is not suggested again: %+v", sug)
	}
	if err = e.svc.SetTagKind(ctx, "Work", "reimbursable"); err != nil {
		t.Fatal(err)
	}
	if err = e.svc.SetTagKind(ctx, "x", "mystery"); err == nil {
		t.Fatal("unknown kind")
	}
	tags, _ := e.svc.Tags(ctx)
	if len(tags) != 2 || tags[0].Name != "work" || tags[0].Kind != "reimbursable" || tags[0].Count != 4 || tags[1].Kind != "free" {
		t.Fatalf("%+v", tags)
	}
	// a merchant with fewer than three transactions suggests nothing
	lone := e.add("2026-10-03", -500, "NEW PLACE")
	if sug, _ = e.svc.SuggestTags(ctx, lone); len(sug) != 0 {
		t.Fatal("no history, no suggestion")
	}
}
