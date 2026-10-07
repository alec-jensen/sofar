package subs

import (
	"context"
	"time"

	"github.com/alec-jensen/sofar/internal/jobs"
)

// Kind is the daily job: verify cancellations and notice trials that converted.
const Kind = "subs.check"

// Periodic runs once a day after the morning sync, keyed by date.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home)
		day := time.Date(at.Year(), at.Month(), at.Day(), 5, 10, 0, 0, home)
		if at.Before(day) {
			return nil
		}
		return []jobs.Key{{Key: Kind + ":" + day.Format("2006-01-02"), RunAt: day}}
	}}
}

// Handler runs it.
func Handler(s *Service) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		if err := s.Check(ctx); err != nil {
			return err
		}
		_, err := s.SettleTrials(ctx)
		return err
	}
}
