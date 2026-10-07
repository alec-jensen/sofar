// Package trips is trips and travel (S19.21): a trip with dates, a destination and a tag, a preview of the
// transactions that probably belong to it (applied only as one undoable bulk tag), a per-trip report in the home
// currency, and the travel-mode note that explains when the display zone differs from the calculation zone.
package trips

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/reports"
	"github.com/alec-jensen/sofar/internal/search"
)

// Errors.
var (
	ErrNotFound = errors.New("trips: not found")
	ErrInvalid  = errors.New("trips: invalid request")
)

// Service is the trips module.
type Service struct {
	DB      *sql.DB
	Reports *reports.Service
	Search  *search.Service
	Now     func() time.Time
	Home    *time.Location
}

// New builds a Service.
func New(db *sql.DB, rep *reports.Service, srch *search.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Reports: rep, Search: srch, Now: time.Now, Home: home}
}

// Trip is a trip.
type Trip struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Destination string       `json:"destination"`
	StartsOn    string       `json:"starts_on"`
	EndsOn      string       `json:"ends_on"`
	Tag         string       `json:"tag"`
	GoalID      *string      `json:"goal_id"`
	SoftTarget  *money.Cents `json:"soft_target"`
	Currency    string       `json:"currency"`
}

// Input creates or edits a trip.
type Input struct {
	Name        string
	Destination string
	StartsOn    string
	EndsOn      string
	Tag         string
	GoalID      string
	SoftTarget  money.Cents
	Currency    string
}

func (in *Input) clean() (civil.Date, civil.Date, error) {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.Tag = strings.ToLower(strings.Join(strings.Fields(in.Tag), "-"))
	if in.Tag == "" && in.Name != "" {
		in.Tag = "trip-" + strings.ToLower(strings.Join(strings.Fields(in.Name), "-"))
	}
	if in.Name == "" || len(in.Name) > 80 || len(in.Tag) > 40 || len(in.Destination) > 80 || in.SoftTarget < 0 {
		return civil.Date{}, civil.Date{}, fmt.Errorf("%w: a name, dates and a tag of up to 40 characters", ErrInvalid)
	}
	a, e1 := civil.ParseDate(in.StartsOn)
	b, e2 := civil.ParseDate(in.EndsOn)
	if e1 != nil || e2 != nil || b.Before(a) || b.DaysSince(a) > 366 {
		return a, b, fmt.Errorf("%w: dates look like 2026-10-05, and a trip ends on or after it starts, within a year", ErrInvalid)
	}
	return a, b, nil
}

const cols = `id::text, name, destination, to_char(starts_on,'YYYY-MM-DD'), to_char(ends_on,'YYYY-MM-DD'), tag, goal_id::text, soft_target, currency`

func scan(r interface{ Scan(...any) error }) (Trip, error) {
	var t Trip
	var goal sql.NullString
	var soft sql.NullInt64
	if err := r.Scan(&t.ID, &t.Name, &t.Destination, &t.StartsOn, &t.EndsOn, &t.Tag, &goal, &soft, &t.Currency); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return t, ErrNotFound
		}
		return t, err
	}
	if goal.Valid {
		t.GoalID = &goal.String
	}
	if soft.Valid {
		v := money.Cents(soft.Int64)
		t.SoftTarget = &v
	}
	return t, nil
}

