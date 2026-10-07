//go:build integration

package search_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/search"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *search.Service
	led  *ledger.Service
	acct string
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	lk := links.New(db, reg)
	e := &env{t: t, db: db, led: led, acct: testkit.Account(t, db, "checking")}
	e.svc = search.New(db, reg, led, lk, time.UTC)
	e.svc.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	return e
}

func (e *env) add(date string, cents int64, desc string) string {
	return testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
}

func (e *env) tx(fn func(tx *sql.Tx)) {
	e.t.Helper()
	tx, err := e.db.Begin()
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback()
	fn(tx)
	if err := tx.Commit(); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) find(q string) search.Result {
	e.t.Helper()
	r, err := e.svc.Find(context.Background(), q, "", 50)
	if err != nil {
		e.t.Fatalf("%q: %v", q, err)
	}
	return r
}

func TestS19_4_FindByTextAmountDateAndFlags(t *testing.T) {
	e := setup(t)
	a := e.add("2026-10-02", -4500, "KROGER #123")
	e.add("2026-10-05", -12000, "SHELL OIL")
	e.add("2026-09-20", -800, "Kroger fuel")
	e.add("2026-10-07", 250000, "ACME PAYROLL")
	e.add("2026-10-08", -999, "100% off_sale")
	e.tx(func(tx *sql.Tx) {
		cat := "groceries"
		if _, err := e.led.Apply(context.Background(), tx, events.ActorUser, a, ledger.KindSetCategory, ledger.SetCategory{TxnID: a, CategoryID: &cat}, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := e.led.Apply(context.Background(), tx, events.ActorUser, a, ledger.KindSetTags, ledger.SetTags{TxnID: a, Tags: []string{"Trip"}}, ""); err != nil {
			t.Fatal(err)
		}
	})
	for q, want := range map[string]int{
		"kroger":                             2,
		"kroger date:2026-10":                1,
		"amount:>100":                        2,
		"amount:10..50":                      1,
		"is:income":                          1,
		"is:expense -kroger":                 2,
		"category:groceries":                 1,
		"tag:trip":                           1,
		"is:uncategorized":                   4,
		"is:unreviewed date:7d":              2, // oct 14 to 20 holds nothing but the 2026-10-?? check below
		"before:2026-10-01":                  1,
		"after:2026-10-06":                   2,
		`"100% off_sale"`:                    1,
		"100%":                               1,
		"amount:abc":                         0,
		"-amount:abc":                        5,
		`'; DROP TABLE raw_transactions; --`: 0,
	} {
		if q == "is:unreviewed date:7d" {
			want = 0
		}
		if got := e.find(q); got.Count != want || len(got.Items) != want {
			t.Errorf("%q: count %d, %d items, want %d", q, got.Count, len(got.Items), want)
		}
	}
	r := e.find("is:expense date:2026-10")
	if r.Spent != 4500+12000+999 || r.Received != 0 {
		t.Fatalf("totals cover every match, not just the page: %+v", r)
	}
	var n int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions`).Scan(&n)
	if n != 5 {
		t.Fatal("the table is intact")
	}
}

func TestS19_4_PagingAndHidden(t *testing.T) {
	e := setup(t)
	var first string
	for i := 1; i <= 7; i++ {
		id := e.add("2026-10-0"+string(rune('0'+i)), -100, "coffee")
		if i == 1 {
			first = id
		}
	}
	e.tx(func(tx *sql.Tx) {
		e.led.Apply(context.Background(), tx, events.ActorUser, first, ledger.KindHide, ledger.Hide{TxnID: first}, "")
	})
	p1, err := e.svc.Find(context.Background(), "coffee", "", 4)
	if err != nil || len(p1.Items) != 4 || p1.Next == "" || p1.Count != 6 {
		t.Fatalf("%+v %v", p1, err)
	}
	p2, _ := e.svc.Find(context.Background(), "coffee", p1.Next, 4)
	if len(p2.Items) != 2 || p2.Next != "" {
		t.Fatalf("hidden stays out, the rest is on page two: %+v", p2)
	}
	if got := e.find("coffee is:hidden"); got.Count != 1 {
		t.Fatalf("asking for hidden finds it: %d", got.Count)
	}
	if _, err := e.svc.Find(context.Background(), "x", "not-a-cursor", 4); err == nil {
		t.Fatal("a bad cursor is refused")
	}
}

func TestS19_4_BulkEditUndoable(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	var ids []string
	for i := 1; i <= 5; i++ {
		ids = append(ids, e.add("2026-10-0"+string(rune('0'+i)), -1000*int64(i), "coffee shop"))
	}
	var res search.BulkResult
	e.tx(func(tx *sql.Tx) {
		var err error
		res, err = e.svc.Apply(ctx, tx, events.ActorUser, search.Op{Action: "category", Query: "coffee", Category: "dining_out"})
		if err != nil || res.Count != 5 || res.EventID == 0 {
			t.Fatalf("%+v %v", res, err)
		}
	})
	cat := func(id string) string { tx, _ := e.led.Get(ctx, id); return tx.CategoryID }
	for _, id := range ids {
		if cat(id) != "dining_out" {
			t.Fatal("every one is recategorized")
		}
	}
	var parents int
	e.db.QueryRow(`SELECT count(*) FROM events WHERE kind=$1`, search.KindBulk).Scan(&parents)
	if parents != 1 {
		t.Fatalf("one event for the whole edit: %d", parents)
	}
	// asking again changes nothing and writes nothing
	e.tx(func(tx *sql.Tx) {
		r2, err := e.svc.Apply(ctx, tx, events.ActorUser, search.Op{Action: "category", Query: "coffee", Category: "dining_out"})
		if err != nil || r2.Count != 0 || r2.Skipped != 5 || r2.EventID != 0 {
			t.Fatalf("%+v %v", r2, err)
		}
	})
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.UndoBulk(ctx, tx, events.ActorUser, res.EventID); err != nil {
			t.Fatal(err)
		}
	})
	for _, id := range ids {
		if cat(id) != "" {
			t.Fatalf("one undo puts all five back: %q", cat(id))
		}
	}
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.UndoBulk(ctx, tx, events.ActorUser, res.EventID); err == nil {
			t.Fatal("it cannot be undone twice")
		}
	})
}

func TestS19_4_BulkTagsHideReviewMonthNoteAndSplit(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.add("2026-10-02", -10001, "costco")
	b := e.add("2026-10-03", -5000, "costco")
	sel := []string{a, b}
	do := func(op search.Op) search.BulkResult {
		var r search.BulkResult
		e.tx(func(tx *sql.Tx) {
			var err error
			op.IDs = sel
			if r, err = e.svc.Apply(ctx, tx, events.ActorUser, op); err != nil {
				t.Fatalf("%s: %v", op.Action, err)
			}
		})
		return r
	}
	get := func(id string) ledger.Txn { x, _ := e.led.Get(ctx, id); return x }

	do(search.Op{Action: "add_tags", Tags: []string{"Trip", "tax"}})
	if tg := get(a).Tags; len(tg) != 2 {
		t.Fatalf("%v", tg)
	}
	if r := do(search.Op{Action: "add_tags", Tags: []string{"trip"}}); r.Count != 0 {
		t.Fatal("a tag already there is not added twice")
	}
	do(search.Op{Action: "remove_tags", Tags: []string{"TAX"}})
	if tg := get(b).Tags; len(tg) != 1 || tg[0] != "trip" {
		t.Fatalf("%v", tg)
	}
	do(search.Op{Action: "reviewed"})
	if get(a).ReviewedAt == nil {
		t.Fatal("reviewed")
	}
	do(search.Op{Action: "month", Month: "2026-11"})
	if m := get(a).MonthOverride; m == nil || m.String() != "2026-11" {
		t.Fatal("month")
	}
	do(search.Op{Action: "note", Note: "bulk buy"})
	do(search.Op{Action: "split", Parts: []search.SplitPart{{CategoryID: "groceries", Percent: 70}, {CategoryID: "home_household", Percent: 30}}})
	sp := get(a).Splits
	if len(sp) != 2 || int64(sp[0].Amount)+int64(sp[1].Amount) != -10001 || int64(sp[1].Amount) != -3000 {
		t.Fatalf("the parts add up to the total, the cent of rounding sits in the first: %+v", sp)
	}
	do(search.Op{Action: "hide"})
	if !get(b).Hidden {
		t.Fatal("hide")
	}
	e.tx(func(tx *sql.Tx) {
		for _, op := range []search.Op{
			{Action: "category", IDs: sel},
			{Action: "month", IDs: sel, Month: "nov"},
			{Action: "split", IDs: sel, Parts: []search.SplitPart{{CategoryID: "a", Percent: 50}, {CategoryID: "b", Percent: 40}}},
			{Action: "teleport", IDs: sel},
			{Action: "hide", IDs: []string{"not-an-id"}},
			{Action: "hide"},
		} {
			if _, err := e.svc.Apply(ctx, tx, events.ActorUser, op); err == nil {
				t.Errorf("%+v should be refused", op)
			}
		}
	})
}

func TestS19_4_BulkLinkStopsWhenThePaymentRunsOut(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	pay := e.add("2026-10-05", 5000, "venmo from dad")
	x1 := e.add("2026-10-02", -3000, "dinner")
	x2 := e.add("2026-10-03", -3000, "movie")
	x3 := e.add("2026-10-04", -3000, "snacks")
	var res search.BulkResult
	e.tx(func(tx *sql.Tx) {
		var err error
		res, err = e.svc.Apply(ctx, tx, events.ActorUser, search.Op{Action: "link", IDs: []string{x1, x2, x3}, PaymentID: pay})
		if err != nil {
			t.Fatal(err)
		}
	})
	if res.Count != 2 {
		t.Fatalf("$30 and the $20 that is left; the third has nothing to draw on: %+v", res)
	}
	var n int
	e.db.QueryRow(`SELECT count(*) FROM links WHERE state IN ('tentative','confirmed')`).Scan(&n)
	if n != 2 {
		t.Fatal(n)
	}
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.UndoBulk(ctx, tx, events.ActorUser, res.EventID); err != nil {
			t.Fatal(err)
		}
	})
	e.db.QueryRow(`SELECT count(*) FROM links WHERE state IN ('tentative','confirmed')`).Scan(&n)
	if n != 0 {
		t.Fatalf("undone: %d links remain", n)
	}
}

func TestS19_4_SavedSearchesAndSmartLists(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-10-02", -4500, "kroger")
	e.add("2026-10-03", -4500, "kroger")
	s, err := e.svc.SaveNew(ctx, search.SaveInput{Name: "groceries to look at", Query: "kroger is:unreviewed", Kind: "list", OnDashboard: true})
	if err != nil || s.ID == "" {
		t.Fatal(err)
	}
	if _, err = e.svc.SaveNew(ctx, search.SaveInput{Name: "GROCERIES TO LOOK AT", Query: "x", Kind: "search"}); err == nil {
		t.Fatal("names are unique, ignoring case")
	}
	if _, err = e.svc.SaveNew(ctx, search.SaveInput{Name: "", Query: "x"}); err == nil {
		t.Fatal("a name is required")
	}
	ls, _ := e.svc.SavedList(ctx, true)
	if len(ls) != 1 || ls[0].Count == nil || *ls[0].Count != 2 || !ls[0].OnDashboard {
		t.Fatalf("a smart list shows how many it holds now: %+v", ls)
	}
	if _, err = e.svc.SaveEdit(ctx, s.ID, search.SaveInput{Name: "groceries", Query: "kroger", Kind: "view"}); err != nil {
		t.Fatal(err)
	}
	if err = e.svc.SaveDelete(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if err = e.svc.SaveDelete(ctx, s.ID); err == nil {
		t.Fatal("gone")
	}
	if ls, _ = e.svc.SavedList(ctx, false); len(ls) != 0 {
		t.Fatal("deleted lists do not show")
	}
}
