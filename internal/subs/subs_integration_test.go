//go:build integration

package subs_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/subs"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *subs.Service
	rec  *recurring.Service
	acct string
	now  time.Time
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	rec := recurring.New(db, reg, led, time.UTC)
	e := &env{t: t, db: db, rec: rec, acct: testkit.Account(t, db, "checking"), now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)}
	e.svc = subs.New(db, rec, time.UTC)
	e.svc.Now = func() time.Time { return e.now }
	rec.Now = e.svc.Now
	return e
}

func (e *env) add(date string, cents int64, desc string) {
	testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
}

func (e *env) item(name string, kind recurrence.ItemKind, amount int64, anchor string) string {
	var id string
	e.tx(func(tx *sql.Tx) {
		d, _ := civil.ParseDate(anchor)
		it, err := e.rec.Create(context.Background(), tx, events.ActorUser, recurring.Params{Kind: kind, Name: name, Key: normalize.MerchantKey(name), Amount: money.Cents(amount),
			Schedule: recurrence.Schedule{Kind: recurrence.KindCalendar, Anchor: d, Calendar: recurrence.CalendarRule{Kind: recurrence.Monthly, Day: d.D}}, ActiveFrom: d})
		if err != nil {
			e.t.Fatal(err)
		}
		id = it.ID
	})
	return id
}

func (e *env) tx(fn func(tx *sql.Tx)) {
	tx, _ := e.db.Begin()
	defer tx.Rollback()
	fn(tx)
	if err := tx.Commit(); err != nil {
		e.t.Fatal(err)
	}
}

func TestS19_10_TrialAlertBeforeConversion(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.svc.CreateTrial(ctx, subs.TrialInput{Name: "music app", StartedOn: civil.Date{Y: 2026, M: 10, D: 10}, ConvertsOn: civil.Date{Y: 2026, M: 10, D: 9}, Amount: 1099}); err == nil {
		t.Fatal("it cannot convert before it starts")
	}
	tr, err := e.svc.CreateTrial(ctx, subs.TrialInput{Name: "music app", StartedOn: civil.Date{Y: 2026, M: 10, D: 14}, ConvertsOn: civil.Date{Y: 2026, M: 10, D: 22}, Amount: 1099})
	if err != nil {
		t.Fatal(err)
	}
	box, _ := crypt.New(make([]byte, 32))
	var pushed []notify.Payload
	a := alerts.New(e.db, box, time.UTC)
	a.Now = e.svc.Now
	a.Push = func(_ context.Context, p notify.Payload) error { pushed = append(pushed, p); return nil }
	a.Load = func(ctx context.Context) (alerts.Snapshot, error) {
		return alerts.Snapshot{Now: e.now, Today: civil.DateOf(e.now), Trials: alerts.LoadTrials(ctx, e.db)}, nil
	}
	a.SetAlert(ctx, "trial_converting", alerts.Settings{Enabled: true, Threshold: 3, Channels: []string{"push"}})
	res, _ := a.Run(ctx)
	if res.New != 1 || len(pushed) != 1 || pushed[0].Body == "" {
		t.Fatalf("two days before it converts, one alert names it and the price: %+v", res)
	}
	if res, _ = a.Run(ctx); res.New != 0 {
		t.Fatal("once")
	}
	e.svc.SetTrialState(ctx, tr.ID, "cancelled")
	if got, _ := e.svc.Trials(ctx, false); len(got) != 0 {
		t.Fatal("a cancelled trial stops alerting")
	}
}

func TestS19_10_DetectTrialFromSmallFirstCharge(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-10-12", -100, "SPOTIFY USA")
	e.add("2026-10-13", -100, "TINY CORNER STORE")
	e.add("2026-10-01", -100, "NETFLIX.COM")
	e.add("2026-08-01", -1599, "NETFLIX.COM")
	cs, err := e.svc.DetectTrials(ctx)
	if err != nil || len(cs) != 1 || cs[0].ChargeOn != "2026-10-12" || cs[0].ConvertsOn != "2026-11-11" {
		t.Fatalf("a first small charge at a service, not a corner store, not a merchant seen before: %+v %v", cs, err)
	}
	tr, _ := e.svc.CreateTrial(ctx, subs.TrialInput{Name: cs[0].Name, StartedOn: civil.Date{Y: 2026, M: 10, D: 12}, ConvertsOn: civil.Date{Y: 2026, M: 11, D: 11}, Amount: 1099, Detected: true})
	if cs, _ = e.svc.DetectTrials(ctx); len(cs) != 0 {
		t.Fatal("not suggested again once it is a trial")
	}
	e.now = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	e.add("2026-11-11", -1099, "SPOTIFY USA")
	if n, _ := e.svc.SettleTrials(ctx); n != 1 {
		t.Fatalf("the paid charge arrived: %d", n)
	}
	_ = tr
}

