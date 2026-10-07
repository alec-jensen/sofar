//go:build integration

package receipts_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/receipts"
)

func importCSV(t *testing.T, e *env, csv string) int {
	lines, err := receipts.ParseOrders(strings.NewReader(csv))
	if err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.ImportOrders(context.Background(), lines)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestS19_6_OrderCSVItemizes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	n := importCSV(t, e, "Order ID,Order Date,Title,Item Total\n"+
		"A-1,2026-10-01,Paper towels,$24.99\n"+
		"A-1,2026-10-01,Dish soap,$4.51\n"+
		"B-2,2026-10-02,Gaming mouse,$40.00\n"+
		"C-3,2026-10-02,Birthday card,$5.00\n")
	if n != 4 {
		t.Fatal(n)
	}
	if again := importCSV(t, e, "Order ID,Order Date,Title,Item Total\nA-1,2026-10-01,Paper towels,$24.99\n"); again != 0 {
		t.Fatal("a second import of the same lines adds nothing")
	}
	// one charge for order A-1 alone, one for B-2 and C-3 together
	one := e.add("2026-10-03", -2950, "AMAZON.COM*AB12 AMZN.COM/BILL")
	two := e.add("2026-10-04", -4500, "AMZN Mktp US*XY99")
	e.add("2026-10-04", -4500, "KROGER")
	ms, err := e.svc.MatchCharges(ctx, nil)
	if err != nil || len(ms) != 2 {
		t.Fatalf("%+v %v", ms, err)
	}
	byTxn := map[string]receipts.ChargeMatch{}
	for _, m := range ms {
		byTxn[m.TxnID] = m
	}
	if m := byTxn[one]; len(m.Lines) != 2 || m.Ambiguous || len(m.Orders) != 1 {
		t.Fatalf("%+v", m)
	}
	if m := byTxn[two]; len(m.Lines) != 2 || len(m.Orders) != 2 {
		t.Fatalf("one charge can cover two orders: %+v", m)
	}
	if again, _ := e.svc.MatchCharges(ctx, nil); len(again) != 0 {
		t.Fatal("matched charges are not matched twice")
	}
	p, err := e.svc.ProposeCharge(ctx, two)
	if err != nil || p.Missing != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	items := p.Items
	items[0].Category, items[1].Category = "entertainment", "gifts_donations"
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.ApplyItems(ctx, tx, events.ActorUser, two, items); err != nil {
			t.Fatal(err)
		}
		e.svc.MarkItemized(ctx, tx, two)
	})
	got, _ := e.led.Get(ctx, two)
	if len(got.Splits) != 2 || int64(got.Splits[0].Amount)+int64(got.Splits[1].Amount) != -4500 {
		t.Fatalf("%+v", got.Splits)
	}
	var itemized int
	e.db.QueryRow(`SELECT count(*) FROM order_lines WHERE state='itemized'`).Scan(&itemized)
	if itemized != 2 {
		t.Fatal(itemized)
	}
}

func TestS19_6_AmbiguousChargeAsksAndAnOddSumMatchesNothing(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	importCSV(t, e, "Order ID,Order Date,Title,Item Total\nA-1,2026-10-01,Thing one,$10.00\nB-2,2026-10-01,Thing two,$10.00\n")
	charge := e.add("2026-10-02", -1000, "AMAZON.COM")
	odd := e.add("2026-10-02", -1234, "AMZN Mktp")
	ms, _ := e.svc.MatchCharges(ctx, nil)
	if len(ms) != 1 || ms[0].TxnID != charge || !ms[0].Ambiguous || len(ms[0].Choices) != 2 || len(ms[0].Lines) != 0 {
		t.Fatalf("two orders of the same size could each be it: asks, does not guess: %+v", ms)
	}
	var matched int
	e.db.QueryRow(`SELECT count(*) FROM order_lines WHERE state<>'open'`).Scan(&matched)
	if matched != 0 {
		t.Fatal("nothing was assumed")
	}
	if err := e.svc.ChooseCharge(ctx, charge, ms[0].Choices[0]); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ChooseCharge(ctx, odd, ms[0].Choices[1]); err == nil {
		t.Fatal("lines that do not add up to the charge are refused")
	}
	if _, err := e.svc.ProposeCharge(ctx, odd); err == nil {
		t.Fatal("no lines matched to that charge")
	}
}
