// Package reminders decides which pushes to send and when (S16, S19.3): the
// daily review reminder at the owner's chosen time, a weekly digest after a
// few days away, and alerts for an open overspend or a lost connection. At most
// one reminder a day, none in quiet hours, each keyed so a repeat run sends
// nothing twice. Copy is calm and lowercase.
package reminders

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/jobs"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/recompute"
)

// Kind is the job kind.
const Kind = "reminders.tick"

// Prefs are the owner's notification settings (stored in settings under "notifications").
type Prefs struct {
	ReminderHour int  `json:"reminder_hour"` // 0 to 23, home time
	QuietFrom    int  `json:"quiet_from"`    // hour quiet hours begin
	QuietTo      int  `json:"quiet_to"`      // hour they end
	Enabled      bool `json:"enabled"`       // the daily review reminder
	AwayDays     int  `json:"away_days"`     // days without opening before the digest
	Alerts       bool `json:"alerts"`        // overspend and sync problems
}

// DefaultPrefs: a reminder at 19:00, quiet from 22:00 to 08:00, a digest after 3 days away.
func DefaultPrefs() Prefs {
	return Prefs{ReminderHour: 19, QuietFrom: 22, QuietTo: 8, Enabled: true, AwayDays: 3, Alerts: true}
}

// Sender delivers a push; the real one wraps notify.Sender.
type Sender func(ctx context.Context, p notify.Payload) error

// Service sends the reminders.
type Service struct {
	DB   *sql.DB
	Rec  *recompute.Service
	Send Sender
	Now  func() time.Time
	Home *time.Location
}

// New builds a Service.
func New(db *sql.DB, rec *recompute.Service, send Sender, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Rec: rec, Send: send, Now: time.Now, Home: home}
}

// GetPrefs reads the stored preferences, or the defaults.
func (s *Service) GetPrefs(ctx context.Context) Prefs {
	p := DefaultPrefs()
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='notifications'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &p)
	}
	return p
}