func nilIf(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Create adds a trip.
func (s *Service) Create(ctx context.Context, in Input) (Trip, error) {
	a, b, err := in.clean()
	if err != nil {
		return Trip{}, err
	}
	var soft any
	if in.SoftTarget > 0 {
		soft = int64(in.SoftTarget)
	}
	var id string
	err = s.DB.QueryRowContext(ctx, `INSERT INTO trips (name, destination, starts_on, ends_on, tag, goal_id, soft_target, currency) VALUES ($1,$2,$3::date,$4::date,$5,$6::uuid,$7,upper($8)) RETURNING id::text`,
		in.Name, in.Destination, a.String(), b.String(), in.Tag, nilIf(in.GoalID), soft, in.Currency).Scan(&id)
	if err != nil {
		return Trip{}, err
	}
	return s.Get(ctx, id)
}

// Update edits one.
func (s *Service) Update(ctx context.Context, id string, in Input) (Trip, error) {
	a, b, err := in.clean()
	if err != nil {
		return Trip{}, err
	}
	var soft any
	if in.SoftTarget > 0 {
		soft = int64(in.SoftTarget)
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE trips SET name=$2, destination=$3, starts_on=$4::date, ends_on=$5::date, tag=$6, goal_id=$7::uuid, soft_target=$8, currency=upper($9) WHERE id::text=$1 AND archived_at IS NULL`,
		id, in.Name, in.Destination, a.String(), b.String(), in.Tag, nilIf(in.GoalID), soft, in.Currency)
	if err != nil {
		return Trip{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Trip{}, ErrNotFound
	}
	return s.Get(ctx, id)
}

// Get returns one.
func (s *Service) Get(ctx context.Context, id string) (Trip, error) {
	return scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM trips WHERE id::text=$1 AND archived_at IS NULL`, id))
}

