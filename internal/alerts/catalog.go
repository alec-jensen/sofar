// Package alerts is the alert catalog (S19.3): what can be noticed, which of it
// is switched on, and how it reaches the owner. Detectors are pure functions
// over a snapshot of the data, so each is easy to test; the engine stores what
// they find in an inbox and delivers it through channels, respecting quiet
// hours and the one-reminder-a-day limit. Defaults push only five alerts.
package alerts

// Severity orders what matters.
type Severity int

// Severities.
const (
	Info Severity = iota
	Warn
	Critical
)

// Def describes one alert in the catalog.
type Def struct {
	ID    string
	Name  string
	Group string
	// DefaultOn: pushed by default (the five of S16). Every other alert is opt-in.
	DefaultOn bool
	// Threshold is the default for alerts that have one (cents, basis points or days; see Unit).
	Threshold int64
	Unit      string
	Severity  Severity
	// Managed means another service sends it (the daily review reminder).
	Managed bool
}

// Catalog is every alert, in the order S19.3 lists them.
var Catalog = []Def{
	{ID: "low_balance", Name: "low balance", Group: "cash", Threshold: 5000, Unit: "cents", Severity: Warn},
	{ID: "projected_shortfall", Name: "projected shortfall", Group: "cash", DefaultOn: true, Severity: Critical},
	{ID: "large_transaction", Name: "large transaction", Group: "spending", Threshold: 50000, Unit: "cents", Severity: Info},
	{ID: "unusual_amount", Name: "unusual amount at a known merchant", Group: "spending", Threshold: 250, Unit: "percent of the usual", Severity: Info},
	{ID: "new_merchant_large", Name: "new merchant above an amount", Group: "spending", Threshold: 10000, Unit: "cents", Severity: Info},
	{ID: "duplicate_suspected", Name: "duplicate suspected", Group: "data", Severity: Warn},
	{ID: "price_increase", Name: "subscription price increase", Group: "bills", Threshold: 300, Unit: "basis points", Severity: Warn},
	{ID: "new_recurring", Name: "new recurring detected", Group: "bills", Severity: Info},
	{ID: "tax_estimate_due", Name: "estimated tax payment due", Group: "plan", Threshold: 7, Unit: "days", Severity: Warn},
	{ID: "soft_target", Name: "a soft target is nearly reached", Group: "spending", Severity: Info},
	{ID: "cancelled_charged", Name: "charged after cancelling", Group: "bills", Severity: Warn},
	{ID: "trial_converting", Name: "trial converting", Group: "bills", Threshold: 3, Unit: "days", Severity: Warn},
	{ID: "fees", Name: "overdraft, late, annual and interest fees", Group: "spending", Severity: Warn},
	{ID: "bill_due_reserve_short", Name: "bill due soon with money short", Group: "bills", Threshold: 5, Unit: "days", Severity: Warn},
	{ID: "bill_missing", Name: "bill missing", Group: "bills", Severity: Warn},
	{ID: "overspend", Name: "overspend", Group: "plan", DefaultOn: true, Severity: Critical},
	{ID: "pot_unallocated", Name: "uncategorized money waiting", Group: "plan", Threshold: 15, Unit: "day of the month", Severity: Info},
	{ID: "income_received", Name: "income received", Group: "plan", Severity: Info},
	{ID: "income_missing", Name: "income missing", Group: "plan", Severity: Warn},
	{ID: "goal_behind", Name: "goal behind or near its deadline", Group: "plan", Threshold: 60, Unit: "days", Severity: Info},
	{ID: "ef_below_target", Name: "emergency fund below target", Group: "plan", Severity: Info},
	{ID: "receivable_overdue", Name: "receivable overdue", Group: "owed", Severity: Info},
	{ID: "receivable_paid", Name: "payment received that matches a receivable", Group: "owed", Severity: Info},
	{ID: "ambiguous_payback", Name: "a payback needs a choice", Group: "owed", Severity: Info},
	{ID: "pattern_demoted", Name: "a payback habit was demoted", Group: "owed", Severity: Info},
	{ID: "sync_failure", Name: "sync failure", Group: "data", Severity: Warn},
	{ID: "auth_failure", Name: "connection needs attention", Group: "data", DefaultOn: true, Severity: Critical},
	{ID: "sync_paused", Name: "sync paused", Group: "data", DefaultOn: true, Severity: Critical},
	{ID: "stale_data", Name: "stale data", Group: "data", Threshold: 48, Unit: "hours", Severity: Warn},
	{ID: "daily_review_reminder", Name: "daily review reminder", Group: "review", DefaultOn: true, Managed: true, Severity: Info},
	{ID: "card_utilization_high", Name: "card utilization high", Group: "cash", Threshold: 7000, Unit: "basis points", Severity: Warn},
	{ID: "large_pending", Name: "large pending item", Group: "cash", Threshold: 20000, Unit: "cents", Severity: Info},
	{ID: "unusual_refund", Name: "unusual refund", Group: "spending", Threshold: 20000, Unit: "cents", Severity: Info},
}

// ByID finds a definition.
func ByID(id string) (Def, bool) {
	for _, d := range Catalog {
		if d.ID == id {
			return d, true
		}
	}
	return Def{}, false
}

// Candidate is one thing a detector noticed. Key makes it unique, so noticing it
// again tomorrow does not tell the owner twice.
type Candidate struct {
	AlertID  string
	Key      string
	Title    string
	Body     string
	Severity Severity
	// Ref is what the alert is about (a transaction, an item, an account), for deep links.
	Ref string
}
