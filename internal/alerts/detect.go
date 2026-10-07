package alerts

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Account is a cash or card account as the detectors see it.
type Account struct {
	ID, Name, Kind, Subtype string
	Balance, Available      *money.Cents
	BalanceAt               *time.Time
	Limit                   *money.Cents
	CardBalance             money.Cents
}

// Txn is a recent transaction.
type Txn struct {
	ID          string
	Date        civil.Date
	SeenAt      time.Time
	Amount      money.Cents // signed
	Merchant    string      // normalized key
	Description string
	Category    string
	Pending     bool
	Reviewed    bool
	DuplicateOf string
}

// ItemSignal is a recurring item that missed, changed price or may have ended.
type ItemSignal struct {
	ItemID, Name, Kind string // kind: bill.missing, bill.price_change, income.missing
	Amount, Was        money.Cents
	On                 civil.Date
}

// Goal is a goal's progress.
type Goal struct {
	ID, Name      string
	Target, Saved money.Cents
	TargetDate    *civil.Date
	ProjectedDate *civil.Date
	Done          bool
}

// Receivable is an open debt, with the payer's own overdue threshold.
type Receivable struct {
	ID, Payer string
	Open      money.Cents
	AgeDays   int
	OverdueAt int // days; the payer's own lag, or the default
}

// Trial is a free trial that will convert to a paid plan.
type Trial struct {
	ID, Name   string
	ConvertsOn civil.Date
	Amount     money.Cents
}

// SoftState is a soft target's progress.
type SoftState struct {
	ID       string
	Name     string
	Pct      int
	AlertPct int
}

// CancelCharge is a charge that arrived after a subscription was cancelled.
type CancelCharge struct {
	ID, Name string
	On       civil.Date
	Amount   money.Cents
}

// Snapshot is everything the detectors read. It is built once per run.
type Snapshot struct {
	Now              time.Time
	Today            civil.Date
	Buffer           money.Cents
	Accounts         []Account
	Txns             []Txn // the last 120 days, newest last
	Signals          []ItemSignal
	Goals            []Goal
	Receivables      []Receivable
	Trials           []Trial
	CancelledCharges []CancelCharge
	TaxDue           []civil.Date
	SoftTargets      []SoftState

	// plan state for this month
	OverspendOpen       money.Cents
	PotUnallocated      money.Cents
	EFBalance, EFTarget money.Cents
	NewRecurring        int
	ShortfallDate       *civil.Date
	ShortfallCause      string

	ReceivablePaid    []string // payer names whose receivable was matched in the last day
	AmbiguousPaybacks int
	PatternsDemoted   int
	FailingConnection bool // sync failure of any kind
	AuthFailed        bool
	SyncPaused        bool
	LastGoodSync      *time.Time
	UnreviewedRefunds []string
}

// Settings are the owner's choices for one alert.
type Settings struct {
	Enabled   bool     `json:"enabled"`
	Threshold int64    `json:"threshold"`
	Channels  []string `json:"channels"`
	Digest    bool     `json:"digest"`
}

func cents(c money.Cents) string {
	neg := ""
	if c < 0 {
		neg, c = "-", -c
	}
	return fmt.Sprintf("%s$%d", neg, c/100)
}

