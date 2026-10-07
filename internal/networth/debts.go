package networth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/debt"
	"github.com/alec-jensen/sofar/internal/money"
)

// Debt is a debt as stored: a liability account or a loan with the numbers a payoff plan needs.
type Debt struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	AccountID  *string      `json:"account_id"`
	APRBP      int          `json:"apr_bp"`
	Minimum    money.Cents  `json:"minimum"`
	Balance    money.Cents  `json:"balance"` // the account's reported balance when linked, else the stored one
	Principal  *money.Cents `json:"principal"`
	TermMonths *int         `json:"term_months"`
	StartedOn  *string      `json:"started_on"`
	Priority   int          `json:"priority"`
	PaidOffOn  *string      `json:"paid_off_on"`
}

// DebtInput creates or edits a debt.
type DebtInput struct {
	Name       string
	AccountID  string
	APRBP      int
	Minimum    money.Cents
	Balance    money.Cents
	Principal  money.Cents
	TermMonths int
	StartedOn  string
	Priority   int
}

func (in DebtInput) valid() error {
	if n := len(strings.TrimSpace(in.Name)); n < 1 || n > 80 || in.APRBP < 0 || in.APRBP > 10000 || in.Minimum < 0 || in.Balance < 0 || in.Principal < 0 || in.TermMonths < 0 || in.TermMonths > 1200 {
		return fmt.Errorf("%w: a name, a rate between 0 and 100 percent, and amounts that are not negative", ErrInvalid)
	}
	if in.StartedOn != "" {
		if _, err := civil.ParseDate(in.StartedOn); err != nil {
			return fmt.Errorf("%w: the start date looks like 2026-10-05", ErrInvalid)
		}
	}
	return nil
}

const debtCols = `d.id::text, d.name, d.account_id::text, d.apr_bp, d.minimum, d.balance, d.principal, d.term_months, to_char(d.started_on,'YYYY-MM-DD'), d.priority, to_char(d.paid_off_on,'YYYY-MM-DD'),
	(SELECT balance FROM balance_snapshots b WHERE b.account_id = d.account_id AND b.balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1)`

func scanDebt(r interface{ Scan(...any) error }) (Debt, error) {
	var d Debt
	var acct, started, paid sql.NullString
	var pr, term, snap sql.NullInt64
	if err := r.Scan(&d.ID, &d.Name, &acct, &d.APRBP, &d.Minimum, &d.Balance, &pr, &term, &started, &d.Priority, &paid, &snap); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return d, ErrNotFound
		}
		return d, err
	}
	if acct.Valid {
		d.AccountID = &acct.String
	}
	if snap.Valid {
		d.Balance = money.Cents(abs(snap.Int64)) // what is owed, whatever sign the provider used
	}
	if pr.Valid {
		v := money.Cents(pr.Int64)
		d.Principal = &v
	}
	if term.Valid {
		v := int(term.Int64)
		d.TermMonths = &v
	}
	if started.Valid {
		d.StartedOn = &started.String
	}
	if paid.Valid {
		d.PaidOffOn = &paid.String
	}
	return d, nil
}

func optional(in DebtInput) (acct, started, principal, term any) {
	if in.AccountID != "" {
		acct = in.AccountID
	}
	if in.StartedOn != "" {
		started = in.StartedOn
	}
	if in.Principal > 0 {
		principal = int64(in.Principal)
	}
	if in.TermMonths > 0 {
		term = in.TermMonths
	}
	return
}

// CreateDebt adds a debt.
func (s *Service) CreateDebt(ctx context.Context, in DebtInput) (Debt, error) {
	if err := in.valid(); err != nil {
		return Debt{}, err
	}
	if in.Priority == 0 {
		in.Priority = 100
	}
	acct, started, principal, term := optional(in)
	var id string
	err := s.DB.QueryRowContext(ctx, `INSERT INTO debts (name, account_id, apr_bp, minimum, balance, principal, term_months, started_on, priority) VALUES ($1,$2,$3,$4,$5,$6,$7,$8::date,$9) RETURNING id::text`,
		strings.Join(strings.Fields(in.Name), " "), acct, in.APRBP, int64(in.Minimum), int64(in.Balance), principal, term, started, in.Priority).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "foreign key") {
			return Debt{}, ErrNotFound
		}
		return Debt{}, err
	}
	return s.GetDebt(ctx, id)
}

// GetDebt returns one.
func (s *Service) GetDebt(ctx context.Context, id string) (Debt, error) {
	return scanDebt(s.DB.QueryRowContext(ctx, `SELECT `+debtCols+` FROM debts d WHERE d.id::text=$1`, id))
}