func TestS19_10_CancelledButChargedAlert(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.add("2026-09-05", -1599, "NETFLIX.COM")
	c, err := e.svc.Cancel(ctx, "Netflix", "", "cancelled in the app", civil.Date{Y: 2026, M: 10, D: 1})
	if err != nil || c.State != "watching" {
		t.Fatalf("%+v %v", c, err)
	}
	e.add("2026-10-03", -1599, "NETFLIX.COM") // inside the three days of grace
	e.svc.Check(ctx)
	if l, _ := e.svc.Cancellations(ctx); l[0].State != "watching" {
		t.Fatalf("a last charge right after cancelling is normal: %+v", l[0])
	}
	e.add("2026-10-15", -1599, "NETFLIX.COM")
	e.svc.Check(ctx)
	l, _ := e.svc.Cancellations(ctx)
	if l[0].State != "charged" || l[0].LastChargeOn == nil || *l[0].LastChargeOn != "2026-10-15" {
		t.Fatalf("%+v", l[0])
	}
	got := alerts.LoadCancelledCharges(ctx, e.db)
	if len(got) != 1 {
		t.Fatal(got)
	}
	cands := alerts.Detectors["cancelled_charged"](alerts.Snapshot{CancelledCharges: got}, 0)
	if len(cands) != 1 || cands[0].Severity != alerts.Warn {
		t.Fatalf("%+v", cands)
	}
	// a clean one is verified after sixty-two quiet days
	c2, _ := e.svc.Cancel(ctx, "Gym", "", "", civil.Date{Y: 2026, M: 8, D: 1})
	e.now = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	e.svc.Check(ctx)
	l, _ = e.svc.Cancellations(ctx)
	for _, x := range l {
		if x.ID == c2.ID && x.State != "verified" {
			t.Fatalf("%+v", x)
		}
	}
	if err = e.svc.CloseCancellation(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if err = e.svc.CloseCancellation(ctx, "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("not found")
	}
	if _, err = e.svc.Cancel(ctx, "Future", "", "", civil.Date{Y: 2027, M: 1, D: 1}); err == nil {
		t.Fatal("not in the future")
	}
}

func TestS19_10_OverviewAnnualizesPriceHistoryRenewalsAndDuplicates(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for i, m := range []string{"2026-06", "2026-07", "2026-08", "2026-09", "2026-10"} {
		amt := int64(1099)
		if i >= 3 {
			amt = 1299
		}
		e.add(m+"-05", -amt, "NETFLIX.COM")
	}
	e.item("Netflix", recurrence.ItemSubscription, 1299, "2026-10-05")
	e.item("Hulu", recurrence.ItemSubscription, 899, "2026-10-12")
	e.item("Rent", recurrence.ItemBill, 120000, "2026-10-01")
	ov, err := e.svc.Overview(ctx, 45)
	if err != nil {
		t.Fatal(err)
	}
	var nf *subs.Row
	for i := range ov.Rows {
		if ov.Rows[i].Name == "Netflix" {
			nf = &ov.Rows[i]
		}
	}
	if nf == nil || nf.PerYear != 12 || nf.Annual != 1299*12 || nf.Monthly != 1299 {
		t.Fatalf("%+v", nf)
	}
	if len(nf.History) != 5 || len(nf.Increases) == 0 || nf.Increases[0].Amount != 1299 {
		t.Fatalf("the price went up in september and stayed: %+v", nf)
	}
	if ov.Annual != (1299+899+120000)*12 || ov.Monthly != ov.Annual/12 {
		t.Fatalf("%d", ov.Annual)
	}
	if len(ov.Renewals) == 0 || ov.Renewals[0].Date > ov.Renewals[len(ov.Renewals)-1].Date {
		t.Fatalf("the renewal calendar is in date order: %+v", ov.Renewals)
	}
	if len(ov.Duplicates) != 1 || len(ov.Duplicates[0].Names) != 2 {
		t.Fatalf("two streaming subscriptions look like the same kind of service: %+v", ov.Duplicates)
	}
}

func TestS19_10_NegotiationToolkitAndOutcomes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	tk := subs.BuildToolkit("Home Internet", 6000, 7500, 6000, "2021-03")
	if tk.Increase != "$60 to $75 a month (25% more)" || len(tk.TalkingPoints) < 5 || tk.Letter == "" {
		t.Fatalf("%+v", tk)
	}
	for _, s := range append(tk.TalkingPoints, tk.Letter) {
		for _, r := range s {
			if r == '!' {
				t.Fatalf("calm: %q", s)
			}
		}
	}
	n, err := e.svc.StartNegotiation(ctx, "Home Internet", "", 7500, 6000)
	if err != nil || n.Outcome != "open" {
		t.Fatal(err)
	}
	if _, err = e.svc.CloseNegotiation(ctx, n.ID, "won", 7500, ""); err == nil {
		t.Fatal("a win means the price went down")
	}
	n, err = e.svc.CloseNegotiation(ctx, n.ID, "partial", 6800, "got a promo")
	if err != nil || n.Saves != 700 {
		t.Fatalf("%+v %v", n, err)
	}
	lost, _ := e.svc.StartNegotiation(ctx, "Phone", "", 4000, 3000)
	e.svc.CloseNegotiation(ctx, lost.ID, "lost", 0, "")
	sum, _ := e.svc.Negotiations(ctx)
	if sum.MonthlySaved != 700 || sum.AnnualSaved != 8400 || len(sum.Items) != 2 {
		t.Fatalf("%+v", sum)
	}
}

func TestS19_10_CancelGuideIsTheOwnersList(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if err := e.svc.SaveGuide(ctx, subs.Guide{Name: "Netflix", URL: "javascript:alert(1)"}); err == nil {
		t.Fatal("a link is http or https")
	}
	if err := e.svc.SaveGuide(ctx, subs.Guide{Name: "Netflix", URL: "https://example.com/cancel", Steps: "account, membership, cancel"}); err != nil {
		t.Fatal(err)
	}
	e.svc.SaveGuide(ctx, subs.Guide{Name: "netflix", Steps: "updated"})
	g, _ := e.svc.Guides(ctx)
	if len(g) != 1 || g[0].Steps != "updated" {
		t.Fatalf("%+v", g)
	}
	if e.svc.DeleteGuide(ctx, "NETFLIX") != nil || e.svc.DeleteGuide(ctx, "netflix") == nil {
		t.Fatal("delete once")
	}
}
