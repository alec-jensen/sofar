//go:build integration

package tax_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/tax"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	led  *ledger.Service
	rec  *recompute.Service
	svc  *tax.Service
	acct string
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	rec := recompute.New(db, reg, led, time.UTC)
	now := func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	rec.Now = now
	e := &env{t: t, db: db, led: led, rec: rec, acct: testkit.Account(t, db, "checking")}
	e.svc = tax.New(db, time.UTC)
	e.svc.Now = now
	return e
}

func (e *env) add(date string, cents int64, desc, cat string, tags ...string) string {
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
	return id
}

func (e *env) taxLine(ym civil.YearMonth) (budget.MonthState, bool) {
	snap, err := e.rec.GetSnapshot(context.Background(), e.db, ym)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, en := range snap.State.Entries {
		if en.Kind == budget.KindFundTax {
			return snap.State, true
		}
	}
	return snap.State, false
}

func TestS19_22_SetAsideFromPreviousMonthSelfEmployment(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-08-01", 400000, "ACME PAYROLL", "salary")
	e.add("2026-09-03", 500000, "CLIENT INVOICE", "self_employment")
	e.add("2026-09-04", 400000, "ACME PAYROLL", "salary")
	e.add("2026-10-02", 300000, "CLIENT INVOICE", "self_employment")
	// off by default: no line, whatever the income
	if _, err := e.rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, has := e.taxLine(civil.YearMonth{Y: 2026, M: 10}); has {
		t.Fatal("the tax line is optional and never forced")
	}
	if _, err := e.svc.Set(ctx, tax.Settings{Enabled: true, SetAsideBP: 2500, ReminderDates: []string{"2026-10-25", "2027-01-15"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rec.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	var funded int64
	snap, _ := e.rec.GetSnapshot(ctx, e.db, civil.YearMonth{Y: 2026, M: 10})
	for _, en := range snap.State.Entries {
		if en.Kind == budget.KindFundTax {
			funded += int64(en.Amount)
		}
	}
	if funded != 125000 {
		t.Fatalf("25%% of September's $5,000 of self-employment income, not October's, and not the salary: %d", funded)
	}
	// september's own line comes from august, which had no self-employment income
	if _, has := e.taxLine(civil.YearMonth{Y: 2026, M: 9}); has {
		t.Fatal("income funds next month, so september has nothing to set aside yet")
	}
	up, _ := e.svc.Upcoming(ctx, 30)
	if len(up) != 1 || up[0].Date != "2026-10-25" {
		t.Fatalf("%v", up)
	}
	if _, err := e.svc.Set(ctx, tax.Settings{Enabled: true, SetAsideBP: 20000}); err == nil {
		t.Fatal("percentage is 0 to 100")
	}
	if _, err := e.svc.Set(ctx, tax.Settings{ReminderDates: []string{"soon"}}); err == nil {
		t.Fatal("reminder dates are dates")
	}
}

func TestS19_22_DeductibleTagsYearEndAndMileage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.db.Exec(`INSERT INTO tag_defs (name, kind) VALUES ('office','tax_deductible'),('fun','free')`)
	e.add("2026-03-01", -12000, "STAPLES", "business_expenses", "office")
	e.add("2026-05-01", -8000, "DESK", "business_expenses", "office")
	e.add("2026-06-01", -5000, "COFFEE MEETING", "dining_out", "office")
	e.add("2026-06-02", -7000, "CONCERT", "entertainment", "fun")
	e.add("2025-12-30", -9999, "LAST YEAR", "business_expenses", "office")
	if _, err := e.svc.AddMileage(ctx, "2026-04-02", 123, "client visit"); err != nil {
		t.Fatal(err)
	}
	e.svc.AddMileage(ctx, "2026-04-09", 77, "")
	if _, err := e.svc.AddMileage(ctx, "2026-04-09", 0, ""); err == nil {
		t.Fatal("miles above zero")
	}
	ex, err := e.svc.YearEnd(ctx, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.Rows) != 2 || ex.Total != 25000 || ex.MilesTenths != 200 || ex.Notice == "" {
		t.Fatalf("only tags typed tax-deductible, only that year, by category: %+v", ex)
	}
	var b strings.Builder
	if err = ex.CSV(&b); err != nil || !strings.Contains(b.String(), "business") || !strings.Contains(b.String(), "not tax advice") || !strings.Contains(b.String(), "20.0") {
		t.Fatalf("%s %v", b.String(), err)
	}
	l, total, _ := e.svc.Mileage(ctx, 2026)
	if len(l) != 2 || total != 200 {
		t.Fatal(l)
	}
	if err = e.svc.DeleteMileage(ctx, l[0].ID); err != nil {
		t.Fatal(err)
	}
}