func median(xs []money.Cents) money.Cents {
	if len(xs) == 0 {
		return 0
	}
	s := append([]money.Cents(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

// history is the earlier outflow amounts at a merchant before a transaction.
func history(s Snapshot, t Txn) []money.Cents {
	var out []money.Cents
	for _, x := range s.Txns {
		if x.ID != t.ID && x.Merchant == t.Merchant && x.Merchant != "" && x.Amount < 0 && !x.Pending && x.SeenAt.Before(t.SeenAt) {
			out = append(out, -x.Amount)
		}
	}
	return out
}

func fresh(s Snapshot, t Txn) bool { return s.Now.Sub(t.SeenAt) < 36*time.Hour }

// Detector turns a snapshot into candidates for one alert.
type Detector func(s Snapshot, threshold int64) []Candidate

// Detectors by alert id. daily_review_reminder is managed by the reminders service.
var Detectors = map[string]Detector{
	"low_balance": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, a := range s.Accounts {
			if a.Kind != "budget" || a.Subtype == "credit_card" || a.Balance == nil {
				continue
			}
			if *a.Balance < s.Buffer+money.Cents(th) {
				out = append(out, Candidate{AlertID: "low_balance", Key: "low_balance:" + a.ID + ":" + s.Today.String(), Title: "low balance", Body: fmt.Sprintf("%s is down to %s", a.Name, cents(*a.Balance)), Severity: Warn, Ref: a.ID})
			}
		}
		return out
	},
	"projected_shortfall": func(s Snapshot, _ int64) []Candidate {
		if s.ShortfallDate == nil {
			return nil
		}
		return []Candidate{{AlertID: "projected_shortfall", Key: "shortfall:" + s.ShortfallDate.String() + ":" + s.ShortfallCause, Title: "cash may run short",
			Body: fmt.Sprintf("on %s, mostly because of %s", s.ShortfallDate, s.ShortfallCause), Severity: Critical}}
	},
	"large_transaction": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Amount >= 0 || t.Pending || !fresh(s, t) {
				continue
			}
			big := int64(-t.Amount) >= th
			h := history(s, t)
			if !big && len(h) >= 3 && -t.Amount >= 3*median(h) && -t.Amount >= 5000 {
				big = true // far above what this merchant usually charges
			}
			if big {
				out = append(out, Candidate{AlertID: "large_transaction", Key: "large:" + t.ID, Title: "a large purchase", Body: fmt.Sprintf("%s at %s", cents(-t.Amount), t.Merchant), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
	"unusual_amount": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Amount >= 0 || t.Pending || !fresh(s, t) {
				continue
			}
			h := history(s, t)
			if len(h) < 3 {
				continue
			}
			m := median(h)
			if m > 0 && int64(-t.Amount)*100 >= int64(m)*th {
				out = append(out, Candidate{AlertID: "unusual_amount", Key: "unusual:" + t.ID, Title: "more than usual", Body: fmt.Sprintf("%s at %s, where %s is usual", cents(-t.Amount), t.Merchant, cents(m)), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
	"new_merchant_large": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Amount >= 0 || t.Pending || !fresh(s, t) || t.Merchant == "" || int64(-t.Amount) < th {
				continue
			}
			if len(history(s, t)) == 0 {
				out = append(out, Candidate{AlertID: "new_merchant_large", Key: "newmerchant:" + t.ID, Title: "a new merchant", Body: fmt.Sprintf("%s at %s, the first time", cents(-t.Amount), t.Merchant), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
	"duplicate_suspected": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.DuplicateOf != "" && fresh(s, t) {
				out = append(out, Candidate{AlertID: "duplicate_suspected", Key: "dup:" + t.ID, Title: "possible duplicate", Body: fmt.Sprintf("%s at %s looks like one you already have", cents(t.Amount.Abs()), t.Merchant), Severity: Warn, Ref: t.ID})
			}
		}
		return out
	},
	"price_increase": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, g := range s.Signals {
			if g.Kind != "bill.price_change" || g.Was <= 0 || g.Amount <= g.Was {
				continue
			}
			if int64(g.Amount-g.Was)*10000 >= int64(g.Was)*th {
				out = append(out, Candidate{AlertID: "price_increase", Key: "price:" + g.ItemID + ":" + g.Amount.String(), Title: "a price went up", Body: fmt.Sprintf("%s went from %s to %s", g.Name, cents(g.Was), cents(g.Amount)), Severity: Warn, Ref: g.ItemID})
			}
		}
		return out
	},
	"new_recurring": func(s Snapshot, _ int64) []Candidate {
		if s.NewRecurring == 0 {
			return nil
		}
		return []Candidate{{AlertID: "new_recurring", Key: fmt.Sprintf("recurring:%s:%d", s.Today.Month(), s.NewRecurring), Title: "something looks recurring", Body: fmt.Sprintf("%d charges repeat. confirm them in bills", s.NewRecurring), Severity: Info}}
	},
	"tax_estimate_due": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, d := range s.TaxDue {
			if n := d.DaysSince(s.Today); n >= 0 && n <= int(th) {
				out = append(out, Candidate{AlertID: "tax_estimate_due", Key: "tax:" + d.String(), Title: "an estimated tax payment is due", Body: fmt.Sprintf("your reminder date is %s. informational only, not tax advice.", d), Severity: Warn})
			}
		}
		return out
	},
	"soft_target": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, t := range s.SoftTargets {
			if t.Pct >= t.AlertPct {
				out = append(out, Candidate{AlertID: "soft_target", Key: fmt.Sprintf("soft:%s:%s", t.ID, s.Today.Month()), Title: "a soft target is close", Body: fmt.Sprintf("%s is at %d percent of the target you set. it is only a guide.", t.Name, t.Pct), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
	"cancelled_charged": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, c := range s.CancelledCharges {
			out = append(out, Candidate{AlertID: "cancelled_charged", Key: "cancelled:" + c.ID + ":" + c.On.String(), Title: "charged after cancelling",
				Body: fmt.Sprintf("%s charged %s on %s, after you cancelled it", c.Name, cents(c.Amount), c.On), Severity: Warn, Ref: c.ID})
		}
		return out
	},
	"trial_converting": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, t := range s.Trials {
			if d := t.ConvertsOn.DaysSince(s.Today); d >= 0 && d <= int(th) {
				out = append(out, Candidate{AlertID: "trial_converting", Key: "trial:" + t.ID, Title: "a trial is about to convert", Body: fmt.Sprintf("%s starts charging %s on %s", t.Name, cents(t.Amount), t.ConvertsOn), Severity: Warn, Ref: t.ID})
			}
		}
		return out
	},
	"fees": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Amount >= 0 || !fresh(s, t) {
				continue
			}
			d := strings.ToLower(t.Description)
			for _, w := range []string{"overdraft", "nsf", "late fee", "annual fee", "interest charge", "finance charge", "service charge"} {
				if strings.Contains(d, w) {
					out = append(out, Candidate{AlertID: "fees", Key: "fee:" + t.ID, Title: "a fee", Body: fmt.Sprintf("%s charged for %s", cents(-t.Amount), w), Severity: Warn, Ref: t.ID})
					break
				}
			}
		}
		return out
	},
	"bill_due_reserve_short": func(s Snapshot, th int64) []Candidate {
		var cash, due money.Cents
		for _, a := range s.Accounts {
			if a.Kind == "budget" && a.Subtype != "credit_card" && a.Balance != nil {
				cash += *a.Balance
			}
		}
		var names []string
		for _, g := range s.Signals {
			if g.Kind == "bill.due" && g.On.DaysSince(s.Today) >= 0 && g.On.DaysSince(s.Today) <= int(th) {
				due += g.Amount
				names = append(names, g.Name)
			}
		}
		if due > 0 && cash < due {
			return []Candidate{{AlertID: "bill_due_reserve_short", Key: "billshort:" + s.Today.String(), Title: "a bill is coming and cash is short", Body: fmt.Sprintf("%s due soon, %s needed, %s in your accounts", strings.Join(names, ", "), cents(due), cents(cash)), Severity: Warn}}
		}
		return nil
	},
	"bill_missing": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, g := range s.Signals {
			if g.Kind == "bill.missing" {
				out = append(out, Candidate{AlertID: "bill_missing", Key: "billmissing:" + g.ItemID + ":" + g.On.String(), Title: "a bill has not shown up", Body: fmt.Sprintf("%s was due %s", g.Name, g.On), Severity: Warn, Ref: g.ItemID})
			}
		}
		return out
	},
	"overspend": func(s Snapshot, _ int64) []Candidate {
		if s.OverspendOpen <= 0 {
			return nil
		}
		return []Candidate{{AlertID: "overspend", Key: "overspend:" + s.Today.Month().String(), Title: "you are over this month", Body: fmt.Sprintf("by %s. choose where it should come from", cents(s.OverspendOpen)), Severity: Critical}}
	},
	"pot_unallocated": func(s Snapshot, th int64) []Candidate {
		if s.PotUnallocated <= 0 || int64(s.Today.D) < th {
			return nil
		}
		return []Candidate{{AlertID: "pot_unallocated", Key: "pot:" + s.Today.Month().String(), Title: "uncategorized money is waiting", Body: fmt.Sprintf("%s has no job yet. if it stays, it goes to savings at month end", cents(s.PotUnallocated)), Severity: Info}}
	},
	"income_received": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Amount >= 5000 && !t.Pending && fresh(s, t) && (t.Category == "salary" || t.Category == "self_employment") {
				out = append(out, Candidate{AlertID: "income_received", Key: "income:" + t.ID, Title: "income arrived", Body: fmt.Sprintf("%s from %s", cents(t.Amount), t.Merchant), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
	"income_missing": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, g := range s.Signals {
			if g.Kind == "income.missing" {
				out = append(out, Candidate{AlertID: "income_missing", Key: "incomemissing:" + g.ItemID + ":" + g.On.String(), Title: "a paycheck is late", Body: fmt.Sprintf("%s was expected %s", g.Name, g.On), Severity: Warn, Ref: g.ItemID})
			}
		}
		return out
	},
	"goal_behind": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, g := range s.Goals {
			if g.Done || g.TargetDate == nil {
				continue
			}
			left := g.TargetDate.DaysSince(s.Today)
			behind := g.ProjectedDate != nil && g.ProjectedDate.After(*g.TargetDate)
			if behind || (left >= 0 && left <= int(th) && g.Saved < g.Target) {
				out = append(out, Candidate{AlertID: "goal_behind", Key: "goal:" + g.ID + ":" + s.Today.Month().String(), Title: "a goal needs attention", Body: fmt.Sprintf("%s: %s of %s, due %s", g.Name, cents(g.Saved), cents(g.Target), g.TargetDate), Severity: Info, Ref: g.ID})
			}
		}
		return out
	},
	"ef_below_target": func(s Snapshot, _ int64) []Candidate {
		if s.EFTarget <= 0 || s.EFBalance >= s.EFTarget {
			return nil
		}
		return []Candidate{{AlertID: "ef_below_target", Key: "ef:" + s.Today.Month().String(), Title: "emergency fund below target", Body: fmt.Sprintf("%s of %s", cents(s.EFBalance), cents(s.EFTarget)), Severity: Info}}
	},
	"receivable_overdue": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, r := range s.Receivables {
			if r.AgeDays >= r.OverdueAt {
				out = append(out, Candidate{AlertID: "receivable_overdue", Key: "owed:" + r.ID + ":" + fmt.Sprint(r.OverdueAt), Title: "someone owes you", Body: fmt.Sprintf("%s still owes %s after %d days", r.Payer, cents(r.Open), r.AgeDays), Severity: Info, Ref: r.ID})
			}
		}
		return out
	},
	"receivable_paid": func(s Snapshot, _ int64) []Candidate {
		var out []Candidate
		for _, p := range s.ReceivablePaid {
			out = append(out, Candidate{AlertID: "receivable_paid", Key: "paid:" + p + ":" + s.Today.String(), Title: "a payback arrived", Body: p + " paid you back. confirm the link in review", Severity: Info})
		}
		return out
	},
	"ambiguous_payback": func(s Snapshot, _ int64) []Candidate {
		if s.AmbiguousPaybacks == 0 {
			return nil
		}
		return []Candidate{{AlertID: "ambiguous_payback", Key: fmt.Sprintf("ambiguous:%s:%d", s.Today, s.AmbiguousPaybacks), Title: "a payback needs a choice", Body: fmt.Sprintf("%d payments fit more than one expense", s.AmbiguousPaybacks), Severity: Info}}
	},
	"pattern_demoted": func(s Snapshot, _ int64) []Candidate {
		if s.PatternsDemoted == 0 {
			return nil
		}
		return []Candidate{{AlertID: "pattern_demoted", Key: fmt.Sprintf("demoted:%s:%d", s.Today, s.PatternsDemoted), Title: "a payback habit was paused", Body: "after a rejection, sofar went back to suggesting only", Severity: Info}}
	},
	"sync_failure": func(s Snapshot, _ int64) []Candidate {
		if !s.FailingConnection || s.AuthFailed {
			return nil
		}
		return []Candidate{{AlertID: "sync_failure", Key: "syncfail:" + s.Today.String(), Title: "the last sync failed", Body: "sofar will try again. your numbers may be a little behind", Severity: Warn}}
	},
	"auth_failure": func(s Snapshot, _ int64) []Candidate {
		if !s.AuthFailed {
			return nil
		}
		return []Candidate{{AlertID: "auth_failure", Key: "auth:" + s.Today.String(), Title: "your bank connection needs attention", Body: "create a new setup token and connect again", Severity: Critical}}
	},
	"sync_paused": func(s Snapshot, _ int64) []Candidate {
		if !s.SyncPaused {
			return nil
		}
		return []Candidate{{AlertID: "sync_paused", Key: "paused:" + s.Today.String(), Title: "sync is paused", Body: "the bank bridge asked sofar to slow down. it resumes on its own", Severity: Critical}}
	},
	"stale_data": func(s Snapshot, th int64) []Candidate {
		if s.LastGoodSync == nil || s.Now.Sub(*s.LastGoodSync) < time.Duration(th)*time.Hour {
			return nil
		}
		return []Candidate{{AlertID: "stale_data", Key: "stale:" + s.Today.String(), Title: "data is stale", Body: fmt.Sprintf("the last good sync was %d hours ago", int(s.Now.Sub(*s.LastGoodSync).Hours())), Severity: Warn}}
	},
	"card_utilization_high": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, a := range s.Accounts {
			if a.Limit == nil || *a.Limit <= 0 {
				continue
			}
			if bp := int64(a.CardBalance) * 10000 / int64(*a.Limit); bp >= th {
				out = append(out, Candidate{AlertID: "card_utilization_high", Key: "util:" + a.ID + ":" + s.Today.Month().String(), Title: "a card is running high", Body: fmt.Sprintf("%s is at %d%% of its limit", a.Name, bp/100), Severity: Warn, Ref: a.ID})
			}
		}
		return out
	},
	"large_pending": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Pending && t.Amount < 0 && int64(-t.Amount) >= th {
				out = append(out, Candidate{AlertID: "large_pending", Key: "pending:" + t.ID, Title: "a large charge is pending", Body: fmt.Sprintf("%s at %s", cents(-t.Amount), t.Merchant), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
	"unusual_refund": func(s Snapshot, th int64) []Candidate {
		var out []Candidate
		for _, t := range s.Txns {
			if t.Amount <= 0 || t.Pending || !fresh(s, t) || int64(t.Amount) < th {
				continue
			}
			d := strings.ToLower(t.Description)
			if t.Category == "refund" || strings.Contains(d, "refund") || strings.Contains(d, "chargeback") {
				out = append(out, Candidate{AlertID: "unusual_refund", Key: "refund:" + t.ID, Title: "a large refund", Body: fmt.Sprintf("%s from %s", cents(t.Amount), t.Merchant), Severity: Info, Ref: t.ID})
			}
		}
		return out
	},
}
