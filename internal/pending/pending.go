// Package pending is the pending strip (S19.24): pending items shown apart from the plan, a "safe to spend after
// pending" figure, a note for a pending item that never posted, and vanished holds. Pending is excluded from the
// plan, overspend prompts and learning (the engine and the review queue already leave it out); this package only
// reads and describes it, and nothing here depends on a bank returning pending data at all.
package pending

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// DefaultDropDays is how long a pending item may stay unposted before the app stops showing it as pending.
const DefaultDropDays = 14

// Service describes pending items.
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

// DropDays reads the setting.
func (s *Service) DropDays(ctx context.Context) int {
	d := DefaultDropDays
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='pending_drop_days'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &d)
	}
	return d
}

// SetDropDays stores it (1 to 60).
func (s *Service) SetDropDays(ctx context.Context, days int) error {
	if days < 1 || days > 60 {
		return fmt.Errorf("pending: keep a pending item for 1 to 60 days")
	}
	raw, _ := json.Marshal(days)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('pending_drop_days',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// Item is one pending transaction.
type Item struct {
	ID          string      `json:"id"`
	AccountID   string      `json:"account_id"`
	Date        string      `json:"date"`
	Description string      `json:"description"`
	Amount      money.Cents `json:"amount"`
	AgeDays     int         `json:"age_days"`
	Note        string      `json:"note,omitempty"`
}

// Strip is the pending strip.
type Strip struct {
	Items    []Item      `json:"items"`
	Out      money.Cents `json:"out"`      // pending money going out, positive
	In       money.Cents `json:"in"`       // pending money coming in
	Dropped  []Item      `json:"dropped"`  // pending items that never posted, with a note; they no longer count
	Vanished []Item      `json:"vanished"` // holds the bank stopped reporting, with a note
	DropDays int         `json:"drop_days"`
}

// Strip reads the pending items. A pending item older than the drop period is dropped from the strip with a
// note, and an item the bank stopped reporting is a vanished hold. Neither counts toward "after pending".
func (s *Service) Strip(ctx context.Context) (Strip, error) {
	st := Strip{Items: []Item{}, Dropped: []Item{}, Vanished: []Item{}, DropDays: s.DropDays(ctx)}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT r.id::text, r.account_id::text, coalesce(r.transacted_on, r.posted_on, r.first_seen_at::date), r.description, r.amount, r.missing_from_bank_at IS NOT NULL
		FROM raw_transactions r JOIN accounts a ON a.id = r.account_id AND a.kind IN ('budget','tracked') LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE r.pending AND r.retired_at IS NULL AND coalesce(o.hidden,false) = false ORDER BY coalesce(r.transacted_on, r.posted_on) DESC, r.id`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	today := s.today()
	for rows.Next() {
		var it Item
		var d time.Time
		var amt int64
		var gone bool
		if err = rows.Scan(&it.ID, &it.AccountID, &d, &it.Description, &amt, &gone); err != nil {
			return st, err
		}
		day := civil.DateOf(d)
		it.Date, it.Amount, it.AgeDays = day.String(), money.Cents(amt), today.DaysSince(day)
		switch {
		case gone:
			it.Note = "the bank stopped reporting this hold, so it no longer counts."
			st.Vanished = append(st.Vanished, it)
		case it.AgeDays > st.DropDays:
			it.Note = fmt.Sprintf("this never posted, so it was dropped after %d days.", st.DropDays)
			st.Dropped = append(st.Dropped, it)
		default:
			st.Items = append(st.Items, it)
			if amt < 0 {
				st.Out += money.Cents(-amt)
			} else {
				st.In += money.Cents(amt)
			}
		}
	}
	return st, rows.Err()
}

// SafeAfterPending is the secondary figure: what is safe to spend once the pending money going out has posted.
// Pending money coming in is not counted on, because it is not income until it posts.
func SafeAfterPending(safeToSpend, pendingOut money.Cents) money.Cents {
	return safeToSpend - pendingOut
}
