//go:build integration

package networth_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/networth"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t   *testing.T
	db  *sql.DB
	svc *networth.Service
	now time.Time
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	e := &env{t: t, db: db, now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)}
	f := fx.New(db, nil, time.UTC)
	f.Now = func() time.Time { return e.now }
	e.svc = networth.New(db, f, time.UTC)
	e.svc.Now = f.Now
	return e
}

func (e *env) account(name, kind, subtype, cur string, balance int64, at string) string {
	id := testkit.AccountOfKind(e.t, e.db, name, kind)
	e.db.Exec(`UPDATE accounts SET subtype=$2, currency=$3 WHERE id=$1`, id, subtype, cur)
	e.db.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1,$2,$3)`, id, balance, at)
	return id
}

func TestS19_13_NetWorthIsAssetsMinusLiabilitiesByType(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.account("checking", "budget", "checking", "USD", 500000, "2026-10-19 10:00+00")
	e.account("savings", "tracked", "savings", "USD", 1500000, "2026-10-19 10:00+00")
	e.account("visa", "budget", "credit_card", "USD", -120000, "2026-10-19 10:00+00")
	e.account("mortgage", "liability", "", "USD", 25000000, "2026-10-19 10:00+00")    // a provider that reports what is owed as positive
	e.account("car loan", "liability", "loan", "USD", -800000, "2026-10-19 10:00+00") // and one that reports it negative
	home, err := e.svc.CreateAsset(ctx, "house", "asset", "home", "USD", 40000000, civil.Date{Y: 2026, M: 9, D: 1})
	if err != nil {
		t.Fatal(err)
	}
	ov, err := e.svc.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Assets != 500000+1500000+40000000 || ov.Liabilities != 120000+25000000+800000 || ov.Total != ov.Assets-ov.Liabilities {
		t.Fatalf("%+v", ov)
	}
	if ov.ByType["checking"] != 500000 || ov.ByType["credit_card"] != -120000 {
		t.Fatalf("a breakdown by account type: %v", ov.ByType)
	}
	if err = e.svc.Value(ctx, home.ID, 41000000, civil.Date{Y: 2026, M: 10, D: 1}); err != nil {
		t.Fatal(err)
	}
	ov, _ = e.svc.Overview(ctx)
	if ov.Assets != 500000+1500000+41000000 {
		t.Fatalf("the latest valuation counts: %d", ov.Assets)
	}
	if err = e.svc.ArchiveAsset(ctx, home.ID); err != nil {
		t.Fatal(err)
	}
	if ov, _ = e.svc.Overview(ctx); ov.Assets != 500000+1500000 {
		t.Fatal("an archived asset leaves net worth")
	}
}

func TestS19_13_HistoryFromSnapshotsAndRevaluationAtCurrentRates(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chk := e.account("checking", "budget", "checking", "USD", 100000, "2026-10-10 10:00+00")
	e.db.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1,150000,'2026-10-15 10:00+00')`, chk)
	e.account("euro", "tracked", "savings", "EUR", 100000, "2026-10-12 10:00+00")
	e.db.Exec(`INSERT INTO fx_rates (on_date, base, quote, rate_e9, source_date) VALUES ('2026-10-20','EUR','USD',1100000000,'2026-10-20')`)
	h, err := e.svc.History(ctx, civil.Date{Y: 2026, M: 10, D: 9}, civil.Date{Y: 2026, M: 10, D: 16})
	if err != nil || len(h) != 8 {
		t.Fatalf("%v %v", h, err)
	}
	want := map[string]money.Cents{"2026-10-09": 0, "2026-10-10": 100000, "2026-10-12": 100000 + 110000, "2026-10-15": 150000 + 110000, "2026-10-16": 150000 + 110000}
	for _, p := range h {
		if w, ok := want[p.Date]; ok && p.Total != w {
			t.Errorf("%s: %d, want %d", p.Date, p.Total, w)
		}
	}
	if _, err = e.svc.History(ctx, civil.Date{Y: 2026, M: 10, D: 9}, civil.Date{Y: 2020, M: 1, D: 1}); err == nil {
		t.Fatal("range")
	}
}

