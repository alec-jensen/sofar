// Package health looks for places where the books and the bank disagree (S19.2):
// balance drift, money assigned versus money held, coverage and gaps, stale or
// failing connections, hidden pending activity, duplicate connections, card
// utilization. It is read-only. The one write it offers, a reconciliation
// adjustment, is a neutral manual transaction the owner asks for explicitly.
package health

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/manual"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recompute"
)

// ErrInvalid means there is nothing to reconcile.
var ErrInvalid = errors.New("health: invalid request")

// Service computes the health report.
type Service struct {
	DB     *sql.DB
	Rec    *recompute.Service
	Manual *manual.Service
	Now    func() time.Time
	Home   *time.Location
	// StaleAfter is how old an account's last balance may be before it is stale.
	StaleAfter time.Duration
	// DriftTolerance is how far apart the two balances may be before it is flagged (a few cents of rounding is not drift).
	DriftTolerance money.Cents
}

// New builds a Service.
func New(db *sql.DB, rec *recompute.Service, m *manual.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Rec: rec, Manual: m, Now: time.Now, Home: home, StaleAfter: 48 * time.Hour, DriftTolerance: 0}
}

// Causes of a drift.
const (
	CausePending   = "pending"
	CauseDuplicate = "duplicate"
	CauseRotation  = "id_rotation"
	CauseMissing   = "missing_transaction"
)

// Drift is one account whose reported balance and ledger-implied balance disagree.
type Drift struct {
	AccountID   string
	Name        string
	Reported    money.Cents // the latest reported balance
	Implied     money.Cents // the anchor balance plus what the ledger has moved since
	Difference  money.Cents // reported minus implied
	Anchor      time.Time
	ReportedAt  time.Time
	Cause       string
	CauseDetail string
}

// Account is one account's coverage and freshness.
type AccountHealth struct {
	AccountID   string
	Name        string
	Kind        string
	Earliest    *civil.Date
	GapFrom     *civil.Date
	GapTo       *civil.Date
	LastBalance *money.Cents
	BalanceAt   *time.Time
	Stale       bool
	Negative    bool
	// HiddenPending is about how much pending activity the bank feed is not showing.
	HiddenPending money.Cents
}

// Assigned compares the virtual envelopes with the money actually held.
type Assigned struct {
	Month    civil.YearMonth
	Assigned money.Cents
	Held     money.Cents
	Gap      money.Cents // held minus assigned
	Known    bool
}

// Report is the data health page.
type Report struct {
	Accounts          []AccountHealth
	Drift             []Drift
	Assigned          Assigned
	Duplicates        int
	HealedIDs         int
	ReviewBacklog     int
	FailingConns      int
	StaleAccounts     int
	DuplicateConns    [][]string // groups of account names that look like the same account connected twice
	NegativeAccounts  []string
	RuleIssues        int
	FirstPassAccuracy *float64
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// Build gathers everything.
func (s *Service) Build(ctx context.Context) (Report, error) {
	var r Report
	rs, err := s.DB.QueryContext(ctx, `
		SELECT a.id, coalesce(a.display_name_override, a.name), a.kind, c.earliest_date, c.gap_from, c.gap_to,
		       b.balance, b.available, b.pulled_at,
		       coalesce((SELECT sum(-amount) FROM raw_transactions p WHERE p.account_id=a.id AND p.pending AND p.retired_at IS NULL AND p.amount < 0),0)
		FROM accounts a
		LEFT JOIN account_coverage c ON c.account_id = a.id
		LEFT JOIN LATERAL (SELECT balance, available, pulled_at FROM balance_snapshots x WHERE x.account_id=a.id ORDER BY pulled_at DESC LIMIT 1) b ON true
		WHERE a.active ORDER BY a.name`)
	if err != nil {
		return r, err
	}
	for rs.Next() {
		var h AccountHealth
		var earliest, gf, gt, at sql.NullTime
		var bal, avail sql.NullInt64
		var visible int64
		if err = rs.Scan(&h.AccountID, &h.Name, &h.Kind, &earliest, &gf, &gt, &bal, &avail, &at, &visible); err != nil {
			rs.Close()
			return r, err
		}
		for dst, src := range map[**civil.Date]sql.NullTime{&h.Earliest: earliest, &h.GapFrom: gf, &h.GapTo: gt} {
			if src.Valid {
				d := civil.DateOf(src.Time)
				*dst = &d
			}
		}
		if bal.Valid {
			b := money.Cents(bal.Int64)
			h.LastBalance = &b
			h.Negative = b < 0 && h.Kind != "liability"
			if avail.Valid {
				// the gap between balance and available, beyond what visible pending explains, hints at hidden holds
				if gap := money.Cents(bal.Int64-avail.Int64) - money.Cents(visible); gap > 0 {
					h.HiddenPending = gap
				}
			}
		}
		if at.Valid {
			h.BalanceAt = &at.Time
			h.Stale = s.Now().Sub(at.Time) > s.StaleAfter
		}
		if h.Stale && h.Kind == "budget" {
			r.StaleAccounts++
		}
		if h.Negative {
			r.NegativeAccounts = append(r.NegativeAccounts, h.Name)
		}
		r.Accounts = append(r.Accounts, h)
	}
	rs.Close()

	if r.Drift, err = s.Drifts(ctx); err != nil {
		return r, err
	}
	if r.Assigned, err = s.AssignedVsHeld(ctx); err != nil {
		return r, err
	}
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM raw_transactions WHERE possible_duplicate_of IS NOT NULL AND retired_at IS NULL`).Scan(&r.Duplicates)
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM txn_id_aliases`).Scan(&r.HealedIDs)
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM raw_transactions r LEFT JOIN transaction_overlays o ON o.raw_txn_id=r.id WHERE NOT r.pending AND r.retired_at IS NULL AND o.reviewed_at IS NULL AND coalesce(o.hidden,false)=false`).Scan(&r.ReviewBacklog)
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM connections WHERE deleted_at IS NULL AND status <> 'ok'`).Scan(&r.FailingConns)
	r.DuplicateConns, err = s.duplicateConnections(ctx)
	return r, err
}

