// Package provider is the seam between sofar and where bank data comes from.
// SimpleFIN is the only live provider; CSV, OFX and manual entry feed the same
// ingest pipeline. Everything a provider returns is untrusted input: bank
// strings are stored and compared, never trusted, and never written to logs.
package provider

import (
	"context"
	"fmt"
	"time"

	"github.com/alec-jensen/sofar/internal/money"
)

// Account is one account as the provider describes it.
type Account struct {
	ProviderID  string
	ConnID      string // the institution connection it belongs to
	Name        string
	Institution string
	Mask        string
	Currency    string
	Balance     *money.Cents // nil when the provider sent none
	Available   *money.Cents
	BalanceDate *time.Time
}

// Txn is one transaction as the provider delivered it. Dates are instants from
// the provider; the ingest layer turns them into calendar dates in the owner's
// home zone.
type Txn struct {
	ProviderID   string
	Posted       time.Time // zero while pending (the provider sends 0)
	TransactedAt time.Time // zero when absent
	Amount       money.Cents
	Description  string
	Payee        string
	Memo         string
	MCC          string
	Pending      bool
}

// AccountBatch is one account with the transactions found in a window.
type AccountBatch struct {
	Account Account
	Txns    []Txn
}

// Window is a date range to request.
type Window struct {
	Start time.Time
	End   time.Time
}

// Batch is one response.
type Batch struct {
	Accounts []AccountBatch
	Errors   []ProviderError
	// RequestedPending records that the request asked for pending items, so the
	// sync run can prove it (S15).
	RequestedPending bool
}

// ErrKind classifies a provider error.
type ErrKind string

// Kinds of provider error.
const (
	KindAuth          ErrKind = "auth"           // the access is dead or revoked: re-claim
	KindSubscription  ErrKind = "subscription"   // the bridge subscription needs attention
	KindWindowWarning ErrKind = "window_warning" // data came back, but the range was larger than recommended: non-fatal
	KindQuota         ErrKind = "quota"          // slow down: pause for a day
	KindAccount       ErrKind = "account"        // one account failed; the others are fine
	KindGeneric       ErrKind = "generic"
)

// ProviderError is one structured error from the provider.
type ProviderError struct {
	Code      string
	Message   string
	ConnID    string
	AccountID string
	Kind      ErrKind
	// RecommendedDays is the window the provider asked for, on a window warning.
	RecommendedDays int
}

// Error implements error so a fatal ProviderError can be returned directly.
func (e ProviderError) Error() string {
	return fmt.Sprintf("provider %s: %s", e.Kind, e.Code)
}

// Provider is a source of accounts and transactions.
type Provider interface {
	// Accounts lists accounts with balances and the provider's errors.
	Accounts(ctx context.Context) ([]Account, []ProviderError, error)
	// Transactions fetches a window, always including pending items when the
	// provider supports them. accountIDs filters (nil means all).
	Transactions(ctx context.Context, w Window, accountIDs []string) (Batch, error)
	// Balances is the cheap refresh: balances only, no transactions.
	Balances(ctx context.Context, accountIDs []string) ([]Account, error)
}
