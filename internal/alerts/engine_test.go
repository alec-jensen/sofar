//go:build integration

package alerts_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type fakeCh struct{ got *[]alerts.Message }

func (fakeCh) Kind() string { return "ntfy" }
func (f fakeCh) Send(_ context.Context, m alerts.Message) error {
	*f.got = append(*f.got, m)
	return nil
}

type env struct {
	svc    *alerts.Service
	snap   alerts.Snapshot
	now    time.Time
	pushed []notify.Payload
	sent   []alerts.Message
}

func setup(t *testing.T, hour int) *env {
	db := testkit.DB(t)
	box, err := crypt.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{now: time.Date(2026, 10, 20, hour, 0, 0, 0, time.UTC)}
	e.svc = alerts.New(db, box, time.UTC)
	e.svc.Now = func() time.Time { return e.now }
	e.svc.Push = func(_ context.Context, p notify.Payload) error { e.pushed = append(e.pushed, p); return nil }
	e.svc.Load = func(context.Context) (alerts.Snapshot, error) {
		s := e.snap
		s.Now, s.Today = e.now, civil.DateOf(e.now)
		return s, nil
	}
	e.svc.Make = func(alerts.Config) (alerts.Channel, error) { return fakeCh{&e.sent}, nil }
	return e
}

func TestS19_3_RunFilesOnceAndPushesCritical(t *testing.T) {
	e := setup(t, 12)
	e.snap.OverspendOpen = money.Cents(2500)
	ctx := context.Background()
	r, err := e.svc.Run(ctx)
	if err != nil || r.New != 1 || r.Delivered != 1 || len(e.pushed) != 1 {
		t.Fatalf("%+v %v %d", r, err, len(e.pushed))
	}
	r, _ = e.svc.Run(ctx)
	if r.New != 0 || len(e.pushed) != 1 {
		t.Fatalf("the same finding is not filed or sent twice: %+v", r)
	}
	in, _ := e.svc.Inbox(ctx, 10)
	if len(in) != 1 || in[0].AlertID != "overspend" || len(in[0].Delivered) != 1 {
		t.Fatalf("%+v", in)
	}
}

