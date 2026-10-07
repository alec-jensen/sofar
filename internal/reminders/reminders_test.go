//go:build integration

package reminders_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/reminders"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *reminders.Service
	sent []notify.Payload
	now  time.Time
	acct string
	n    int
}

func setup(t *testing.T) *env {
	t.Helper()
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	rec := recompute.New(db, reg, led, time.UTC)
	e := &env{t: t, db: db, now: time.Date(2026, 10, 5, 19, 5, 0, 0, time.UTC)}
	rec.Now = func() time.Time { return e.now }
	e.svc = reminders.New(db, rec, func(_ context.Context, p notify.Payload) error { e.sent = append(e.sent, p); return nil }, time.UTC)
	e.svc.Now = func() time.Time { return e.now }
	e.acct = testkit.Account(t, db, "checking")
	return e
}

// unreviewed adds n waiting transactions; a confidence above zero gives them a suggestion.
func (e *env) unreviewed(n int, conf float64) {
	for i := 0; i < n; i++ {
		e.n++
		var id string
		if err := e.db.QueryRow(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description) VALUES ($1,$2,'2026-10-02',-1000,'X') RETURNING id`, e.acct, fmt.Sprint("t", e.n)).Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		if conf > 0 {
			if _, err := e.db.Exec(`INSERT INTO suggestions (txn_id, category_id, source, confidence) VALUES ($1,'groceries','rule',$2)`, id, conf); err != nil {
				e.t.Fatal(err)
			}
		}
	}
}

func (e *env) tick() {
	e.t.Helper()
	if err := e.svc.Tick(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) seen(at time.Time) {
	e.db.Exec(`DELETE FROM sessions`)
	e.db.Exec(`INSERT INTO users (id, username, password_hash) VALUES (1,'a','h') ON CONFLICT DO NOTHING`)
	if _, err := e.db.Exec(`INSERT INTO sessions (token_hash, user_id, last_seen_at, expires_at) VALUES ('x',1,$1,$2)`, at, at.AddDate(1, 0, 0)); err != nil {
		e.t.Fatal(err)
	}
}

func TestS16_DailyReminderSaysHowManyNeedALook(t *testing.T) {
	e := setup(t)
	e.unreviewed(2, 0)
	e.unreviewed(3, 0.97)
	e.seen(e.now.Add(-time.Hour))
	e.tick()
	if len(e.sent) != 1 || e.sent[0].Body != "2 need a look, 3 look fine" || e.sent[0].Count != 5 {
		t.Fatalf("%+v", e.sent)
	}
	e.tick()
	e.now = e.now.Add(20 * time.Minute)
	e.tick()
	if len(e.sent) != 1 {
		t.Fatalf("at most one reminder a day: %d", len(e.sent))
	}
	e.now = e.now.AddDate(0, 0, 1)
	e.seen(e.now.Add(-time.Hour))
	e.tick()
	if len(e.sent) != 2 {
		t.Fatal("and one the next day")
	}
}

func TestS16_NothingOutsideTheHourOrInQuietHours(t *testing.T) {
	e := setup(t)
	e.unreviewed(2, 0)
	e.seen(e.now)
	e.now = time.Date(2026, 10, 5, 14, 0, 0, 0, time.UTC)
	e.tick()
	if len(e.sent) != 0 {
		t.Fatal("only at the chosen hour")
	}
	if err := e.svc.SetPrefs(context.Background(), reminders.Prefs{ReminderHour: 23, QuietFrom: 22, QuietTo: 8, Enabled: true, AwayDays: 3, Alerts: true}); err != nil {
		t.Fatal(err)
	}
	e.now = time.Date(2026, 10, 5, 23, 0, 0, 0, time.UTC)
	e.tick()
	if len(e.sent) != 0 {
		t.Fatal("quiet hours win over the reminder hour")
	}
	if err := e.svc.SetPrefs(context.Background(), reminders.Prefs{ReminderHour: 25}); err == nil {
		t.Fatal("hours are validated")
	}
	if e.svc.GetPrefs(context.Background()).ReminderHour != 23 {
		t.Fatal("prefs persist")
	}
}

func TestS16_NoReminderWhenTheQueueIsEmptyOrDisabled(t *testing.T) {
	e := setup(t)
	e.seen(e.now)
	e.tick()
	if len(e.sent) != 0 {
		t.Fatal("nothing to review, nothing to say")
	}
	e.unreviewed(1, 0)
	p := reminders.DefaultPrefs()
	p.Enabled = false
	e.svc.SetPrefs(context.Background(), p)
	e.tick()
	if len(e.sent) != 0 {
		t.Fatal("disabled")
	}
}

func TestS16_WeeklyDigestAfterThreeDaysAway(t *testing.T) {
	e := setup(t)
	e.unreviewed(4, 0)
	e.seen(e.now.AddDate(0, 0, -4))
	e.tick()
	if len(e.sent) != 1 || e.sent[0].Tag != "sofar-digest" || e.sent[0].Count != 4 {
		t.Fatalf("a digest instead of the daily reminder: %+v", e.sent)
	}
	e.now = e.now.Add(24 * time.Hour)
	e.tick()
	if len(e.sent) != 1 {
		t.Fatal("one digest a week while you are away")
	}
	e.now = e.now.AddDate(0, 0, 7)
	e.tick()
	if len(e.sent) != 2 {
		t.Fatalf("and another a week later: %d", len(e.sent))
	}
}

func TestS16_AlertsOnLostConnectionOnce(t *testing.T) {
	e := setup(t)
	e.seen(e.now)
	e.db.Exec(`INSERT INTO connections (access_sealed, budget_key, bridge_host, status) VALUES ('\x00','k','x','auth_failed')`)
	e.tick()
	e.now = e.now.Add(time.Hour)
	e.tick()
	if len(e.sent) != 1 || e.sent[0].Tag != "sofar-connection" {
		t.Fatalf("one alert a day: %+v", e.sent)
	}
	p := reminders.DefaultPrefs()
	p.Alerts = false
	e.svc.SetPrefs(context.Background(), p)
	e.now = e.now.AddDate(0, 0, 1)
	e.tick()
	if len(e.sent) != 1 {
		t.Fatal("alerts can be turned off")
	}
}
