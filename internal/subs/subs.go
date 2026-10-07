// Package subs is subscription and bill intelligence (S19.10): what recurring things cost over a year, how their
// prices moved, which renewals are coming, which look like the same service twice, trials that will convert,
// cancellations to verify, and negotiations to track. It reads; it only writes its own small tables.
package subs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
)

// Errors.
var (
	ErrNotFound = errors.New("subs: not found")
	ErrInvalid  = errors.New("subs: invalid request")
)

// Service is subscription intelligence.
type Service struct {
	DB   *sql.DB
	Rec  *recurring.Service
	Now  func() time.Time
	Home *time.Location
}

// New builds a Service.
func New(db *sql.DB, rec *recurring.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Rec: rec, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// PricePoint is one charge.
type PricePoint struct {
	Date   string      `json:"date"`
	Amount money.Cents `json:"amount"`
}

// Row is one subscription or bill with what it costs.
type Row struct {
	ItemID    string       `json:"item_id"`
	Name      string       `json:"name"`
	Kind      string       `json:"kind"`
	Amount    money.Cents  `json:"amount"`
	PerYear   int          `json:"per_year"` // occurrences in a year
	Annual    money.Cents  `json:"annual"`
	Monthly   money.Cents  `json:"monthly"`   // the annual cost spread over twelve months
	Next      string       `json:"next"`      // next renewal date, or ""
	History   []PricePoint `json:"history"`   // charges, oldest first
	Increases []PricePoint `json:"increases"` // the dates the price went up, with the new amount
	Group     string       `json:"group"`
}

// Duplicate says several subscriptions look like the same kind of service.
type Duplicate struct {
	Group string   `json:"group"`
	Names []string `json:"names"`
	Why   string   `json:"why"`
}

// Renewal is a charge coming up.
type Renewal struct {
	Date   string      `json:"date"`
	Name   string      `json:"name"`
	Amount money.Cents `json:"amount"`
}

// Overview is the whole picture.
type Overview struct {
	Rows       []Row       `json:"rows"`
	Monthly    money.Cents `json:"monthly_total"`
	Annual     money.Cents `json:"annual_total"`
	Renewals   []Renewal   `json:"renewals"`
	Duplicates []Duplicate `json:"duplicates"`
}

// charges returns past outflows at a merchant key, oldest first.
func (s *Service) charges(ctx context.Context, key string, since civil.Date) ([]PricePoint, error) {
	words := strings.Fields(key)
	if len(words) == 0 {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT coalesce(r.transacted_on, r.posted_on), r.amount, r.description FROM raw_transactions r
		LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE r.amount < 0 AND r.retired_at IS NULL AND NOT r.pending AND coalesce(o.hidden,false)=false AND r.posted_on >= $1::date
		  AND r.description ILIKE '%' || $2 || '%' ESCAPE '\' ORDER BY r.posted_on, r.id`, since.String(), strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(words[0]))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PricePoint
	for rows.Next() {
		var d time.Time
		var a int64
		var desc string
		if err = rows.Scan(&d, &a, &desc); err != nil {
			return nil, err
		}
		if normalize.MerchantKey(desc) == key {
			out = append(out, PricePoint{Date: civil.DateOf(d).String(), Amount: money.Cents(-a)})
		}
	}
	return out, rows.Err()
}

// increases finds where the price went up by at least 3% and stayed there (two charges in a row).
func increases(h []PricePoint) []PricePoint {
	var out []PricePoint
	for i := 1; i+1 < len(h); i++ {
		prev, cur, next := h[i-1].Amount, h[i].Amount, h[i+1].Amount
		if prev > 0 && cur*100 >= prev*103 && next == cur {
			out = append(out, h[i])
		}
	}
	// a rise on the very latest charge counts too: it is what the owner will notice next
	if n := len(h); n >= 2 && h[n-2].Amount > 0 && h[n-1].Amount*100 >= h[n-2].Amount*103 {
		out = append(out, h[n-1])
	}
	return out
}

func occurrencesPerYear(it recurring.Item, today civil.Date, home *time.Location) (int, string) {
	sch, ok := it.ScheduleAt(today)
	if !ok {
		return 0, ""
	}
	occ := sch.Occurrences(today, today.AddDays(364), home)
	next := ""
	if len(occ) > 0 {
		next = occ[0].Date.String()
	}
	return len(occ), next
}

// Overview computes costs, price history, the renewal calendar and duplicate services for active
// subscriptions and bills.
func (s *Service) Overview(ctx context.Context, renewalDays int) (Overview, error) {
	if renewalDays < 1 || renewalDays > 400 {
		renewalDays = 60
	}
	items, err := s.Rec.List(ctx, s.DB)
	if err != nil {
		return Overview{}, err
	}
	today := s.today()
	ov := Overview{Rows: []Row{}, Renewals: []Renewal{}, Duplicates: []Duplicate{}}
	byGroup := map[string][]string{}
	byCanon := map[string][]string{}
	for _, it := range items {
		if it.Kind != recurrence.ItemSubscription && it.Kind != recurrence.ItemBill {
			continue
		}
		if it.EndedOn != nil && it.EndedOn.Before(today) {
			continue
		}
		n, next := occurrencesPerYear(it, today, s.Home)
		hist, err := s.charges(ctx, it.Key, today.AddDays(-730))
		if err != nil {
			return ov, err
		}
		row := Row{ItemID: it.ID, Name: it.Name, Kind: string(it.Kind), Amount: it.Amount, PerYear: n, Annual: it.Amount * money.Cents(n),
			Monthly: it.Amount * money.Cents(n) / 12, Next: next, History: hist, Increases: increases(hist)}
		if row.History == nil {
			row.History = []PricePoint{}
		}
		if row.Increases == nil {
			row.Increases = []PricePoint{}
		}
		if sub, canon, ok := normalize.LookupMerchant(it.Name); ok {
			row.Group = sub
			if it.Kind == recurrence.ItemSubscription {
				byGroup[sub] = append(byGroup[sub], it.Name)
				if canon != "" {
					byCanon[canon] = append(byCanon[canon], it.Name)
				}
			}
		}
		ov.Rows = append(ov.Rows, row)
		ov.Annual += row.Annual
		sch, _ := it.ScheduleAt(today)
		for _, o := range sch.Occurrences(today, today.AddDays(renewalDays), s.Home) {
			ov.Renewals = append(ov.Renewals, Renewal{Date: o.Date.String(), Name: it.Name, Amount: it.Amount})
		}
	}
	ov.Monthly = ov.Annual / 12
	sort.Slice(ov.Renewals, func(i, j int) bool {
		a, b := ov.Renewals[i], ov.Renewals[j]
		return a.Date < b.Date || a.Date == b.Date && a.Name < b.Name
	})
	sort.Slice(ov.Rows, func(i, j int) bool {
		a, b := ov.Rows[i], ov.Rows[j]
		return a.Annual > b.Annual || a.Annual == b.Annual && a.Name < b.Name
	})
	seen := map[string]bool{}
	for canon, names := range byCanon {
		if len(names) > 1 {
			sort.Strings(names)
			ov.Duplicates = append(ov.Duplicates, Duplicate{Group: canon, Names: names, Why: "the same service listed more than once"})
			for _, n := range names {
				seen[n] = true
			}
		}
	}
	for g, names := range byGroup {
		var rest []string
		for _, n := range names {
			if !seen[n] {
				rest = append(rest, n)
			}
		}
		if len(rest) > 1 {
			sort.Strings(rest)
			ov.Duplicates = append(ov.Duplicates, Duplicate{Group: g, Names: rest, Why: fmt.Sprintf("%d subscriptions of the same kind", len(rest))})
		}
	}
	sort.Slice(ov.Duplicates, func(i, j int) bool { return ov.Duplicates[i].Group < ov.Duplicates[j].Group })
	return ov, nil
}
