//go:build integration

package api

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/backup"
	"github.com/alec-jensen/sofar/internal/jobs"
	"github.com/alec-jensen/sofar/internal/matching"
	"github.com/alec-jensen/sofar/internal/reminders"
	"github.com/alec-jensen/sofar/internal/subs"
	"github.com/alec-jensen/sofar/internal/webhooks"
)

// A9.5: a job can be delivered twice (a crash after the work and before the acknowledgement, two workers racing).
// Running every nightly handler a second time for the same moment changes nothing.
func TestA9_5_DuplicateJobDeliveryChangesNothing(t *testing.T) {
	c := signedIn(t)
	ctx := context.Background()
	seededBudget(c)
	if _, err := c.srv.Recompute.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	handlers := map[string]jobs.Handler{
		"alerts":    alerts.Handler(c.srv.Alerts),
		"subs":      subs.Handler(c.srv.Subs),
		"matching":  matching.Handler(c.srv.Matching, zerolog.Nop()),
		"reminders": reminders.Handler(c.srv.Reminders),
		"webhooks":  webhooks.Handler(c.srv.Webhooks),
	}
	state := func() string {
		h, err := backup.StateHash(ctx, c.srv.DB)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	for name, h := range handlers {
		if err := h(ctx, jobs.Job{Kind: name, Key: name + ":once"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		after := state()
		if err := h(ctx, jobs.Job{Kind: name, Key: name + ":once"}); err != nil {
			t.Fatalf("%s again: %v", name, err)
		}
		if state() != after {
			t.Errorf("%s: delivering the same job twice changed the data", name)
		}
	}
}

// A9.5: the database connections drop in the middle of a recompute (a Postgres restart). The recompute fails or
// finishes, never half-writes, and the next run produces exactly what an undisturbed one does.
func TestA9_5_ConnectionsDroppedMidRecomputeLeaveNoHalfState(t *testing.T) {
	c := signedIn(t)
	ctx := context.Background()
	seededBudget(c)
	if _, err := c.srv.Recompute.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	var want string
	if err := c.srv.DB.QueryRow(`SELECT coalesce(string_agg(month::text||input_hash||md5(state::text), ',' ORDER BY month),'') FROM month_snapshots`).Scan(&want); err != nil || want == "" {
		t.Fatalf("%v", err)
	}
	if _, err := c.srv.DB.Exec(`DELETE FROM month_snapshots`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(15 * time.Millisecond):
				c.srv.DB.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND state <> 'idle' AND query NOT LIKE '%pg_terminate_backend%'`)
			}
		}
	}()
	for i := 0; i < 3; i++ {
		c.srv.Recompute.RecomputeAll(ctx) // may fail; must not leave a half-written month
	}
	close(stop)
	wg.Wait()
	if _, err := c.srv.Recompute.RecomputeAll(ctx); err != nil {
		t.Fatalf("after the connections come back: %v", err)
	}
	var got string
	c.srv.DB.QueryRow(`SELECT coalesce(string_agg(month::text||input_hash||md5(state::text), ',' ORDER BY month),'') FROM month_snapshots`).Scan(&got)
	if got != want {
		t.Fatal("the numbers after a disturbed run differ from an undisturbed one")
	}
}

// A9.6: replaying the event log reproduces exactly the state the app holds. After edits, an undo and a redo, the
// months rebuilt from the log as of now are the months the app stored.
func TestA9_6_ReplayOfTheEventLogReproducesTheLiveState(t *testing.T) {
	c := signedIn(t)
	ctx := context.Background()
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	month := time.Now().Format("2006-01")
	a := c.must("POST", "/api/v1/transactions", fmt.Sprintf(`{"account_id":%q,"date":"%s-01","amount":-4500,"description":"COFFEE"}`, acct, month), 201)
	c.must("PATCH", "/api/v1/transactions/"+str(a["id"]), `{"category_id":"dining_out","reviewed":true}`, 200)
	b := c.must("POST", "/api/v1/transactions", fmt.Sprintf(`{"account_id":%q,"date":"%s-02","amount":-30000,"description":"TV"}`, acct, month), 201)
	c.must("PATCH", "/api/v1/transactions/"+str(b["id"]), `{"category_id":"shopping","reviewed":true}`, 200)
	c.must("PATCH", "/api/v1/transactions/"+str(a["id"]), `{"category_id":"groceries"}`, 200)
	var evID int
	c.srv.DB.QueryRow(`SELECT max(id) FROM events WHERE kind = 'overlay.set_category'`).Scan(&evID)
	c.must("POST", "/api/v1/months/"+month+"/plan-override", `{"cents":123456,"note":"a raise"}`, 200)
	// undo the recategorization, then redo it, then change a decision again
	un := c.must("POST", fmt.Sprintf("/api/v1/events/%d/undo", evID), `{}`, 200)
	c.must("POST", fmt.Sprintf("/api/v1/events/%d/redo", int(un["event_id"].(float64))), `{}`, 200)
	c.must("PATCH", "/api/v1/transactions/"+str(b["id"]), `{"category_id":"home_household"}`, 200)

	if _, err := c.srv.Recompute.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	for _, ym := range []string{previousMonth(month), month} {
		live := c.must("GET", "/api/v1/months/"+ym+"/explain", "", 200)
		got := c.must("GET", "/api/v1/months/"+ym+"/as-of?at="+url.QueryEscape(at.UTC().Format(time.RFC3339Nano)), "", 200)
		then := got["then"].(map[string]any)
		for _, f := range []string{"spend_left", "plan", "pot", "per_day"} {
			lv, ok1 := live[f].(float64)
			tv, ok2 := then[camel(f)].(float64)
			if ok1 && ok2 && lv != tv {
				t.Errorf("%s %s: the app holds %v, replaying the log gives %v", ym, f, lv, tv)
			}
		}
		if ch, _ := got["changes"].([]any); len(ch) != 0 {
			t.Errorf("%s: replaying the log as of now differs from the live month: %v", ym, ch)
		}
	}
}

func previousMonth(ym string) string {
	t, _ := time.Parse("2006-01", ym)
	return t.AddDate(0, -1, 0).Format("2006-01")
}

func camel(s string) string {
	out, up := "", true
	for _, r := range s {
		if r == '_' {
			up = true
			continue
		}
		if up {
			out += string(r - 32)
			up = false
		} else {
			out += string(r)
		}
	}
	return out
}
