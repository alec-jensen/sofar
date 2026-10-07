// Package tax is the optional tax module (S19.22): a set-aside percentage (applied by the plan from last month's
// self-employment income), quarterly reminder dates, deductible tags and a year-end export, and a mileage log.
// It is informational only and is not tax advice.
package tax

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Errors.
var (
	ErrNotFound = errors.New("tax: not found")
	ErrInvalid  = errors.New("tax: invalid request")
)

// Notice is shown with every tax screen and export.
const Notice = "informational only, not tax advice."

// Service is the tax module.
type Service struct {
	DB   *sql.DB
	Now  func() time.Time
	Home *time.Location
}

// New builds a Service.
func New(db *sql.DB, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// Settings are the owner's tax choices. Off unless the owner turns it on.
type Settings struct {
	Enabled       bool     `json:"enabled"`
	SetAsideBP    int      `json:"set_aside_bp"`
	ReminderDates []string `json:"reminder_dates"`
	Notice        string   `json:"notice"`
}

// Get reads the settings.
func (s *Service) Get(ctx context.Context) (Settings, error) {
	st := Settings{ReminderDates: []string{}, Notice: Notice}
	var raw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT enabled, set_aside_bp, reminder_dates FROM tax_settings WHERE id=1`).Scan(&st.Enabled, &st.SetAsideBP, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	json.Unmarshal(raw, &st.ReminderDates)
	if st.ReminderDates == nil {
		st.ReminderDates = []string{}
	}
	return st, nil
}

// Set stores them. The set-aside is a percentage of last month's self-employment income, 0 to 100.
func (s *Service) Set(ctx context.Context, in Settings) (Settings, error) {
	if in.SetAsideBP < 0 || in.SetAsideBP > 10000 || len(in.ReminderDates) > 12 {
		return in, fmt.Errorf("%w: a percentage from 0 to 100 and up to 12 reminder dates", ErrInvalid)
	}
	seen := map[string]bool{}
	var dates []string
	for _, d := range in.ReminderDates {
		if _, err := civil.ParseDate(d); err != nil {
			return in, fmt.Errorf("%w: reminder dates look like 2026-04-15", ErrInvalid)
		}
		if !seen[d] {
			seen[d] = true
			dates = append(dates, d)
		}
	}
	sort.Strings(dates)
	raw, _ := json.Marshal(dates)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO tax_settings (id, enabled, set_aside_bp, reminder_dates) VALUES (1,$1,$2,$3)
		ON CONFLICT (id) DO UPDATE SET enabled=EXCLUDED.enabled, set_aside_bp=EXCLUDED.set_aside_bp, reminder_dates=EXCLUDED.reminder_dates`, in.Enabled, in.SetAsideBP, raw)
	if err != nil {
		return in, err
	}
	return s.Get(ctx)
}

// Reminder is an estimated-payment date coming up.
type Reminder struct {
	Date string `json:"date"`
	Days int    `json:"days"`
}

// Upcoming lists reminder dates within a number of days, soonest first. Off means none.
func (s *Service) Upcoming(ctx context.Context, within int) ([]Reminder, error) {
	st, err := s.Get(ctx)
	if err != nil || !st.Enabled {
		return []Reminder{}, err
	}
	today := s.today()
	out := []Reminder{}
	for _, d := range st.ReminderDates {
		day, _ := civil.ParseDate(d)
		if n := day.DaysSince(today); n >= 0 && n <= within {
			out = append(out, Reminder{Date: d, Days: n})
		}
	}
	return out, nil
}

// ---- mileage ----

// Trip is one mileage entry. Miles are kept in tenths.
type Trip struct {
	ID      string  `json:"id"`
	Date    string  `json:"date"`
	Miles   float64 `json:"miles"`
	Purpose string  `json:"purpose"`
}

// AddMileage logs a drive.
func (s *Service) AddMileage(ctx context.Context, date string, milesTenths int, purpose string) (Trip, error) {
	d, err := civil.ParseDate(date)
	if err != nil || milesTenths <= 0 || milesTenths > 100000 || len(purpose) > 200 {
		return Trip{}, fmt.Errorf("%w: a date, miles above zero and a short purpose", ErrInvalid)
	}
	var id string
	if err = s.DB.QueryRowContext(ctx, `INSERT INTO mileage_log (on_date, miles_e1, purpose) VALUES ($1::date,$2,$3) RETURNING id::text`, d.String(), milesTenths, purpose).Scan(&id); err != nil {
		return Trip{}, err
	}
	return Trip{ID: id, Date: d.String(), Miles: float64(milesTenths) / 10, Purpose: purpose}, nil
}