func TestS19_3_QuietHoursHoldThenRelease(t *testing.T) {
	e := setup(t, 23)
	e.snap.OverspendOpen = money.Cents(2500)
	ctx := context.Background()
	r, _ := e.svc.Run(ctx)
	if r.Delivered != 0 || r.Held != 1 || len(e.pushed) != 0 {
		t.Fatalf("critical alerts wait for morning too: %+v", r)
	}
	in, _ := e.svc.Inbox(ctx, 10)
	if len(in) != 1 || !in[0].Held {
		t.Fatalf("it is in the inbox, marked held: %+v", in)
	}
	e.now = time.Date(2026, 10, 21, 8, 30, 0, 0, time.UTC)
	r, _ = e.svc.Run(ctx)
	if r.Delivered != 1 || len(e.pushed) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestS19_3_QuietHoursAndOnePerDay(t *testing.T) {
	e := setup(t, 12)
	ctx := context.Background()
	for _, id := range []string{"goal_behind", "pot_unallocated"} {
		if err := e.svc.SetAlert(ctx, id, alerts.Settings{Enabled: true, Channels: []string{"push"}}); err != nil {
			t.Fatal(err)
		}
	}
	e.snap.PotUnallocated = money.Cents(30000)
	d := civil.DateOf(e.now).AddDays(10)
	e.snap.Goals = []alerts.Goal{{ID: "g", Name: "laptop", Target: 200000, Saved: 1000, TargetDate: &d}}
	r, _ := e.svc.Run(ctx)
	if r.New != 2 || len(e.pushed) != 1 || r.Held != 1 {
		t.Fatalf("one ordinary push a day, the other waits: %+v pushed=%d", r, len(e.pushed))
	}
	e.now = e.now.Add(25 * time.Hour)
	e.svc.Run(ctx)
	if len(e.pushed) != 2 {
		t.Fatalf("the held one goes the next day: %d", len(e.pushed))
	}
}

func TestS19_3_DigestGroupsIntoOneMessage(t *testing.T) {
	e := setup(t, 12)
	ctx := context.Background()
	if err := e.svc.SetChannel(ctx, alerts.Config{Kind: "ntfy", Name: "phone", Opts: map[string]string{"url": "http://x", "topic": "t", "token": "supersecret"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"goal_behind", "pot_unallocated"} {
		e.svc.SetAlert(ctx, id, alerts.Settings{Enabled: true, Channels: []string{"phone"}, Digest: true})
	}
	e.snap.PotUnallocated = money.Cents(30000)
	d := civil.DateOf(e.now).AddDays(10)
	e.snap.Goals = []alerts.Goal{{ID: "g", Name: "laptop", Target: 200000, Saved: 1000, TargetDate: &d}}
	e.svc.Run(ctx)
	if len(e.sent) != 1 || e.sent[0].Count != 2 || !strings.Contains(e.sent[0].Title, "2 things") {
		t.Fatalf("%+v", e.sent)
	}
}

func TestS19_3_DefaultsPushOnlyFive(t *testing.T) {
	e := setup(t, 12)
	n := 0
	for id, s := range e.svc.Settings(context.Background()) {
		if s.Enabled {
			n++
			if len(s.Channels) != 1 || s.Channels[0] != "push" {
				t.Errorf("%s: %+v", id, s)
			}
		}
	}
	if n != 5 {
		t.Fatalf("%d enabled", n)
	}
}

func TestS19_3_ChannelSecretsSealedAndNeverReturned(t *testing.T) {
	e := setup(t, 12)
	ctx := context.Background()
	if err := e.svc.SetChannel(ctx, alerts.Config{Kind: "ntfy", Name: "phone", Opts: map[string]string{"url": "http://x", "topic": "t", "token": "supersecret"}}); err != nil {
		t.Fatal(err)
	}
	var raw string
	e.svc.DB.QueryRow(`SELECT value::text FROM settings WHERE key='channel:phone'`).Scan(&raw)
	if strings.Contains(raw, "supersecret") {
		t.Fatal("the token is sealed at rest")
	}
	vs, _ := e.svc.Channels(ctx)
	if len(vs) != 1 || vs[0].Opts["token"] != "" || len(vs[0].SecretsSet) != 1 || vs[0].SecretsSet[0] != "token" {
		t.Fatalf("%+v", vs)
	}
	if err := e.svc.Test(ctx, "phone"); err != nil || len(e.sent) != 1 {
		t.Fatalf("test message: %v", err)
	}
	if err := e.svc.SetChannel(ctx, alerts.Config{Kind: "ntfy", Name: "bad name", Opts: map[string]string{}}); err == nil {
		t.Fatal("a half set up channel is refused")
	}
}

func TestS19_3_InboxDismissAndSnooze(t *testing.T) {
	e := setup(t, 12)
	ctx := context.Background()
	e.snap.OverspendOpen = money.Cents(2500)
	e.svc.Run(ctx)
	in, _ := e.svc.Inbox(ctx, 10)
	e.svc.Snooze(ctx, in[0].ID, e.now.Add(48*time.Hour))
	if in, _ = e.svc.Inbox(ctx, 10); len(in) != 0 {
		t.Fatal("snoozed entries hide")
	}
	e.now = e.now.Add(49 * time.Hour)
	if in, _ = e.svc.Inbox(ctx, 10); len(in) != 1 {
		t.Fatal("and come back")
	}
	e.svc.Dismiss(ctx, in[0].ID)
	e.svc.Run(ctx)
	if in, _ = e.svc.Inbox(ctx, 10); len(in) != 0 {
		t.Fatal("dismissed stays dismissed, even when the finding persists")
	}
}

func TestS19_3_InsightDismissSnoozeAndDigest(t *testing.T) {
	e := setup(t, 18)
	e.now = time.Date(2026, 10, 25, 18, 0, 0, 0, time.UTC) // a sunday evening
	ctx := context.Background()
	e.snap.Signals = []alerts.ItemSignal{{Name: "netflix", Kind: "bill.price_change", Was: 1500, Amount: 1800}}
	feed, _ := e.svc.Feed(ctx)
	if len(feed) != 1 || feed[0].Kind != "subscription_creep" {
		t.Fatalf("%+v", feed)
	}
	ok, err := e.svc.SendWeeklyDigest(ctx)
	if !ok || err != nil || len(e.pushed) != 1 {
		t.Fatalf("digest once: %v %v", ok, err)
	}
	if ok, _ = e.svc.SendWeeklyDigest(ctx); ok {
		t.Fatal("only once a week")
	}
	e.svc.SnoozeInsight(ctx, feed[0].Key, e.now.Add(24*time.Hour))
	if f, _ := e.svc.Feed(ctx); len(f) != 0 {
		t.Fatal("snoozed")
	}
	e.now = e.now.Add(48 * time.Hour)
	if f, _ := e.svc.Feed(ctx); len(f) != 1 {
		t.Fatal("back after the snooze")
	}
	e.svc.DismissInsight(ctx, feed[0].Key)
	if f, _ := e.svc.Feed(ctx); len(f) != 0 {
		t.Fatal("dismissed")
	}
}
