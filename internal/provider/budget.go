package provider

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	// ErrBudget means every request in the rolling window is spent.
	ErrBudget = errors.New("provider: the request budget is spent")
	// ErrPaused means a quota warning paused requests.
	ErrPaused = errors.New("provider: requests are paused after a quota warning")
)

// Budget is a persisted token bucket: Limit requests per rolling Window per
// key, stored as one row per request so a restart cannot exceed the cap (ADR-0020).
type Budget struct {
	DB     *sql.DB
	Limit  int
	Window time.Duration
	Now    func() time.Time
}

// NewBudget is 20 requests per rolling 24 hours (the provider allows about 24).
func NewBudget(db *sql.DB) *Budget {
	return &Budget{DB: db, Limit: 20, Window: 24 * time.Hour, Now: time.Now}
}

// Take spends one request, or fails with ErrBudget or ErrPaused.
func (b *Budget) Take(ctx context.Context, key string) error {
	tx, err := b.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "budget:"+key); err != nil {
		return err
	}
	now := b.Now()
	var until sql.NullTime
	if err = tx.QueryRowContext(ctx, `SELECT paused_until FROM provider_pause WHERE key=$1`, key).Scan(&until); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if until.Valid && until.Time.After(now) {
		return ErrPaused
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM provider_budget WHERE key=$1 AND taken_at < $2`, key, now.Add(-b.Window)); err != nil {
		return err
	}
	var used int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM provider_budget WHERE key=$1`, key).Scan(&used); err != nil {
		return err
	}
	if used >= b.Limit {
		return ErrBudget
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO provider_budget (key, taken_at) VALUES ($1,$2)`, key, now); err != nil {
		return err
	}
	return tx.Commit()
}

// Remaining is how many requests are left in the window.
func (b *Budget) Remaining(ctx context.Context, key string) (int, error) {
	var used int
	err := b.DB.QueryRowContext(ctx, `SELECT count(*) FROM provider_budget WHERE key=$1 AND taken_at >= $2`, key, b.Now().Add(-b.Window)).Scan(&used)
	return max(0, b.Limit-used), err
}

// Pause stops requests for the key until the time.
func (b *Budget) Pause(ctx context.Context, key string, until time.Time) error {
	_, err := b.DB.ExecContext(ctx, `INSERT INTO provider_pause (key, paused_until) VALUES ($1,$2)
		ON CONFLICT (key) DO UPDATE SET paused_until=GREATEST(provider_pause.paused_until, EXCLUDED.paused_until)`, key, until)
	return err
}

// PausedUntil reports an active pause.
func (b *Budget) PausedUntil(ctx context.Context, key string) (time.Time, bool) {
	var until time.Time
	if err := b.DB.QueryRowContext(ctx, `SELECT paused_until FROM provider_pause WHERE key=$1`, key).Scan(&until); err != nil || !until.After(b.Now()) {
		return time.Time{}, false
	}
	return until, true
}