// Mileage lists a year's entries and their total in tenths of a mile.
func (s *Service) Mileage(ctx context.Context, year int) ([]Trip, int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id::text, to_char(on_date,'YYYY-MM-DD'), miles_e1, purpose FROM mileage_log WHERE extract(year from on_date) = $1 ORDER BY on_date, id`, year)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Trip{}
	total := 0
	for rows.Next() {
		var t Trip
		var m int
		if err = rows.Scan(&t.ID, &t.Date, &m, &t.Purpose); err != nil {
			return nil, 0, err
		}
		t.Miles = float64(m) / 10
		total += m
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// DeleteMileage removes an entry.
func (s *Service) DeleteMileage(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM mileage_log WHERE id::text=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- year-end export ----

// ExportRow is one category of deductible spending.
type ExportRow struct {
	Category string      `json:"category"`
	Tag      string      `json:"tag"`
	Count    int         `json:"count"`
	Total    money.Cents `json:"total"`
}

// Export is the year-end summary by category and deductible tag, with mileage.
type Export struct {
	Year        int         `json:"year"`
	Rows        []ExportRow `json:"rows"`
	Total       money.Cents `json:"total"`
	MilesTenths int         `json:"miles_tenths"`
	Notice      string      `json:"notice"`
}

// YearEnd sums a year's spending carrying a tag typed "tax_deductible", by category and tag, net of reimbursements,
// with split parts in their own categories. It reads only; the owner decides what is deductible.
func (s *Service) YearEnd(ctx context.Context, year int) (Export, error) {
	ex := Export{Year: year, Rows: []ExportRow{}, Notice: Notice}
	rows, err := s.DB.QueryContext(ctx, `
		WITH lines AS (
		  SELECT r.id, coalesce(o.category_id,'') AS cat, lower(t) AS tag,
		         -(r.amount + coalesce((SELECT sum(l.amount) FROM links l WHERE l.expense_txn_id = r.id AND l.part_no IS NULL AND l.state IN ('tentative','confirmed')),0)) AS amt
		  FROM raw_transactions r JOIN transaction_overlays o ON o.raw_txn_id = r.id, unnest(o.tags) t
		  WHERE r.amount < 0 AND r.retired_at IS NULL AND NOT r.pending AND NOT o.hidden AND extract(year from coalesce(r.transacted_on, r.posted_on)) = $1
		    AND NOT EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id = r.id)
		  UNION ALL
		  SELECT r.id, sp.category_id, lower(t), -(sp.amount + CASE WHEN sp.amount < 0 THEN coalesce((SELECT sum(l.amount) FROM links l WHERE l.expense_txn_id = r.id AND l.part_no = sp.part_no AND l.state IN ('tentative','confirmed')),0) ELSE 0 END)
		  FROM txn_splits sp JOIN raw_transactions r ON r.id = sp.raw_txn_id LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id, unnest(sp.tags || coalesce(o.tags,'{}'::text[])) t
		  WHERE sp.amount < 0 AND r.retired_at IS NULL AND NOT r.pending AND NOT coalesce(o.hidden,false) AND extract(year from coalesce(r.transacted_on, r.posted_on)) = $1
		)
		SELECT coalesce(c.name,'uncategorized'), l.tag, count(DISTINCT l.id), sum(l.amt) FROM lines l JOIN tag_defs d ON d.name = l.tag AND d.kind = 'tax_deductible'
		LEFT JOIN categories c ON c.id = l.cat GROUP BY 1, 2 ORDER BY 1, 2`, year)
	if err != nil {
		return ex, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ExportRow
		var amt int64
		if err = rows.Scan(&r.Category, &r.Tag, &r.Count, &amt); err != nil {
			return ex, err
		}
		r.Total = money.Cents(amt)
		ex.Rows = append(ex.Rows, r)
		ex.Total += r.Total
	}
	if err = rows.Err(); err != nil {
		return ex, err
	}
	_, ex.MilesTenths, err = s.Mileage(ctx, year)
	return ex, err
}

// CSV writes the export as a spreadsheet, neutralizing cells that begin like a formula.
func (e Export) CSV(w io.Writer) error {
	cw := csv.NewWriter(w)
	cell := func(v string) string {
		if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
			return "'" + v
		}
		return v
	}
	cw.Write([]string{"category", "tag", "transactions", "total"})
	for _, r := range e.Rows {
		cw.Write([]string{cell(r.Category), cell(r.Tag), fmt.Sprint(r.Count), fmt.Sprintf("%d.%02d", int64(r.Total)/100, abs(int64(r.Total))%100)})
	}
	cw.Write([]string{"total", "", "", fmt.Sprintf("%d.%02d", int64(e.Total)/100, abs(int64(e.Total))%100)})
	cw.Write([]string{"miles", "", "", fmt.Sprintf("%d.%d", e.MilesTenths/10, e.MilesTenths%10)})
	cw.Write([]string{e.Notice})
	cw.Flush()
	return cw.Error()
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
