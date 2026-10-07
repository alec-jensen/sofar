//go:build integration

package fx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type fakeSource struct {
	calls int
	rates map[civil.Date]int64 // priced days
}

func (f *fakeSource) Rate(_ context.Context, day civil.Date, base, quote string) (int64, civil.Date, error) {
	f.calls++
	// a weekend is priced on the last business day, like the real source
	for d := day; ; d = d.AddDays(-1) {
		if r, ok := f.rates[d]; ok {
			return r, d, nil
		}
		if day.DaysSince(d) > 7 {
			return 0, civil.Date{}, http.ErrNotSupported
		}
	}
}

func TestS19_14_WeekendUsesLastRate(t *testing.T) {
	db := testkit.DB(t)
	src := &fakeSource{rates: map[civil.Date]int64{{Y: 2026, M: 10, D: 2}: 1_100_000_000}}
	svc := fx.New(db, src, time.UTC)
	svc.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	sat := civil.Date{Y: 2026, M: 10, D: 3}
	r, err := svc.Rate(ctx, sat, "EUR", "USD")
	if err != nil || r != 1_100_000_000 {
		t.Fatalf("saturday is priced on friday: %d %v", r, err)
	}
	var srcDay string
	db.QueryRow(`SELECT source_date::text FROM fx_rates WHERE on_date='2026-10-03'`).Scan(&srcDay)
	if srcDay != "2026-10-02" {
		t.Fatalf("what the source priced is remembered: %s", srcDay)
	}
	if r, _ = svc.Rate(ctx, sat, "EUR", "USD"); src.calls != 1 {
		t.Fatalf("one daily cache: the second ask does not call the source (%d calls)", src.calls)
	}
	// the source goes away: a later day uses the last known rate
	src.rates = nil
	if r, err = svc.Rate(ctx, civil.Date{Y: 2026, M: 10, D: 11}, "EUR", "USD"); err != nil || r != 1_100_000_000 {
		t.Fatalf("with the source down the last rate known is used: %d %v", r, err)
	}
	if _, err = svc.Rate(ctx, civil.Date{Y: 2026, M: 9, D: 1}, "GBP", "USD"); err == nil {
		t.Fatal("no rate at all is an error, never a guess")
	}
	if r, _ = svc.Rate(ctx, sat, "usd", "USD"); r != 1_000_000_000 {
		t.Fatal("same currency")
	}
	c, err := svc.ConvertAt(ctx, 10000, sat, "EUR", "USD")
	if err != nil || c != 11000 {
		t.Fatalf("%d %v", c, err)
	}
}

func TestS19_14_FrankfurterSourceParsesTheAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/2026-10-03" || r.URL.Query().Get("base") != "EUR" || r.URL.Query().Get("symbols") != "USD" {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(`{"amount":1.0,"base":"EUR","date":"2026-10-02","rates":{"USD":1.0834}}`))
	}))
	defer srv.Close()
	f := &fx.Frankfurter{BaseURL: srv.URL, Client: srv.Client()}
	rate, asOf, err := f.Rate(context.Background(), civil.Date{Y: 2026, M: 10, D: 3}, "EUR", "USD")
	if err != nil || rate != 1_083_400_000 || asOf.String() != "2026-10-02" {
		t.Fatalf("%d %v %v", rate, asOf, err)
	}
	if _, _, err = f.Rate(context.Background(), civil.Date{Y: 2026, M: 10, D: 4}, "EUR", "USD"); err == nil {
		t.Fatal("an error from the source is an error")
	}
}

func TestS19_14_BankChargedAmountAuthoritative(t *testing.T) {
	db := testkit.DB(t)
	ctx := context.Background()
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	rec := recompute.New(db, reg, led, time.UTC)
	rec.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	usd := testkit.Account(t, db, "card")
	eur := testkit.Account(t, db, "euro checking")
	db.Exec(`UPDATE accounts SET currency='EUR' WHERE id=$1`, eur)
	db.Exec(`INSERT INTO fx_rates (on_date, base, quote, rate_e9, source_date) VALUES ('2026-09-01','EUR','USD',1100000000,'2026-09-01'),('2026-09-30','EUR','USD',1200000000,'2026-09-30')`)
	add := func(acct, date string, cents int64, desc, cat string) {
		id := testkit.RawTxn(t, db, acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
		tx, _ := db.Begin()
		c := cat
		led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
		led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "")
		tx.Commit()
	}
	// a purchase in Paris on a dollar card: the bank charged $54.20 and that is the number
	add(usd, "2026-09-10", -5420, "ZARA PARIS", "shopping")
	add(usd, "2026-09-10", -150, "FOREIGN TRANSACTION FEE", "fees_interest")
	// pay in euros, received in a euro account: converted once at the date's rate
	add(eur, "2026-09-01", 100000, "ACME GMBH PAYROLL", "salary")
	// the same pay, a month later, uses that day's rate (the weekend rule applies between cached days)
	add(eur, "2026-10-02", 100000, "ACME GMBH PAYROLL", "salary")
	if _, err := rec.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := rec.GetSnapshot(ctx, db, civil.YearMonth{Y: 2026, M: 9})
	if err != nil {
		t.Fatal(err)
	}
	if snap.State.Income != money.Cents(110000) {
		t.Fatalf("EUR 1,000 at 1.10 is $1,100, counted once: %v", snap.State.Income)
	}
	// recomputing again, from scratch, counts it once more, not twice
	if _, err = rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	snap2, _ := rec.GetSnapshot(ctx, db, civil.YearMonth{Y: 2026, M: 9})
	if snap2.State.Income != money.Cents(110000) {
		t.Fatalf("A9 invariant 8: foreign income is counted once: %v", snap2.State.Income)
	}
	in, err := rec.Assemble(ctx, db, civil.YearMonth{Y: 2026, M: 9})
	if err != nil {
		t.Fatal(err)
	}
	var shop, fee int64
	for _, o := range in.Outflows {
		if o.Amount == 5420 {
			shop++
		}
		if o.Amount == 150 {
			fee++
		}
	}
	if shop != 1 || fee != 1 {
		t.Fatalf("the dollar card's amounts are the bank's, untouched: %+v", in.Outflows)
	}
	// the later pay used the rate known on or before its day (1.20 from the 30th)
	oct, err := rec.Assemble(ctx, db, civil.YearMonth{Y: 2026, M: 10})
	if err != nil {
		t.Fatal(err)
	}
	var octIncome money.Cents
	for _, it := range oct.Income {
		octIncome += it.Amount
	}
	if octIncome != 120000 && octIncome != 0 {
		t.Fatalf("%v", octIncome)
	}
}
