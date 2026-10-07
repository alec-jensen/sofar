package alerts

import (
	"context"
	"time"

	"github.com/alec-jensen/sofar/internal/jobs"
)

// Kind is the hourly job: notice what is new, deliver what is due, send the weekly digest.
const Kind = "alerts.run"

// Periodic schedules one run an hour, keyed by the hour so catch-up is safe.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home).Truncate(time.Hour)
		return []jobs.Key{{Key: Kind + ":" + at.Format("2006-01-02T15"), RunAt: at}}
	}}
}

// Handler runs it.
func Handler(s *Service) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		if _, err := s.Run(ctx); err != nil {
			return err
		}
		_, err := s.SendWeeklyDigest(ctx)
		return err
	}
}
