package webhooks

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/jobs"
)

// Kind is the job that notices what happened and delivers it, every minute.
const Kind = "webhooks.run"

// Periodic runs it every minute, keyed by the minute so catch-up is safe.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home).Truncate(time.Minute)
		return []jobs.Key{{Key: Kind + ":" + at.Format("2006-01-02T15:04"), RunAt: at}}
	}}
}

// Handler runs it.
func Handler(s *Service) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		if _, err := s.Dispatch(ctx); err != nil {
			return err
		}
		_, err := s.Deliver(ctx)
		return err
	}
}

type cursors struct {
	Events  int64     `json:"events"`
	Txns    time.Time `json:"txns"`
	Alerts  int64     `json:"alerts"`
	Syncs   int64     `json:"syncs"`
	Jobs    int64     `json:"jobs"`
	Started bool      `json:"started"`
}

// same compares positions. Times are compared as instants: the saved one comes back from JSON and the fresh one
// from the database, and on a UTC server the two carry different zone values for the same moment, so == would
// call every quiet minute a change and rewrite the row.
func (c cursors) same(o cursors) bool {
	return c.Events == o.Events && c.Alerts == o.Alerts && c.Syncs == o.Syncs && c.Jobs == o.Jobs && c.Started == o.Started && c.Txns.Equal(o.Txns)
}

func (s *Service) loadCursors(ctx context.Context) cursors {
	var c cursors
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='webhook_cursors'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &c)
	}
	return c
}

