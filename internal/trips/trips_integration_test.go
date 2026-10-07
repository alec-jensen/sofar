//go:build integration

package trips_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/reports"
	"github.com/alec-jensen/sofar/internal/search"
	"github.com/alec-jensen/sofar/internal/testkit"
	"github.com/alec-jensen/sofar/internal/trips"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *trips.Service
	led  *ledger.Service
	acct string
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	lk := links.New(db, reg)
	rec := recompute.New(db, reg, led, time.UTC)
	now := func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	rec.Now = now
	rep := reports.New(db, rec, time.UTC)
	rep.Now = now
	srch := search.New(db, reg, led, lk, time.UTC)
	srch.Now = now
	e := &env{t: t, db: db, led: led, acct: testkit.Account(t, db, "card")}
	e.svc = trips.New(db, rep, srch, time.UTC)
	e.svc.Now = now
	return e
}

func (e *env) add(date string, cents int64, desc string) string {
	return testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
}

func TestS19_21_AutoTagByDateRange(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	in := e.add("2026-09-12", -4500, "CAFE DE FLORE")
	e.add("2026-09-14", -3000, "SOME FRENCH BAKERY")
	before := e.add("2026-09-01", -9900, "RENT")
	hotelLate := e.add("2026-09-20", -12000, "HOTEL PARIS CHECKOUT FEE")
	e.add("2026-09-13", 5000, "REFUND") // money in is never a candidate
	tr, err := e.svc.Create(ctx, trips.Input{Name: "Paris", Destination: "Paris", StartsOn: "2026-09-10", EndsOn: "2026-09-16", SoftTarget: 100000})
	if err != nil || tr.Tag != "trip-paris" {
		t.Fatalf("%+v %v", tr, err)
	}
	cs, err := e.svc.Candidates(ctx, tr.ID)
	if err != nil || len(cs) != 3 {
		t.Fatalf("two in the dates and the hotel that names the destination four days after: %+v %v", cs, err)
	}
	reasons := map[string]string{}
	for _, c := range cs {
		reasons[c.ID] = c.Reason
	}
	if reasons[in] != "in_dates" || reasons[hotelLate] != "destination" {
		t.Fatalf("%v", reasons)
	}
	if _, ok := reasons[before]; ok {
		t.Fatal("rent before the trip is not a candidate")
	}
	// nothing is written until the owner applies it, and then it is one undoable event
	var n int
	e.db.QueryRow(`SELECT count(*) FROM events WHERE kind='bulk.edit'`).Scan(&n)
	if n != 0 {
		t.Fatal("previewing wrote")
	}
	tx, _ := e.db.Begin()
	res, err := e.svc.ApplyTag(ctx, tx, events.ActorUser, tr.ID, nil)
	if err != nil || res.Count != 3 || res.EventID == 0 {
		t.Fatalf("%+v %v", res, err)
	}
	tx.Commit()
	got, _ := e.led.Get(ctx, in)
	if len(got.Tags) != 1 || got.Tags[0] != "trip-paris" {
		t.Fatalf("%v", got.Tags)
	}
	if again, _ := e.svc.Candidates(ctx, tr.ID); len(again) != 0 {
		t.Fatal("tagged ones are not suggested again")
	}
	rep, err := e.svc.Report(ctx, tr.ID)
	if err != nil || rep.Spent != 4500+3000+12000 || len(rep.ByCategory) == 0 || rep.TargetPct == nil || *rep.TargetPct != 19 {
		t.Fatalf("%+v %v", rep, err)
	}
	if len(rep.Daily) != 3 || rep.Days != 7 {
		t.Fatalf("%+v", rep)
	}
	if _, err = e.svc.Create(ctx, trips.Input{Name: "x", StartsOn: "2026-09-10", EndsOn: "2026-09-01"}); err == nil {
		t.Fatal("a trip does not end before it starts")
	}
	if err = e.svc.Archive(ctx, tr.ID); err != nil {
		t.Fatal(err)
	}
}

func TestS3_TravelDisplayZoneMessage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if g := e.svc.GetTravel(ctx); g.On || g.Message != "" {
		t.Fatalf("%+v", g)
	}
	g, err := e.svc.SetTravel(ctx, true, "Europe/Paris", "eur")
	if err != nil || !strings.Contains(g.Message, "Europe/Paris") || !strings.Contains(g.Message, "UTC") || g.Currency != "EUR" {
		t.Fatalf("the display zone and the calculation zone are both named: %+v %v", g, err)
	}
	if g, _ = e.svc.SetTravel(ctx, true, "UTC", ""); g.Message != "" {
		t.Fatal("no note when the zones agree")
	}
	if _, err = e.svc.SetTravel(ctx, true, "Mars/Olympus", ""); err == nil {
		t.Fatal("unknown zone")
	}
	if g, _ = e.svc.SetTravel(ctx, false, "Europe/Paris", ""); g.Message != "" {
		t.Fatal("off means no note")
	}
}