// List returns trips, most recent first.
func (s *Service) List(ctx context.Context) ([]Trip, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM trips WHERE archived_at IS NULL ORDER BY starts_on DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Trip{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Archive removes a trip from the lists (its tag on transactions stays).
func (s *Service) Archive(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE trips SET archived_at=now() WHERE id::text=$1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Candidate is a transaction that probably belongs to the trip, and why.
type Candidate struct {
	ID          string      `json:"id"`
	Date        string      `json:"date"`
	Description string      `json:"description"`
	Amount      money.Cents `json:"amount"`
	Reason      string      `json:"reason"` // in_dates, abroad, destination
}

// Candidates previews what auto-tagging would tag: outflows inside the trip's dates, spending in a foreign-currency
// account in that range, and transactions that name the destination up to a week either side. Nothing is written.
func (s *Service) Candidates(ctx context.Context, id string) ([]Candidate, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	a, _ := civil.ParseDate(t.StartsOn)
	b, _ := civil.ParseDate(t.EndsOn)
	dest := strings.ToLower(strings.TrimSpace(t.Destination))
	rows, err := s.DB.QueryContext(ctx, `
		SELECT r.id::text, coalesce(r.transacted_on, r.posted_on), r.description, r.amount, ac.currency
		FROM raw_transactions r JOIN accounts ac ON ac.id = r.account_id AND ac.kind IN ('budget','tracked')
		LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE r.amount < 0 AND r.retired_at IS NULL AND coalesce(o.hidden,false) = false AND NOT (coalesce(o.tags,'{}'::text[]) @> ARRAY[$3]::text[])
		  AND coalesce(r.transacted_on, r.posted_on) BETWEEN $1::date AND $2::date
		ORDER BY coalesce(r.transacted_on, r.posted_on), r.id`, a.AddDays(-7).String(), b.AddDays(7).String(), t.Tag)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	home := "USD"
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='home_currency'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &home)
	}
	out := []Candidate{}
	for rows.Next() {
		var c Candidate
		var d time.Time
		var cur string
		var amt int64
		if err = rows.Scan(&c.ID, &d, &c.Description, &amt, &cur); err != nil {
			return nil, err
		}
		day := civil.DateOf(d)
		c.Date, c.Amount = day.String(), money.Cents(amt)
		inDates := !day.Before(a) && !day.After(b)
		switch {
		case inDates && cur != home:
			c.Reason = "abroad"
		case inDates:
			c.Reason = "in_dates"
		case dest != "" && strings.Contains(strings.ToLower(c.Description), dest):
			c.Reason = "destination"
		default:
			continue
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ApplyTag tags the chosen transactions with the trip's tag as one undoable bulk event. With no ids it tags every candidate.
func (s *Service) ApplyTag(ctx context.Context, tx *sql.Tx, actor events.Actor, id string, ids []string) (search.BulkResult, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return search.BulkResult{}, err
	}
	if len(ids) == 0 {
		cs, err := s.Candidates(ctx, id)
		if err != nil {
			return search.BulkResult{}, err
		}
		for _, c := range cs {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return search.BulkResult{}, nil
	}
	return s.Search.Apply(ctx, tx, actor, search.Op{Action: "add_tags", IDs: ids, Tags: []string{t.Tag}})
}

// DayPoint is a day's spending on the trip.
type DayPoint struct {
	Date  string      `json:"date"`
	Spent money.Cents `json:"spent"`
}

// Report is the per-trip report in the home currency.
type Report struct {
	Trip       Trip          `json:"trip"`
	Spent      money.Cents   `json:"spent"`
	PerDay     money.Cents   `json:"per_day"`
	Days       int           `json:"days"`
	ByCategory []reports.Row `json:"by_category"`
	Daily      []DayPoint    `json:"daily"`
	TargetPct  *int          `json:"target_pct"` // informational: spent as a share of the soft target
}

// Report totals what is tagged to the trip.
func (s *Service) Report(ctx context.Context, id string) (Report, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return Report{}, err
	}
	a, _ := civil.ParseDate(t.StartsOn)
	b, _ := civil.ParseDate(t.EndsOn)
	// tagged spending may land a few days outside the dates (a late posting), so read a margin of a month either side
	rep, err := s.Reports.Run(ctx, reports.Spec{Metric: "spend", GroupBy: "category", From: a.Month().AddMonths(-1).String(), To: b.Month().AddMonths(1).String(), Query: "tag:" + t.Tag, Limit: 20})
	if err != nil {
		return Report{}, err
	}
	r := Report{Trip: t, Spent: rep.Total, ByCategory: rep.Rows, Daily: []DayPoint{}, Days: b.DaysSince(a) + 1}
	if r.ByCategory == nil {
		r.ByCategory = []reports.Row{}
	}
	if r.Days > 0 {
		r.PerDay = r.Spent / money.Cents(r.Days)
	}
	if t.SoftTarget != nil && *t.SoftTarget > 0 {
		p := int(int64(r.Spent) * 100 / int64(*t.SoftTarget))
		r.TargetPct = &p
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT coalesce(r.transacted_on, r.posted_on), sum(-r.amount) FROM raw_transactions r JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE r.amount < 0 AND r.retired_at IS NULL AND NOT r.pending AND NOT o.hidden AND o.tags @> ARRAY[$1]::text[] GROUP BY 1 ORDER BY 1`, t.Tag)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var d time.Time
		var v int64
		if err = rows.Scan(&d, &v); err != nil {
			return r, err
		}
		r.Daily = append(r.Daily, DayPoint{Date: civil.DateOf(d).String(), Spent: money.Cents(v)})
	}
	return r, rows.Err()
}

// ---- travel mode ----

// Travel is the owner's travel mode: a display time zone and currency while away. It changes how things are
// shown, never how the plan is calculated.
type Travel struct {
	On       bool   `json:"on"`
	Zone     string `json:"zone"`
	Currency string `json:"currency"`
	CalcZone string `json:"calc_zone"`
	Message  string `json:"message"`
}

// GetTravel reads travel mode with the note that explains the zones.
func (s *Service) GetTravel(ctx context.Context) Travel {
	t := Travel{CalcZone: s.Home.String()}
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='travel_mode'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &t)
	}
	t.CalcZone = s.Home.String()
	t.Message = ""
	if t.On && t.Zone != "" && t.Zone != t.CalcZone {
		t.Message = fmt.Sprintf("times are shown in %s. your budget still counts days in %s, so a purchase near midnight can sit on a different day than the clock says.", t.Zone, t.CalcZone)
	}
	return t
}

// SetTravel stores it.
func (s *Service) SetTravel(ctx context.Context, on bool, zone, currency string) (Travel, error) {
	if zone != "" {
		if _, err := time.LoadLocation(zone); err != nil {
			return Travel{}, fmt.Errorf("%w: that is not a time zone like Europe/Paris", ErrInvalid)
		}
	}
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency != "" && len(currency) != 3 {
		return Travel{}, fmt.Errorf("%w: a currency is a three letter code", ErrInvalid)
	}
	raw, _ := json.Marshal(Travel{On: on, Zone: zone, Currency: currency})
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('travel_mode',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw); err != nil {
		return Travel{}, err
	}
	return s.GetTravel(ctx), nil
}
