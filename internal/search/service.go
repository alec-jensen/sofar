package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/money"
)

// Errors.
var (
	ErrNotFound = errors.New("search: not found")
	ErrInvalid  = errors.New("search: invalid request")
)

// KindBulk is the one event a bulk edit writes. Its payload lists the
// per-transaction events it made, so undoing it undoes them all.
const (
	KindBulk    = "bulk.edit"
	SubjectBulk = "bulk"
)

// MaxBulk is the most transactions one bulk edit touches.
const MaxBulk = 2000

// Child is one event a bulk edit made.
type Child struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
}

// Bulk is the payload of KindBulk.
type Bulk struct {
	Action   string  `json:"action"`
	Count    int     `json:"count"`
	Skipped  int     `json:"skipped"`
	Children []Child `json:"children"`
}

// Service runs searches and bulk edits.
type Service struct {
	DB     *sql.DB
	Reg    *events.Registry
	Ledger *ledger.Service
	Links  *links.Service
	Now    func() time.Time
	Home   *time.Location
}

// New builds a Service and registers its event.
func New(db *sql.DB, reg *events.Registry, led *ledger.Service, lk *links.Service, home *time.Location) *Service {
	reg.Register(KindBulk, 1, Bulk{})
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Reg: reg, Ledger: led, Links: lk, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

const fromJoin = ` FROM raw_transactions r
JOIN accounts a ON a.id = r.account_id
LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
LEFT JOIN categories c ON c.id = o.category_id
LEFT JOIN import_batches ib ON ib.id = r.import_batch_id`

const baseWhere = ` (ib.id IS NULL OR ib.status <> 'undone') AND r.retired_at IS NULL`

// Result is one page of matches with the totals across all of them.
type Result struct {
	Items    []ledger.Txn
	Next     string
	Count    int
	Spent    money.Cents // sum of outflows, positive
	Received money.Cents // sum of inflows
	Warnings []string
}

// Find runs a query. The page is newest first.
func (s *Service) Find(ctx context.Context, text, cursor string, limit int) (Result, error) {
	q := Parse(text, s.today())
	where, args, hidden := q.Where(1)
	cond := baseWhere + " AND " + where
	if !hidden {
		cond += " AND coalesce(o.hidden,false) = false"
	}
	var res Result
	res.Warnings = q.Warnings
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(-r.amount) FILTER (WHERE r.amount<0),0), coalesce(sum(r.amount) FILTER (WHERE r.amount>0),0)`+fromJoin+` WHERE `+cond, args...).
		Scan(&res.Count, &res.Spent, &res.Received); err != nil {
		return res, err
	}
	pageCond, pageArgs := cond, append([]any(nil), args...)
	if cursor != "" {
		pos, err := httpx.DecodeCursor(cursor)
		if err != nil {
			return res, ErrInvalid
		}
		d, id, ok := strings.Cut(pos, "|")
		pd, perr := civil.ParseDate(d)
		if !ok || perr != nil {
			return res, ErrInvalid
		}
		pageArgs = append(pageArgs, dateArg(pd), id)
		pageCond += fmt.Sprintf(" AND (r.posted_on, r.id) < ($%d::date, $%d::uuid)", len(pageArgs)-1, len(pageArgs))
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id`+fromJoin+` WHERE `+pageCond+fmt.Sprintf(` ORDER BY r.posted_on DESC, r.id DESC LIMIT %d`, limit+1), pageArgs...)
	if err != nil {
		return res, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return res, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	more := len(ids) > limit
	if more {
		ids = ids[:limit]
	}
	if len(ids) > 0 {
		page, err := s.Ledger.View(ctx, ledger.Filter{IDs: ids, IncludeHidden: true})
		if err != nil {
			return res, err
		}
		res.Items = page.Items
	}
	if more && len(res.Items) > 0 {
		last := res.Items[len(res.Items)-1]
		res.Next = httpx.EncodeCursor(last.PostedOn.String() + "|" + last.ID)
	}
	return res, nil
}

