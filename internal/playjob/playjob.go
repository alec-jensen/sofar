// Package playjob runs the grove's nightly settle and its optional weekly note. Notifications are off by
// default, never more than one a day, held in quiet hours, and never about a loss or a streak.
package playjob

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/jobs"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/play"
)

// Kind is the nightly job.
const Kind = "play.settle"

// Periodic runs once a night after the day has closed, keyed by date.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home)
		day := time.Date(at.Year(), at.Month(), at.Day(), 3, 5, 0, 0, home)
		if at.Before(day) {
			return nil
		}
		return []jobs.Key{{Key: Kind + ":" + day.Format("2006-01-02"), RunAt: day}}
	}}
}

// Notifier sends the optional weekly note.
type Notifier struct {
	DB     *sql.DB
	Play   *play.Service
	Alerts *alerts.Service
	Push   func(ctx context.Context, p notify.Payload) error
	Now    func() time.Time
	Home   *time.Location
}

// Handler settles, then, if the owner turned notifications on, sends one quiet weekly note on Sunday evening.
func Handler(n *Notifier) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		if _, err := n.Play.Settle(ctx); err != nil {
			return err
		}
		return n.weekly(ctx)
	}
}

func (n *Notifier) weekly(ctx context.Context) error {
	set, err := n.Play.GetSettings(ctx)
	if err != nil || set.Level == play.LevelOff || !set.Notifications || n.Push == nil {
		return err
	}
	now := n.Now().In(n.Home)
	if now.Weekday() != time.Sunday || now.Hour() < 17 {
		return nil
	}
	if q := n.Alerts.QuietHours(ctx); q.From != q.To {
		h := now.Hour()
		inQuiet := (q.From < q.To && h >= q.From && h < q.To) || (q.From > q.To && (h >= q.From || h < q.To))
		if inQuiet {
			return nil
		}
	}
	key := "play:" + now.Format("2006-01-02")
	var sent int
	n.DB.QueryRowContext(ctx, `SELECT count(*) FROM notifications_sent WHERE kind LIKE 'play%' AND sent_at > $1`, n.Now().Add(-24*time.Hour)).Scan(&sent)
	if sent > 0 {
		return nil
	}
	ov, err := n.Play.Get(ctx)
	if err != nil || ov.Week == nil {
		return err
	}
	body := fmt.Sprintf("%s %d of %d days tended.", ov.Week.Text, ov.Week.TendedDays, ov.Week.Needed)
	if err = n.Push(ctx, notify.Payload{Title: "your grove", Body: body, URL: "/grove", Tag: "sofar-play"}); err != nil {
		return err
	}
	_, err = n.DB.ExecContext(ctx, `INSERT INTO notifications_sent (key, kind, sent_at) VALUES ($1,'play',$2) ON CONFLICT DO NOTHING`, key, now)
	return err
}
