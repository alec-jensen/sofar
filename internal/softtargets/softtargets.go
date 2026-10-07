// Package softtargets is soft targets (S19.23): optional, informational progress bars per category, group, tag or
// trip, monthly or rolling, with history, threshold alerts and a suggested target from the trailing three months.
// They are never an input to ComputeMonth: nothing in the budget path reads this package or its table.
package softtargets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/reports"
)

// Errors.
var (
	ErrNotFound = errors.New("softtargets: not found")
	ErrInvalid  = errors.New("softtargets: invalid request")
)

// Service is the soft targets module.
type Service struct {
	DB      *sql.DB
	Reports *reports.Service
	Now     func() time.Time
	Home    *time.Location
}

// New builds a Service.
func New(db *sql.DB, rep *reports.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Reports: rep, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// Target is a stored soft target.
type Target struct {
	ID       string      `json:"id"`
	Scope    string      `json:"scope"`  // category, group, tag, trip
	Ref      string      `json:"ref"`    // a category id, a group name, a tag, or a trip id
	Period   string      `json:"period"` // monthly or rolling30
	Amount   money.Cents `json:"amount"`
	AlertPct int         `json:"alert_pct"`
}

// Create stores a target.
func (s *Service) Create(ctx context.Context, scope, ref, period string, amount money.Cents, alertPct int) (Target, error) {
	if period == "" {
		period = "monthly"
	}
	if alertPct == 0 {
		alertPct = 90
	}
	ref = strings.TrimSpace(ref)
	switch scope {
	case "category", "group", "tag", "trip":
	default:
		return Target{}, fmt.Errorf("%w: a target is for a category, group, tag or trip", ErrInvalid)
	}
	if ref == "" || len(ref) > 80 || amount <= 0 || (period != "monthly" && period != "rolling30") || alertPct < 1 || alertPct > 200 {
		return Target{}, fmt.Errorf("%w: what it is for, an amount above zero, monthly or rolling, and an alert between 1 and 200 percent", ErrInvalid)
	}
	if scope == "tag" {
		ref = strings.ToLower(ref)
	}
	var t Target
	err := s.DB.QueryRowContext(ctx, `INSERT INTO soft_targets (scope, ref, period, amount, alert_pct) VALUES ($1,$2,$3,$4,$5) RETURNING id::text, scope, ref, period, amount, alert_pct`,
		scope, ref, period, int64(amount), alertPct).Scan(&t.ID, &t.Scope, &t.Ref, &t.Period, &t.Amount, &t.AlertPct)
	return t, err
}

// Delete removes a target (archived, so nothing is lost).
func (s *Service) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE soft_targets SET archived_at=now() WHERE id::text=$1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Point is a past period's spending.
type Point struct {
	Month string      `json:"month"`
	Spent money.Cents `json:"spent"`
}

// Progress is a target with how it is going. It is information: a bar and a number, never a verdict.
type Progress struct {
	Target
	Name      string      `json:"name"`
	Spent     money.Cents `json:"spent"`
	Pct       int         `json:"pct"`
	Alert     bool        `json:"alert"`     // at or past the owner's alert percentage
	History   []Point     `json:"history"`   // the last six months of the same thing
	Suggested money.Cents `json:"suggested"` // the trailing three months' average
}

// spec turns a target into a search and grouping the reports package can total.
func (s *Service) spec(ctx context.Context, t Target) (query, groupBy, key, name string, err error) {
	switch t.Scope {
	case "category":
		return "", "category", t.Ref, strings.ReplaceAll(t.Ref, "_", " "), nil
	case "group":
		return "", "group", t.Ref, t.Ref, nil
	case "tag":
		return "tag:" + t.Ref, "", "", t.Ref, nil
	default: // trip
		var tag, nm string
		if err = s.DB.QueryRowContext(ctx, `SELECT tag, name FROM trips WHERE id::text=$1`, t.Ref).Scan(&tag, &nm); err != nil {
			return "", "", "", "", ErrNotFound
		}
		return "tag:" + tag, "", "", nm, nil
	}
}

func (s *Service) one(ctx context.Context, t Target) (Progress, error) {
	q, g, k, name, err := s.spec(ctx, t)
	if err != nil {
		return Progress{}, err
	}
	p := Progress{Target: t, Name: name, History: []Point{}}
	today := s.today()
	from, to := today.Month().First(), today
	if t.Period == "rolling30" {
		from = today.AddDays(-29)
	}
	if p.Spent, err = s.Reports.SpendInDays(ctx, from, to, q, g, k); err != nil {
		return p, err
	}
	p.Pct = int(int64(p.Spent) * 100 / int64(t.Amount))
	p.Alert = p.Pct >= t.AlertPct
	var last3 money.Cents
	for i := 6; i >= 1; i-- {
		m := today.Month().AddMonths(-i)
		v, err := s.Reports.SpendInDays(ctx, m.First(), m.Last(), q, g, k)
		if err != nil {
			return p, err
		}
		p.History = append(p.History, Point{Month: m.String(), Spent: v})
		if i <= 3 {
			last3 += v
		}
	}
	p.Suggested = last3 / 3
	return p, nil
}

// List returns every target with its progress.
func (s *Service) List(ctx context.Context) ([]Progress, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id::text, scope, ref, period, amount, alert_pct FROM soft_targets WHERE archived_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	var ts []Target
	for rows.Next() {
		var t Target
		if err = rows.Scan(&t.ID, &t.Scope, &t.Ref, &t.Period, &t.Amount, &t.AlertPct); err != nil {
			rows.Close()
			return nil, err
		}
		ts = append(ts, t)
	}
	rows.Close()
	out := []Progress{}
	for _, t := range ts {
		p, err := s.one(ctx, t)
		if errors.Is(err, ErrNotFound) {
			continue // its trip was removed
		}
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Suggest proposes a target amount for something: the average of the last three months.
func (s *Service) Suggest(ctx context.Context, scope, ref string) (money.Cents, error) {
	p, err := s.one(ctx, Target{Scope: scope, Ref: ref, Period: "monthly", Amount: 1, AlertPct: 100})
	return p.Suggested, err
}