// MatchIDs returns up to MaxBulk+1 ids a query matches, newest first.
func (s *Service) MatchIDs(ctx context.Context, text string) ([]string, error) {
	q := Parse(text, s.today())
	where, args, hidden := q.Where(1)
	cond := baseWhere + " AND " + where
	if !hidden {
		cond += " AND coalesce(o.hidden,false) = false"
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id`+fromJoin+` WHERE `+cond+fmt.Sprintf(` ORDER BY r.posted_on DESC, r.id DESC LIMIT %d`, MaxBulk+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ---- saved searches, smart lists and views ----

// Saved is a stored query.
type Saved struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Query       string `json:"query"`
	Kind        string `json:"kind"`
	OnDashboard bool   `json:"on_dashboard"`
	Count       *int   `json:"count,omitempty"`
}

// SaveInput creates or edits one.
type SaveInput struct {
	Name        string
	Query       string
	Kind        string
	OnDashboard bool
}

func validSave(in SaveInput) error {
	if n := len(strings.TrimSpace(in.Name)); n < 1 || n > 60 {
		return fmt.Errorf("%w: give it a name of 1 to 60 characters", ErrInvalid)
	}
	if len(in.Query) > 500 {
		return fmt.Errorf("%w: the query is too long", ErrInvalid)
	}
	switch in.Kind {
	case "search", "list", "view":
	default:
		return fmt.Errorf("%w: kind is search, list or view", ErrInvalid)
	}
	return nil
}

// SaveNew stores a query.
func (s *Service) SaveNew(ctx context.Context, in SaveInput) (Saved, error) {
	if in.Kind == "" {
		in.Kind = "search"
	}
	if err := validSave(in); err != nil {
		return Saved{}, err
	}
	var out Saved
	err := s.DB.QueryRowContext(ctx, `INSERT INTO saved_searches (name, query, kind, on_dashboard) VALUES ($1,$2,$3,$4) RETURNING id, name, query, kind, on_dashboard`,
		strings.TrimSpace(in.Name), in.Query, in.Kind, in.OnDashboard).Scan(&out.ID, &out.Name, &out.Query, &out.Kind, &out.OnDashboard)
	if err != nil && strings.Contains(err.Error(), "saved_searches_name") {
		return Saved{}, fmt.Errorf("%w: you already have one with that name", ErrInvalid)
	}
	return out, err
}

// SaveEdit changes one.
func (s *Service) SaveEdit(ctx context.Context, id string, in SaveInput) (Saved, error) {
	if err := validSave(in); err != nil {
		return Saved{}, err
	}
	var out Saved
	err := s.DB.QueryRowContext(ctx, `UPDATE saved_searches SET name=$2, query=$3, kind=$4, on_dashboard=$5 WHERE id=$1 AND archived_at IS NULL RETURNING id, name, query, kind, on_dashboard`,
		id, strings.TrimSpace(in.Name), in.Query, in.Kind, in.OnDashboard).Scan(&out.ID, &out.Name, &out.Query, &out.Kind, &out.OnDashboard)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil && strings.Contains(err.Error(), "saved_searches_name") {
		return Saved{}, fmt.Errorf("%w: you already have one with that name", ErrInvalid)
	}
	return out, err
}

// SaveDelete removes one (it is archived, so nothing it pointed at is lost).
func (s *Service) SaveDelete(ctx context.Context, id string) error {
	r, err := s.DB.ExecContext(ctx, `UPDATE saved_searches SET archived_at=now() WHERE id=$1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SavedList returns the saved queries; withCounts runs each to say how many it matches now.
func (s *Service) SavedList(ctx context.Context, withCounts bool) ([]Saved, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, query, kind, on_dashboard FROM saved_searches WHERE archived_at IS NULL ORDER BY sort, lower(name)`)
	if err != nil {
		return nil, err
	}
	var out []Saved
	for rows.Next() {
		var v Saved
		if err = rows.Scan(&v.ID, &v.Name, &v.Query, &v.Kind, &v.OnDashboard); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, v)
	}
	rows.Close()
	if withCounts {
		for i := range out {
			if out[i].Kind == "search" {
				continue
			}
			q := Parse(out[i].Query, s.today())
			where, args, hidden := q.Where(1)
			cond := baseWhere + " AND " + where
			if !hidden {
				cond += " AND coalesce(o.hidden,false) = false"
			}
			var n int
			if s.DB.QueryRowContext(ctx, `SELECT count(*)`+fromJoin+` WHERE `+cond, args...).Scan(&n) == nil {
				out[i].Count = &n
			}
		}
	}
	return out, nil
}
