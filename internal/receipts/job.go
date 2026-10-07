package receipts

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"github.com/alec-jensen/sofar/internal/jobs"
)

// PurgeKind is the daily job that drops receipt files past their retention.
const PurgeKind = "receipts.purge"

// PurgePeriodic schedules one run a day, keyed by date.
func PurgePeriodic() jobs.Periodic {
	return jobs.Periodic{Kind: PurgeKind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		at := now.In(home)
		day := time.Date(at.Year(), at.Month(), at.Day(), 4, 20, 0, 0, home)
		if at.Before(day) {
			return nil
		}
		return []jobs.Key{{Key: PurgeKind + ":" + day.Format("2006-01-02"), RunAt: day}}
	}}
}

// PurgeHandler runs it.
func PurgeHandler(s *Service, log zerolog.Logger) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		n, err := s.Purge(ctx, s.RetentionDays(ctx))
		if n > 0 {
			log.Info().Int("files", n).Msg("receipt files past retention were removed")
		}
		return err
	}
}
