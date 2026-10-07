package fx

import (
	"context"
	"time"

	"github.com/alec-jensen/sofar/internal/jobs"
)

// Kind is the daily job that warms the rate cache.
const Kind = "fx.refresh"

// Periodic runs once a day after the markets have priced, keyed by date.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home)
		day := time.Date(at.Year(), at.Month(), at.Day(), 6, 15, 0, 0, home)
		if at.Before(day) {
			return nil
		}
		return []jobs.Key{{Key: Kind + ":" + day.Format("2006-01-02"), RunAt: day}}
	}}
}

// Handler runs it.
func Handler(s *Service) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		_, err := s.Refresh(ctx)
		return err
	}
}