// Debts lists open debts (paid ones too when all is set).
func (s *Service) Debts(ctx context.Context, all bool) ([]Debt, error) {
	q := `SELECT ` + debtCols + ` FROM debts d`
	if !all {
		q += ` WHERE d.paid_off_on IS NULL`
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY d.priority, d.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Debt{}
	for rows.Next() {
		d, err := scanDebt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// UpdateDebt edits a debt.
func (s *Service) UpdateDebt(ctx context.Context, id string, in DebtInput) (Debt, error) {
	if err := in.valid(); err != nil {
		return Debt{}, err
	}
	if in.Priority == 0 {
		in.Priority = 100
	}
	acct, started, principal, term := optional(in)
	res, err := s.DB.ExecContext(ctx, `UPDATE debts SET name=$2, account_id=$3, apr_bp=$4, minimum=$5, balance=$6, principal=$7, term_months=$8, started_on=$9::date, priority=$10 WHERE id::text=$1`,
		id, strings.Join(strings.Fields(in.Name), " "), acct, in.APRBP, int64(in.Minimum), int64(in.Balance), principal, term, started, in.Priority)
	if err != nil {
		return Debt{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Debt{}, ErrNotFound
	}
	return s.GetDebt(ctx, id)
}

// MarkPaidOff records that a debt is done.
func (s *Service) MarkPaidOff(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE debts SET paid_off_on=$2::date WHERE id::text=$1 AND paid_off_on IS NULL`, id, s.today().String())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GoalExtra is what the debt payoff goal sets aside each month (its monthly amount), the natural default for the
// extra a plan puts on top of the minimums. Extra payments are funded from that goal's line or a pot allocation.
func (s *Service) GoalExtra(ctx context.Context) money.Cents {
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT versions FROM goals WHERE category_id='debt_payoff' AND completed_on IS NULL AND abandoned_on IS NULL ORDER BY created_month LIMIT 1`).Scan(&raw) != nil {
		return 0
	}
	var vs []struct {
		From    string `json:"from"`
		Monthly int64  `json:"monthly"`
		Paused  bool   `json:"paused"`
	}
	json.Unmarshal(raw, &vs)
	now := s.today().Month().String()
	best, m := "", int64(0)
	for _, v := range vs {
		if v.From <= now && v.From >= best && !v.Paused {
			best, m = v.From, v.Monthly
		}
	}
	return money.Cents(m)
}

// Plan simulates the payoff of every open debt. extra < 0 means "use the debt payoff goal's monthly amount".
func (s *Service) Plan(ctx context.Context, strategy debt.Strategy, extra money.Cents, order []string) (debt.Plan, error) {
	switch strategy {
	case debt.Avalanche, debt.Snowball, debt.Custom:
	default:
		return debt.Plan{}, fmt.Errorf("%w: the strategy is avalanche, snowball or custom", ErrInvalid)
	}
	if extra < 0 {
		extra = s.GoalExtra(ctx)
	}
	ds, err := s.Debts(ctx, false)
	if err != nil {
		return debt.Plan{}, err
	}
	var in []debt.Debt
	for _, d := range ds {
		in = append(in, debt.Debt{ID: d.ID, Name: d.Name, Balance: d.Balance, APRBP: d.APRBP, Minimum: d.Minimum})
	}
	return debt.Simulate(in, strategy, extra, order, s.today().Month().Next()), nil
}

// Loan is a loan's schedule with the totals.
type Loan struct {
	Payment       money.Cents `json:"payment"`
	TotalInterest money.Cents `json:"total_interest"`
	Rows          []debt.Row  `json:"rows"`
}

// LoanSchedule builds the amortization of a debt that has a principal and a term, from its first month.
func (s *Service) LoanSchedule(ctx context.Context, id string, extra money.Cents) (Loan, error) {
	d, err := s.GetDebt(ctx, id)
	if err != nil {
		return Loan{}, err
	}
	if d.Principal == nil || d.TermMonths == nil || *d.TermMonths <= 0 {
		return Loan{}, fmt.Errorf("%w: a loan needs its original amount and term", ErrInvalid)
	}
	start := s.today().Month()
	if d.StartedOn != nil {
		if sd, err := civil.ParseDate(*d.StartedOn); err == nil {
			start = sd.Month().Next()
		}
	}
	rows := debt.Amortize(*d.Principal, d.APRBP, *d.TermMonths, start, extra)
	l := Loan{Payment: debt.Payment(*d.Principal, d.APRBP, *d.TermMonths), Rows: rows}
	for _, r := range rows {
		l.TotalInterest += r.Interest
	}
	return l, nil
}
