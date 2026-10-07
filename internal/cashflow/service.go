package cashflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
)

// Service loads the flows and projects them.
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

// Card is one credit card's terms.
type Card struct {
	AccountID        string
	Name             string
	StatementBalance money.Cents
	CurrentBalance   money.Cents
	MinDue           money.Cents
	DueDate          *civil.Date
	Limit            *money.Cents
	Source           string
}

// Utilization is the current balance over the limit, in basis points; ok is false without a limit.
func (c Card) Utilization() (bp int, ok bool) {
	if c.Limit == nil || *c.Limit <= 0 {
		return 0, false
	}
	return int(int64(c.CurrentBalance) * 10000 / int64(*c.Limit)), true
}

// Cards lists every card account with whatever terms are known.
func (s *Service) Cards(ctx context.Context, q events.DBTX) ([]Card, error) {
	rs, err := q.QueryContext(ctx, `SELECT a.id, coalesce(a.display_name_override, a.name), coalesce(t.statement_balance,0), coalesce(t.current_balance,0), coalesce(t.min_due,0), t.due_date, t.credit_limit, coalesce(t.source,'')
		FROM accounts a LEFT JOIN card_terms t ON t.account_id=a.id WHERE a.active AND a.subtype='credit_card' ORDER BY a.name`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Card
	for rs.Next() {
		var c Card
		var due sql.NullTime
		var lim sql.NullInt64
		if err = rs.Scan(&c.AccountID, &c.Name, &c.StatementBalance, &c.CurrentBalance, &c.MinDue, &due, &lim, &c.Source); err != nil {
			return nil, err
		}
		if due.Valid {
			d := civil.DateOf(due.Time)
			c.DueDate = &d
		}
		if lim.Valid {
			l := money.Cents(lim.Int64)
			c.Limit = &l
		}
		out = append(out, c)
	}
	return out, rs.Err()
}

// SetCard stores what the owner knows about a card.
func (s *Service) SetCard(ctx context.Context, c Card) error {
	if c.StatementBalance < 0 || c.CurrentBalance < 0 || c.MinDue < 0 {
		return fmt.Errorf("cashflow: balances are not negative")
	}
	var due any
	if c.DueDate != nil {
		due = c.DueDate.String()
	}
	var lim any
	if c.Limit != nil {
		lim = int64(*c.Limit)
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO card_terms (account_id, statement_balance, current_balance, min_due, due_date, credit_limit, source, updated_at)
		SELECT id,$2,$3,$4,$5,$6,'user',now() FROM accounts WHERE id::text=$1 AND subtype='credit_card'
		ON CONFLICT (account_id) DO UPDATE SET statement_balance=EXCLUDED.statement_balance, current_balance=EXCLUDED.current_balance, min_due=EXCLUDED.min_due,
		  due_date=EXCLUDED.due_date, credit_limit=EXCLUDED.credit_limit, source='user', updated_at=now()`,
		c.AccountID, int64(c.StatementBalance), int64(c.CurrentBalance), int64(c.MinDue), due, lim)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Buffer is the owner's cushion (default $0).
func (s *Service) Buffer(ctx context.Context) money.Cents {
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='cash_buffer'`).Scan(&raw) == nil {
		var v int64
		if json.Unmarshal(raw, &v) == nil && v >= 0 {
			return money.Cents(v)
		}
	}
	return 0
}

// SetBuffer stores the cushion.
func (s *Service) SetBuffer(ctx context.Context, c money.Cents) error {
	if c < 0 {
		return fmt.Errorf("cashflow: the buffer is not negative")
	}
	raw, _ := json.Marshal(int64(c))
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('cash_buffer',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// Loaded is the projection's input plus what could not be known.
type Loaded struct {
	Input   Input
	Missing []string // budget accounts with no balance yet
}

// Load gathers the start balance (budget accounts that are not cards) and the known flows.
func (s *Service) Load(ctx context.Context, q events.DBTX, days int) (Loaded, error) {
	var out Loaded
	today := s.today()
	out.Input = Input{From: today, Days: days, Buffer: s.Buffer(ctx)}
	rs, err := q.QueryContext(ctx, `
		SELECT a.id, coalesce(a.display_name_override, a.name), (SELECT balance FROM balance_snapshots b WHERE b.account_id=a.id AND b.balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1)
		FROM accounts a WHERE a.active AND a.kind='budget' AND a.subtype <> 'credit_card'`)
	if err != nil {
		return out, err
	}
	for rs.Next() {
		var id, name string
		var bal sql.NullInt64
		if err = rs.Scan(&id, &name, &bal); err != nil {
			rs.Close()
			return out, err
		}
		if bal.Valid {
			out.Input.Start += money.Cents(bal.Int64)
		} else {
			out.Missing = append(out.Missing, name)
		}
	}
	rs.Close()

	end := today.AddDays(days)
	items, err := recurring.ListItems(ctx, q)
	if err != nil {
		return out, err
	}
	for _, it := range items {
		if it.EndedOn != nil && it.EndedOn.Before(today) {
			continue
		}
		sch, ok := it.ScheduleAt(today)
		if !ok {
			continue
		}
		kind, sign := KindBill, money.Cents(-1)
		switch it.Kind {
		case recurrence.ItemIncome:
			kind, sign = KindIncome, 1
		case recurrence.ItemPaymentPlan:
			kind = KindPlan
		}
		n := 0
		for _, o := range sch.Occurrences(today.AddDays(1), end, s.Home) {
			if it.InstallmentsTotal > 0 && n >= it.InstallmentsTotal {
				break
			}
			n++
			amount := sign * it.Amount
			if it.Variable || it.ToleranceBP > 0 {
				bp := it.ToleranceBP
				if bp == 0 {
					bp = 1500
				}
				out.Input.Flows = append(out.Input.Flows, Ranged(o.Date, amount, bp, it.Name, kind))
			} else {
				out.Input.Flows = append(out.Input.Flows, Certain(o.Date, amount, it.Name, kind))
			}
		}
	}
	ps, err := q.QueryContext(ctx, `SELECT r.amount, r.description FROM raw_transactions r JOIN accounts a ON a.id=r.account_id AND a.active AND a.kind='budget' AND a.subtype <> 'credit_card'
		WHERE r.pending AND r.retired_at IS NULL`)
	if err != nil {
		return out, err
	}
	for ps.Next() {
		var amt int64
		var desc string
		ps.Scan(&amt, &desc)
		out.Input.Flows = append(out.Input.Flows, Certain(today.AddDays(1), money.Cents(amt), "pending: "+shorten(desc), KindPending))
	}
	ps.Close()
	cards, err := s.Cards(ctx, q)
	if err != nil {
		return out, err
	}
	for _, c := range cards {
		if c.DueDate == nil || c.DueDate.After(end) || c.StatementBalance <= 0 {
			continue
		}
		due := *c.DueDate
		if !due.After(today) {
			due = today.AddDays(1)
		}
		f := Certain(due, -c.StatementBalance, c.Name+" payment", KindCardDue)
		f.Low = -c.StatementBalance
		out.Input.Flows = append(out.Input.Flows, f)
	}
	return out, nil
}

func shorten(s string) string {
	if len(s) > 28 {
		return s[:28]
	}
	return s
}

// Timeline loads and projects.
func (s *Service) Timeline(ctx context.Context, q events.DBTX, days int) (Loaded, Result, error) {
	l, err := s.Load(ctx, q, days)
	if err != nil {
		return l, Result{}, err
	}
	return l, Project(l.Input), nil
}

// CashCheck is S10's amber line: free cash through the end of the month,
// minus the known bills and card payments still to come, against spend_left.
type CashCheck struct {
	Amber bool
	Free  money.Cents
}

// Check compares free cash with what the plan says is safe to spend.
func (s *Service) Check(ctx context.Context, q events.DBTX, spendLeft money.Cents) (CashCheck, error) {
	l, err := s.Load(ctx, q, 62)
	if err != nil {
		return CashCheck{}, err
	}
	if len(l.Missing) > 0 && l.Input.Start == 0 {
		return CashCheck{}, nil // nothing known about cash: no line rather than a wrong one
	}
	free := FreeCash(l.Input, s.today().Month().Last())
	return CashCheck{Amber: free < spendLeft, Free: free}, nil
}
