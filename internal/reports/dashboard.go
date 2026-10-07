package reports

import (
	"context"
	"fmt"
)

// CardKinds are the dashboard cards of S19.20. "view" shows a saved search; "report" a saved report.
var CardKinds = []string{"hero", "per_day", "pot", "timeline", "review_queue", "insights", "goals", "emergency_fund", "discretionary", "owed", "net_worth", "view", "report"}

// Card is one place on the dashboard.
type Card struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Enabled bool   `json:"enabled"`
}

// DefaultLayout is what a new install shows: the number, the day, what needs a look, what is coming.
func DefaultLayout() []Card {
	on := map[string]bool{"hero": true, "per_day": true, "review_queue": true, "timeline": true, "pot": true, "goals": true, "owed": true, "insights": true}
	var out []Card
	for _, k := range CardKinds {
		if k == "view" || k == "report" {
			continue
		}
		out = append(out, Card{Kind: k, Enabled: on[k]})
	}
	return out
}

// Layout returns the saved dashboard, or the default when none was saved.
func (s *Service) Layout(ctx context.Context) ([]Card, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT kind, ref, enabled FROM dashboard_cards ORDER BY position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Card
	for rows.Next() {
		var c Card
		if err = rows.Scan(&c.Kind, &c.Ref, &c.Enabled); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return DefaultLayout(), nil
	}
	return out, nil
}

// SetLayout replaces the dashboard. Cards of kind view and report must name a saved search or report.
func (s *Service) SetLayout(ctx context.Context, cards []Card) error {
	if len(cards) > 40 {
		return fmt.Errorf("%w: at most 40 cards", ErrInvalid)
	}
	known := map[string]bool{}
	for _, k := range CardKinds {
		known[k] = true
	}
	for _, c := range cards {
		if !known[c.Kind] {
			return fmt.Errorf("%w: %q is not a card", ErrInvalid, c.Kind)
		}
		switch c.Kind {
		case "view":
			var n int
			if s.DB.QueryRowContext(ctx, `SELECT count(*) FROM saved_searches WHERE id::text=$1 AND archived_at IS NULL`, c.Ref).Scan(&n) != nil || n == 0 {
				return fmt.Errorf("%w: a view card names a saved search", ErrInvalid)
			}
		case "report":
			var n int
			if s.DB.QueryRowContext(ctx, `SELECT count(*) FROM saved_reports WHERE id::text=$1 AND archived_at IS NULL`, c.Ref).Scan(&n) != nil || n == 0 {
				return fmt.Errorf("%w: a report card names a saved report", ErrInvalid)
			}
		default:
			if c.Ref != "" {
				return fmt.Errorf("%w: only view and report cards take a reference", ErrInvalid)
			}
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM dashboard_cards`); err != nil {
		return err
	}
	for i, c := range cards {
		if _, err = tx.ExecContext(ctx, `INSERT INTO dashboard_cards (position, kind, ref, enabled) VALUES ($1,$2,$3,$4)`, i, c.Kind, c.Ref, c.Enabled); err != nil {
			return err
		}
	}
	return tx.Commit()
}
