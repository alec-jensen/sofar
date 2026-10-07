//go:build integration

package cashflow_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/cashflow"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *cashflow.Service
	rec  *recurring.Service
	acct string
	now  time.Time
}

func setup(t *testing.T) *env {
	t.Helper()
	db := testkit.DB(t)
	reg := events.NewRegistry()
	e := &env{t: t, db: db, now: time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)}
	e.svc = cashflow.New(db, time.UTC)
	e.svc.Now = func() time.Time { return e.now }
	e.rec = recurring.New(db, reg, ledger.New(db, reg), time.UTC)
	e.rec.Now = e.svc.Now
	e.acct = testkit.Account(t, db, "checking")
	return e
}

func (e *env) balance(acct string, cents int64) {
	if _, err := e.db.Exec(`INSERT INTO balance_snapshots (account_id, balance) VALUES ($1,$2)`, acct, cents); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) item(kind recurrence.ItemKind, name string, cents int64, day int, variable bool) {
	tx, _ := e.db.Begin()
	defer tx.Rollback()
	_, err := e.rec.Create(context.Background(), tx, events.ActorUser, recurring.Params{Kind: kind, Name: name, Key: name, CategoryID: "other_bills", Amount: money.Cents(cents), Variable: variable,
		Schedule: recurrence.Schedule{Kind: recurrence.KindCalendar, Calendar: recurrence.CalendarRule{Kind: recurrence.Monthly, Day: day}, Anchor: civil.Date{Y: 2026, M: 9, D: day}}, ActiveFrom: civil.Date{Y: 2026, M: 1, D: 1}})
	if err != nil {
		e.t.Fatal(err)
	}
	tx.Commit()
}

func TestS19_1_TimelineAppliesSchedulesAndCardDue(t *testing.T) {
	e := setup(t)
	e.balance(e.acct, 150000)
	e.item(recurrence.ItemBill, "rent", 120000, 10, false)
	e.item(recurrence.ItemIncome, "paycheck", 200000, 15, false)
	card := testkit.AccountOfKind(t, e.db, "visa", "budget")
	e.db.Exec(`UPDATE accounts SET subtype='credit_card' WHERE id=$1`, card)
	e.balance(card, -30000) // a card is not cash: it must not count as a start balance
	if err := e.svc.SetCard(context.Background(), cashflow.Card{AccountID: card, StatementBalance: 40000, CurrentBalance: 55000, MinDue: 3500, DueDate: &civil.Date{Y: 2026, M: 10, D: 20}}); err != nil {
		t.Fatal(err)
	}
	l, r, err := e.svc.Timeline(context.Background(), e.db, 45)
	if err != nil {
		t.Fatal(err)
	}
	if l.Input.Start != 150000 {
		t.Fatalf("only the cash accounts start the projection: %v", l.Input.Start)
	}
	at := map[int]money.Cents{}
	for _, d := range r.Days {
		if d.Date.M == 10 {
			at[d.Date.D] = d.Expected
		}
	}
	if at[9] != 150000 || at[10] != 30000 || at[15] != 230000 || at[20] != 190000 {
		t.Fatalf("rent on the 10th, the paycheck on the 15th, the card on the 20th: %v", at)
	}
	var kinds = map[string]bool{}
	for _, f := range l.Input.Flows {
		kinds[f.Kind] = true
	}
	if !kinds[cashflow.KindCardDue] || !kinds[cashflow.KindBill] || !kinds[cashflow.KindIncome] {
		t.Fatalf("%v", kinds)
	}
}

func TestS19_1_PendingItemsAndMissingBalances(t *testing.T) {
	e := setup(t)
	if _, err := e.db.Exec(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, pending) VALUES ($1,'p','2026-10-05',-4500,'MCDONALDS',true)`, e.acct); err != nil {
		t.Fatal(err)
	}
	l, _, err := e.svc.Timeline(context.Background(), e.db, 10)
	if err != nil || len(l.Missing) != 1 || len(l.Input.Flows) != 1 || l.Input.Flows[0].Kind != cashflow.KindPending {
		t.Fatalf("%+v %v", l, err)
	}
	c, err := e.svc.Check(context.Background(), e.db, 100000)
	if err != nil || c.Amber {
		t.Fatalf("with no known cash there is no amber line, rather than a wrong one: %+v %v", c, err)
	}
}

func TestS10_CashCheckAmberOnTheHero(t *testing.T) {
	e := setup(t)
	e.balance(e.acct, 80000)
	e.item(recurrence.ItemBill, "rent", 60000, 20, false)
	c, err := e.svc.Check(context.Background(), e.db, 50000)
	if err != nil || !c.Amber || c.Free != 20000 {
		t.Fatalf("the real figure is shown when cash cannot cover what the plan says: %+v %v", c, err)
	}
	if c, _ = e.svc.Check(context.Background(), e.db, 15000); c.Amber {
		t.Fatal("enough cash, no line")
	}
}

func TestS19_1_CardUtilizationAndBuffer(t *testing.T) {
	e := setup(t)
	card := testkit.AccountOfKind(t, e.db, "visa", "budget")
	e.db.Exec(`UPDATE accounts SET subtype='credit_card' WHERE id=$1`, card)
	lim := money.Cents(100000)
	if err := e.svc.SetCard(context.Background(), cashflow.Card{AccountID: card, CurrentBalance: 25000, Limit: &lim}); err != nil {
		t.Fatal(err)
	}
	cs, _ := e.svc.Cards(context.Background(), e.db)
	if bp, ok := cs[0].Utilization(); !ok || bp != 2500 {
		t.Fatalf("%v %v", bp, ok)
	}
	if err := e.svc.SetCard(context.Background(), cashflow.Card{AccountID: e.acct}); err == nil {
		t.Fatal("only a card has card terms")
	}
	if e.svc.Buffer(context.Background()) != 0 {
		t.Fatal("default buffer is zero")
	}
	e.svc.SetBuffer(context.Background(), 20000)
	if e.svc.Buffer(context.Background()) != 20000 || e.svc.SetBuffer(context.Background(), -1) == nil {
		t.Fatal("buffer")
	}
}