// Drifts compares each cash account's latest reported balance with the balance
// the ledger implies from an earlier anchor snapshot.
func (s *Service) Drifts(ctx context.Context) ([]Drift, error) {
	rs, err := s.DB.QueryContext(ctx, `
		SELECT a.id, coalesce(a.display_name_override, a.name),
		       latest.balance, latest.pulled_at, anchor.balance, anchor.pulled_at
		FROM accounts a
		JOIN LATERAL (SELECT balance, pulled_at FROM balance_snapshots WHERE account_id=a.id AND balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1) latest ON true
		JOIN LATERAL (SELECT balance, pulled_at FROM balance_snapshots WHERE account_id=a.id AND balance IS NOT NULL AND pulled_at < latest.pulled_at - interval '1 hour' ORDER BY pulled_at ASC LIMIT 1) anchor ON true
		WHERE a.active AND a.kind IN ('budget','tracked')`)
	if err != nil {
		return nil, err
	}
	type row struct {
		id, name           string
		latest, anchor     int64
		latestAt, anchorAt time.Time
	}
	var all []row
	for rs.Next() {
		var x row
		if err = rs.Scan(&x.id, &x.name, &x.latest, &x.latestAt, &x.anchor, &x.anchorAt); err != nil {
			rs.Close()
			return nil, err
		}
		all = append(all, x)
	}
	rs.Close()
	var out []Drift
	for _, x := range all {
		var moved int64
		// everything the ledger recorded between the two snapshots, by when sofar first saw it
		if err = s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(amount),0) FROM raw_transactions WHERE account_id=$1 AND NOT pending AND retired_at IS NULL AND first_seen_at > $2 AND first_seen_at <= $3`, x.id, x.anchorAt, x.latestAt).Scan(&moved); err != nil {
			return nil, err
		}
		implied := x.anchor + moved
		diff := x.latest - implied
		if money.Cents(diff).Abs() <= s.DriftTolerance {
			continue
		}
		d := Drift{AccountID: x.id, Name: x.name, Reported: money.Cents(x.latest), Implied: money.Cents(implied), Difference: money.Cents(diff), Anchor: x.anchorAt, ReportedAt: x.latestAt}
		d.Cause, d.CauseDetail = s.probableCause(ctx, x.id, diff, x.anchorAt, x.latestAt)
		out = append(out, d)
	}
	return out, nil
}

// probableCause guesses why the books are off, in the order the spec lists them.
func (s *Service) probableCause(ctx context.Context, account string, diff int64, from, to time.Time) (cause, detail string) {
	var pending int64
	s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(amount),0) FROM raw_transactions WHERE account_id=$1 AND pending AND retired_at IS NULL`, account).Scan(&pending)
	if pending != 0 && pending == diff {
		return CausePending, "a pending item is in the balance but not yet in the ledger"
	}
	var dup sql.NullInt64
	s.DB.QueryRowContext(ctx, `SELECT amount FROM raw_transactions WHERE account_id=$1 AND possible_duplicate_of IS NOT NULL AND retired_at IS NULL AND amount = $2 LIMIT 1`, account, -diff).Scan(&dup)
	if dup.Valid {
		return CauseDuplicate, "a transaction of exactly this amount looks like a duplicate"
	}
	var healed int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM txn_id_aliases WHERE account_id=$1`, account).Scan(&healed)
	if healed > 0 {
		var amt sql.NullInt64
		s.DB.QueryRowContext(ctx, `SELECT r.amount FROM txn_id_aliases t JOIN raw_transactions r ON r.account_id=t.account_id AND r.provider_txn_id=t.new_id WHERE t.account_id=$1 AND r.amount=$2 LIMIT 1`, account, -diff).Scan(&amt)
		if amt.Valid {
			return CauseRotation, "a transaction whose id changed may have been counted twice"
		}
	}
	return CauseMissing, "a transaction the bank counted may not have reached sofar"
}

// Reconcile adds the one-tap fix: a manual adjustment that brings the ledger to
// the reported balance. It is neutral (category "excluded"), so it never moves the budget.
func (s *Service) Reconcile(ctx context.Context, tx *sql.Tx, actor events.Actor, accountID string, led *ledger.Service) (string, error) {
	var latest, anchor int64
	var latestAt, anchorAt time.Time
	err := tx.QueryRowContext(ctx, `
		SELECT latest.balance, latest.pulled_at, anchor.balance, anchor.pulled_at FROM (SELECT $1::uuid AS id) a
		JOIN LATERAL (SELECT balance, pulled_at FROM balance_snapshots WHERE account_id=a.id AND balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1) latest ON true
		JOIN LATERAL (SELECT balance, pulled_at FROM balance_snapshots WHERE account_id=a.id AND balance IS NOT NULL AND pulled_at < latest.pulled_at - interval '1 hour' ORDER BY pulled_at ASC LIMIT 1) anchor ON true`, accountID).Scan(&latest, &latestAt, &anchor, &anchorAt)
	if err != nil {
		return "", fmt.Errorf("%w: there are not two balances to compare yet", ErrInvalid)
	}
	var moved int64
	tx.QueryRowContext(ctx, `SELECT coalesce(sum(amount),0) FROM raw_transactions WHERE account_id=$1 AND NOT pending AND retired_at IS NULL AND first_seen_at > $2 AND first_seen_at <= $3`, accountID, anchorAt, latestAt).Scan(&moved)
	diff := latest - (anchor + moved)
	if diff == 0 {
		return "", fmt.Errorf("%w: nothing to reconcile", ErrInvalid)
	}
	id, err := s.Manual.AddTxn(ctx, tx, actor, accountID, s.today(), money.Cents(diff), "reconciliation adjustment", "")
	if err != nil {
		return "", err
	}
	// the adjustment belongs to the interval it corrects, so the books agree from now on
	if _, err = tx.ExecContext(ctx, `UPDATE raw_transactions SET first_seen_at=$2 WHERE id::text=$1`, id, latestAt); err != nil {
		return "", err
	}
	cat := "excluded"
	if _, err = led.Apply(ctx, tx, actor, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &cat}, ""); err != nil {
		return "", err
	}
	if _, err = led.Apply(ctx, tx, actor, id, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, ""); err != nil {
		return "", err
	}
	return id, nil
}

// AssignedVsHeld sums the virtual envelopes against the money in budget and
// tracked cash accounts. It never changes any math.
func (s *Service) AssignedVsHeld(ctx context.Context) (Assigned, error) {
	a := Assigned{Month: s.today().Month()}
	snap, err := s.Rec.GetSnapshot(ctx, s.DB, a.Month)
	if err != nil {
		return a, nil // no month computed yet: nothing to compare
	}
	for id, v := range snap.State.Envelopes {
		switch id {
		case budget.EnvUncovered, budget.EnvNextMonth, budget.EnvSpendPool:
			continue
		}
		a.Assigned += v
	}
	a.Assigned += snap.State.Pot + snap.State.SpendLeft
	var held sql.NullInt64
	s.DB.QueryRowContext(ctx, `SELECT sum((SELECT balance FROM balance_snapshots b WHERE b.account_id=a.id AND b.balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1))
		FROM accounts a WHERE a.active AND a.kind IN ('budget','tracked') AND a.subtype <> 'credit_card'`).Scan(&held)
	if held.Valid {
		a.Held, a.Known = money.Cents(held.Int64), true
		a.Gap = a.Held - a.Assigned
	}
	return a, nil
}

// duplicateConnections finds accounts that look like the same one connected twice.
func (s *Service) duplicateConnections(ctx context.Context) ([][]string, error) {
	rs, err := s.DB.QueryContext(ctx, `
		SELECT lower(institution)||'|'||mask, array_agg(coalesce(display_name_override, name))
		FROM accounts WHERE active AND provider='simplefin' AND institution <> '' AND mask <> ''
		GROUP BY 1 HAVING count(DISTINCT connection_id) > 1`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out [][]string
	for rs.Next() {
		var key, names string
		if err = rs.Scan(&key, &names); err != nil {
			return nil, err
		}
		out = append(out, strings.Split(strings.Trim(names, "{}"), ","))
	}
	return out, rs.Err()
}
