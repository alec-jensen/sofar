//go:build integration

package api

import (
	"context"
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