// SetPrefs stores the preferences.
func (s *Service) SetPrefs(ctx context.Context, p Prefs) error {
	if p.ReminderHour < 0 || p.ReminderHour > 23 || p.QuietFrom < 0 || p.QuietFrom > 23 || p.QuietTo < 0 || p.QuietTo > 23 || p.AwayDays < 1 || p.AwayDays > 60 {
		return fmt.Errorf("reminders: hours are 0 to 23 and away days 1 to 60")
	}
	raw, _ := json.Marshal(p)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('notifications',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

func quiet(p Prefs, hour int) bool {
	if p.QuietFrom == p.QuietTo {
		return false
	}
	if p.QuietFrom < p.QuietTo {
		return hour >= p.QuietFrom && hour < p.QuietTo
	}
	return hour >= p.QuietFrom || hour < p.QuietTo
}

// once records a key and reports whether it was new.
func (s *Service) once(ctx context.Context, key, kind string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO notifications_sent (key, kind) VALUES ($1,$2) ON CONFLICT DO NOTHING`, key, kind)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Counts are the review queue numbers: how many need a look and how many look fine.
type Counts struct{ NeedLook, LookFine int }

// ReviewCounts splits unreviewed transactions by whether a suggestion is confident and unflagged.
func (s *Service) ReviewCounts(ctx context.Context) (Counts, error) {
	var c Counts
	err := s.DB.QueryRowContext(ctx, `
		SELECT count(*) FILTER (WHERE sg.txn_id IS NULL OR sg.confidence < 0.9 OR sg.flags <> '[]'::jsonb),
		       count(*) FILTER (WHERE sg.txn_id IS NOT NULL AND sg.confidence >= 0.9 AND sg.flags = '[]'::jsonb)
		FROM raw_transactions r
		LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		LEFT JOIN suggestions sg ON sg.txn_id = r.id
		WHERE NOT r.pending AND r.retired_at IS NULL AND o.reviewed_at IS NULL AND coalesce(o.hidden,false)=false`).Scan(&c.NeedLook, &c.LookFine)
	return c, err
}

func (s *Service) lastSeen(ctx context.Context) (time.Time, bool) {
	var t sql.NullTime
	s.DB.QueryRowContext(ctx, `SELECT max(last_seen_at) FROM sessions`).Scan(&t)
	return t.Time, t.Valid
}

func (s *Service) send(ctx context.Context, p notify.Payload) error {
	if s.Send == nil {
		return nil
	}
	return s.Send(ctx, p)
}

// Tick runs once an hour: it sends whichever reminders are due and not yet sent.
func (s *Service) Tick(ctx context.Context) error {
	p := s.GetPrefs(ctx)
	now := s.Now().In(s.Home)
	today := civil.DateOf(now)
	if quiet(p, now.Hour()) {
		return nil
	}
	if p.Alerts {
		if err := s.alerts(ctx, today); err != nil {
			return err
		}
	}
	counts, err := s.ReviewCounts(ctx)
	if err != nil {
		return err
	}
	total := counts.NeedLook + counts.LookFine
	// away for a few days: one weekly digest, and the prompts wait for you
	if seen, ok := s.lastSeen(ctx); ok && p.Enabled && now.Sub(seen) >= time.Duration(p.AwayDays)*24*time.Hour {
		y, w := now.ISOWeek()
		sent, err := s.once(ctx, fmt.Sprintf("digest:%d-W%02d", y, w), "digest")
		if err != nil || !sent {
			return err
		}
		return s.send(ctx, notify.Payload{Title: "sofar", Body: s.digest(ctx, today, total), Count: total, URL: "/", Tag: "sofar-digest"})
	}
	if !p.Enabled || total == 0 || now.Hour() != p.ReminderHour {
		return nil
	}
	sent, err := s.once(ctx, "review:"+today.String(), "review")
	if err != nil || !sent {
		return err
	}
	return s.send(ctx, notify.Payload{Title: "sofar", Body: fmt.Sprintf("%d need a look, %d look fine", counts.NeedLook, counts.LookFine), Count: total, URL: "/review", Tag: "sofar-review"})
}

func (s *Service) digest(ctx context.Context, today civil.Date, waiting int) string {
	body := fmt.Sprintf("%d waiting for review", waiting)
	if snap, err := s.Rec.GetSnapshot(ctx, s.DB, today.Month()); err == nil {
		body = fmt.Sprintf("%s safe to spend this month. %s", dollars(int64(snap.State.SpendLeft)), body)
	}
	return body
}

func dollars(c int64) string {
	neg := ""
	if c < 0 {
		neg, c = "-", -c
	}
	return fmt.Sprintf("%s$%d", neg, c/100)
}

// alerts sends the few things that should not wait: an overspend this month,
// and a connection that needs attention. Each is sent once per key.
func (s *Service) alerts(ctx context.Context, today civil.Date) error {
	if snap, err := s.Rec.GetSnapshot(ctx, s.DB, today.Month()); err == nil && snap.State.OverspendOpen > 0 {
		sent, err := s.once(ctx, "overspend:"+today.Month().String(), "overspend")
		if err != nil {
			return err
		}
		if sent {
			if err = s.send(ctx, notify.Payload{Title: "sofar", Body: fmt.Sprintf("you are over by %s this month. open sofar to see where it could come from", dollars(int64(snap.State.OverspendOpen))), URL: "/cover", Tag: "sofar-overspend"}); err != nil {
				return err
			}
		}
	}
	var bad int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM connections WHERE deleted_at IS NULL AND status IN ('auth_failed','subscription')`).Scan(&bad)
	if bad > 0 {
		sent, err := s.once(ctx, "connection:"+today.String(), "connection")
		if err != nil {
			return err
		}
		if sent {
			return s.send(ctx, notify.Payload{Title: "sofar", Body: "your bank connection needs attention. open sofar to connect again", URL: "/settings", Tag: "sofar-connection"})
		}
	}
	return nil
}

// Periodic runs the tick at the top of every hour.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home).Truncate(time.Hour)
		return []jobs.Key{{Key: Kind + ":" + at.Format("2006-01-02T15"), RunAt: at}}
	}}
}

// Handler runs a tick job.
func Handler(s *Service) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error { return s.Tick(ctx) }
}