func (s *Service) saveCursors(ctx context.Context, c cursors) error {
	if s.loadCursors(ctx).same(c) {
		return nil // nothing moved: do not write, so a quiet minute leaves the database alone
	}
	raw, _ := json.Marshal(c)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('webhook_cursors',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

func capIDs(ids []string) ([]string, int) {
	n := len(ids)
	sort.Strings(ids)
	if len(ids) > 100 {
		ids = ids[:100]
	}
	return ids, n
}

// Dispatch looks for what happened since last time and queues events for the webhooks that want them. The first run
// only records where things stand, so turning webhooks on never replays history. Events carry ids and counts only.
func (s *Service) Dispatch(ctx context.Context) (int, error) {
	c := s.loadCursors(ctx)
	var maxEv, maxAl, maxSy, maxJob int64
	var maxTxn time.Time
	s.DB.QueryRowContext(ctx, `SELECT coalesce(max(id),0) FROM events`).Scan(&maxEv)
	s.DB.QueryRowContext(ctx, `SELECT coalesce(max(id),0) FROM alert_inbox`).Scan(&maxAl)
	s.DB.QueryRowContext(ctx, `SELECT coalesce(max(id),0) FROM sync_runs`).Scan(&maxSy)
	s.DB.QueryRowContext(ctx, `SELECT coalesce(max(id),0) FROM jobs WHERE kind='rollover' AND done_at IS NOT NULL`).Scan(&maxJob)
	s.DB.QueryRowContext(ctx, `SELECT coalesce(max(first_seen_at), '-infinity') FROM raw_transactions`).Scan(&maxTxn)
	if !c.Started {
		c = cursors{Events: maxEv, Alerts: maxAl, Syncs: maxSy, Jobs: maxJob, Txns: maxTxn, Started: true}
		return 0, s.saveCursors(ctx, c)
	}
	queued := 0
	emit := func(event string, data map[string]any) error {
		n, err := s.Emit(ctx, event, data)
		queued += n
		return err
	}

	// new transactions
	if maxTxn.After(c.Txns) {
		rows, err := s.DB.QueryContext(ctx, `SELECT id::text FROM raw_transactions WHERE first_seen_at > $1 AND first_seen_at <= $2`, c.Txns, maxTxn)
		if err != nil {
			return queued, err
		}
		var ids []string
		for rows.Next() {
			var id string
			rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		if len(ids) > 0 {
			shown, n := capIDs(ids)
			if err = emit("transaction.created", map[string]any{"ids": shown, "count": n}); err != nil {
				return queued, err
			}
		}
	}

	// decisions: edits, reviews, goals completed, emergency fund moves
	if maxEv > c.Events {
		rows, err := s.DB.QueryContext(ctx, `SELECT e.kind, e.subject_id, e.payload::text FROM events e WHERE e.id > $1 AND e.id <= $2 AND e.kind <> 'undo' AND e.actor = 'user'
			AND NOT EXISTS (SELECT 1 FROM events u WHERE u.reverses = e.id) ORDER BY e.id`, c.Events, maxEv)
		if err != nil {
			return queued, err
		}
		updated, reviewed := map[string]bool{}, map[string]bool{}
		var goals []string
		var ef int
		for rows.Next() {
			var kind, subject, payload string
			rows.Scan(&kind, &subject, &payload)
			var p map[string]any
			json.Unmarshal([]byte(payload), &p)
			switch {
			case kind == "overlay.set_reviewed":
				if p["reviewed"] == true {
					reviewed[subject] = true
				}
			case len(kind) > 8 && kind[:8] == "overlay.":
				updated[subject] = true
			case kind == "goal.change" && p["change"] == "complete":
				goals = append(goals, subject)
			case kind == "budget.event" && p["source"] == "ef":
				ef++
			}
		}
		rows.Close()
		list := func(m map[string]bool) []string {
			var out []string
			for k := range m {
				out = append(out, k)
			}
			return out
		}
		if len(updated) > 0 {
			shown, n := capIDs(list(updated))
			if err = emit("transaction.updated", map[string]any{"ids": shown, "count": n}); err != nil {
				return queued, err
			}
		}
		if len(reviewed) > 0 {
			shown, n := capIDs(list(reviewed))
			if err = emit("review.completed", map[string]any{"ids": shown, "count": n}); err != nil {
				return queued, err
			}
		}
		for _, g := range goals {
			if err = emit("goal.completed", map[string]any{"goal_id": g}); err != nil {
				return queued, err
			}
		}
		if ef > 0 {
			if err = emit("ef.withdrawn", map[string]any{"count": ef}); err != nil {
				return queued, err
			}
		}
	}

	// alerts: every inbox entry is alert.fired, and two of them have events of their own
	if maxAl > c.Alerts {
		rows, err := s.DB.QueryContext(ctx, `SELECT id, alert_id FROM alert_inbox WHERE id > $1 AND id <= $2 ORDER BY id`, c.Alerts, maxAl)
		if err != nil {
			return queued, err
		}
		type al struct {
			id int64
			a  string
		}
		var as []al
		for rows.Next() {
			var x al
			rows.Scan(&x.id, &x.a)
			as = append(as, x)
		}
		rows.Close()
		for _, x := range as {
			d := map[string]any{"alert_id": x.a, "inbox_id": x.id}
			if err = emit("alert.fired", d); err != nil {
				return queued, err
			}
			switch x.a {
			case "overspend":
				err = emit("overspend.created", d)
			case "pot_unallocated":
				err = emit("pot.created", d)
			}
			if err != nil {
				return queued, err
			}
		}
	}

	// failed syncs
	if maxSy > c.Syncs {
		var n int
		s.DB.QueryRowContext(ctx, `SELECT count(*) FROM sync_runs WHERE id > $1 AND id <= $2 AND result NOT IN ('', 'ok', 'success')`, c.Syncs, maxSy).Scan(&n)
		if n > 0 {
			if err := emit("sync.failed", map[string]any{"count": n}); err != nil {
				return queued, err
			}
		}
	}

	// month rollovers
	if maxJob > c.Jobs {
		var n int
		s.DB.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind='rollover' AND done_at IS NOT NULL AND id > $1 AND id <= $2`, c.Jobs, maxJob).Scan(&n)
		if n > 0 {
			if err := emit("rollover.completed", map[string]any{"count": n}); err != nil {
				return queued, err
			}
		}
	}
	c.Events, c.Txns, c.Alerts, c.Syncs, c.Jobs = maxEv, maxTxn, maxAl, maxSy, maxJob
	return queued, s.saveCursors(ctx, c)
}