func TestS19_13_NoDoubleCountHoldings(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ira := e.account("ira", "balance_only", "investment", "USD", 1000000, "2026-10-19 10:00+00")
	before, _ := e.svc.Overview(ctx)
	for _, h := range []networth.HoldingInput{
		{AccountID: ira, Symbol: "vti", SharesE6: 2_000_000_000, MarketValue: 700000, AsOf: civil.Date{Y: 2026, M: 10, D: 19}, Source: "bridge"},
		{AccountID: ira, Symbol: "bnd", SharesE6: 3_000_000_000, MarketValue: 300000, AsOf: civil.Date{Y: 2026, M: 10, D: 19}, Source: "bridge"},
	} {
		if err := e.svc.SetHolding(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := e.svc.Overview(ctx)
	if before.Total != 1000000 || after.Total != before.Total {
		t.Fatalf("the balance already includes its holdings: %d then %d", before.Total, after.Total)
	}
	if len(after.Lines) != 1 || after.Lines[0].Flag != "" {
		t.Fatalf("holdings that match the balance raise no flag: %+v", after.Lines)
	}
	p, err := e.svc.Performance(ctx, ira)
	if err != nil || p.HoldingsTotal != 1000000 || p.Disagree || p.Positions[0].ShareBP != 7000 {
		t.Fatalf("allocation by share of the holdings: %+v %v", p, err)
	}
}

func TestS19_13_BalanceZeroWithHoldingsIsFlaggedNotSummed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ira := e.account("retirement", "balance_only", "investment", "USD", 0, "2026-10-01 10:00+00") // known-facts: one account reports 0.00
	e.svc.SetHolding(ctx, networth.HoldingInput{AccountID: ira, Symbol: "VTI", SharesE6: 1_000_000, MarketValue: 5000000, AsOf: civil.Date{Y: 2026, M: 10, D: 19}, Source: "bridge"})
	ov, _ := e.svc.Overview(ctx)
	if ov.Total != 0 {
		t.Fatalf("the reported balance is the number: %d", ov.Total)
	}
	if ov.Lines[0].Flag == "" || ov.Lines[0].AsOf == nil || *ov.Lines[0].AsOf != "2026-10-01" {
		t.Fatalf("the balance date is shown and the disagreement flagged: %+v", ov.Lines[0])
	}
	if p, _ := e.svc.Performance(ctx, ira); !p.Disagree {
		t.Fatal("performance says so too")
	}
}

func TestS19_13_CostBasisPreference(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	acct := e.account("brokerage", "balance_only", "investment", "USD", 1000000, "2026-10-19 10:00+00")
	reported := money.Cents(600000)
	price := int64(25_000_000) // $25.00 a share, in cents times 1e4
	e.svc.SetHolding(ctx, networth.HoldingInput{AccountID: acct, Symbol: "AAA", SharesE6: 10_000_000, MarketValue: 400000, CostBasis: &reported, PriceE4: &price, AsOf: civil.Date{Y: 2026, M: 10, D: 19}})
	e.svc.SetHolding(ctx, networth.HoldingInput{AccountID: acct, Symbol: "BBB", SharesE6: 10_000_000, MarketValue: 300000, PriceE4: &price, AsOf: civil.Date{Y: 2026, M: 10, D: 19}})
	e.svc.SetHolding(ctx, networth.HoldingInput{AccountID: acct, Symbol: "CCC", SharesE6: 1_000_000, MarketValue: 300000, AsOf: civil.Date{Y: 2026, M: 10, D: 19}})
	p, err := e.svc.Performance(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]networth.Position{}
	for _, pos := range p.Positions {
		by[pos.Symbol] = pos
	}
	if b := by["AAA"].Basis; b == nil || *b != 600000 || *by["AAA"].Gain != -200000 {
		t.Fatalf("the reported total cost basis wins: %+v", by["AAA"])
	}
	if b := by["BBB"].Basis; b == nil || *b != 25000 || *by["BBB"].Gain != 275000 {
		t.Fatalf("otherwise shares times the per-share price (10 x $25): %+v", by["BBB"])
	}
	if by["CCC"].Basis != nil || by["CCC"].Gain != nil {
		t.Fatal("neither known, no gain is invented")
	}
	if p.TotalBasis != 625000 {
		t.Fatalf("%d", p.TotalBasis)
	}
	// a typed price revalues manual positions
	if n, err := e.svc.Revalue(ctx, "bbb", 30_000_000, civil.Date{Y: 2026, M: 10, D: 20}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	hs, _ := e.svc.Holdings(ctx, acct)
	for _, h := range hs {
		if h.Symbol == "BBB" && h.MarketValue != 30000 {
			t.Fatalf("10 shares at $30: %d", h.MarketValue)
		}
	}
}

func TestS19_13_ContributionsVersusGrowth(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	acct := e.account("brokerage", "tracked", "investment", "USD", 1000000, "2026-09-01 10:00+00")
	e.db.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1,1500000,'2026-10-15 10:00+00')`, acct)
	id := testkit.RawTxn(t0{e.t}, e.db, acct, testkit.Raw{PostedOn: "2026-09-15", Amount: 300000, Description: "TRANSFER IN"})
	reg := events.NewRegistry()
	led := ledger.New(e.db, reg)
	tx, _ := e.db.Begin()
	c := "investments"
	led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
	tx.Commit()
	p, err := e.svc.Performance(ctx, acct)
	if err != nil || p.Contributions != 300000 || p.Growth != 200000 {
		t.Fatalf("$5,000 more, $3,000 of it put in, $2,000 grew: %+v %v", p, err)
	}
}

type t0 struct{ *testing.T }

func TestS19_13_ReinvestedNotIncome(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	reg := events.NewRegistry()
	led := ledger.New(e.db, reg)
	rec := recompute.New(e.db, reg, led, time.UTC)
	rec.Now = func() time.Time { return e.now }
	chk := testkit.Account(t, e.db, "checking")
	ira := testkit.AccountOfKind(t, e.db, "ira", "balance_only")
	add := func(acct, date string, cents int64, desc, cat string) {
		id := testkit.RawTxn(t, e.db, acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
		tx, _ := e.db.Begin()
		c := cat
		led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "")
		led.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "")
		tx.Commit()
	}
	add(chk, "2026-09-01", 400000, "PAYROLL", "salary")
	add(chk, "2026-09-20", 1500, "BROKERAGE DIVIDEND PAID OUT", "interest") // cash in a budget account: income
	add(ira, "2026-09-20", 8000, "DIVIDEND REINVESTED", "interest")         // reinvested inside the account: not cash
	if _, err := rec.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := rec.GetSnapshot(ctx, e.db, civil.YearMonth{Y: 2026, M: 9})
	if err != nil {
		t.Fatal(err)
	}
	if snap.State.Income != 401500 {
		t.Fatalf("a dividend that lands in a budget account is income; one that was reinvested never touches the plan: %d", snap.State.Income)
	}
}
