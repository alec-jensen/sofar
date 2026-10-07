//go:build integration

package provider_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
	"github.com/alec-jensen/sofar/internal/testkit"
	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

func TestS15_TokenBucketSurvivesRestart(t *testing.T) {
	db := testkit.DB(t)
	now := time.Date(2026, 10, 5, 6, 0, 0, 0, time.UTC)
	mk := func() *provider.Budget {
		b := provider.NewBudget(db)
		b.Limit, b.Now = 3, func() time.Time { return now }
		return b
	}
	ctx := context.Background()
	first := mk()
	for i := 0; i < 3; i++ {
		if err := first.Take(ctx, "k"); err != nil {
			t.Fatal(err)
		}
	}
	// the process restarts: a fresh bucket reads the same rows
	second := mk()
	if err := second.Take(ctx, "k"); !errors.Is(err, provider.ErrBudget) {
		t.Fatalf("a restart cannot exceed the cap: %v", err)
	}
	if err := second.Take(ctx, "other-key"); err != nil {
		t.Fatalf("budgets are per access URL: %v", err)
	}
	if rem, _ := second.Remaining(ctx, "k"); rem != 0 {
		t.Fatalf("%d", rem)
	}
	now = now.Add(25 * time.Hour)
	if err := second.Take(ctx, "k"); err != nil {
		t.Fatalf("a rolling window frees tokens: %v", err)
	}
}

func TestS15_QuotaWarningPauses24h(t *testing.T) {
	db := testkit.DB(t)
	s := fakesimplefin.New(t)
	s.Accounts = []fakesimplefin.Account{{ID: "a", Name: "X", ConnID: "c", Balance: "1"}}
	s.Errlist = []map[string]string{{"code": "gen.quota", "msg": "Daily request quota nearly exceeded"}}
	now := time.Date(2026, 10, 5, 6, 0, 0, 0, time.UTC)
	b := provider.NewBudget(db)
	b.Now = func() time.Time { return now }
	c, err := simplefin.New(s.AccessURL(), []string{s.Host()}, s.Client())
	if err != nil {
		t.Fatal(err)
	}
	c.Limiter, c.Key = b, "k"
	batch, err := c.Transactions(context.Background(), provider.Window{Start: now.Add(-48 * time.Hour), End: now}, nil)
	if err != nil || len(batch.Errors) != 1 || batch.Errors[0].Kind != provider.KindQuota {
		t.Fatalf("%+v %v", batch.Errors, err)
	}
	if until, ok := b.PausedUntil(context.Background(), "k"); !ok || until.Before(time.Now().Add(23*time.Hour)) {
		t.Fatalf("paused for a day: %v %v", until, ok)
	}
	s.Reset()
	if _, _, err = c.Accounts(context.Background()); !errors.Is(err, provider.ErrPaused) || len(s.Requests()) != 0 {
		t.Fatalf("no request while paused: %v", err)
	}
}
