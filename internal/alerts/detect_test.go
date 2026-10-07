package alerts

import (
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

var now = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
var today = civil.Date{Y: 2026, M: 10, D: 20}

func base() Snapshot                 { return Snapshot{Now: now, Today: today} }
func usd(n int64) money.Cents        { return money.Cents(n * 100) }
func ptr(c money.Cents) *money.Cents { return &c }
func dp(d civil.Date) *civil.Date    { return &d }

func run(id string, s Snapshot) []Candidate {
	d, _ := ByID(id)
	return Detectors[id](s, d.Threshold)
}

func fires(t *testing.T, id string, s Snapshot) Candidate {
	t.Helper()
	got := run(id, s)
	if len(got) != 1 {
		t.Fatalf("%s should fire once, got %+v", id, got)
	}
	c := got[0]
	if c.AlertID != id || c.Key == "" || c.Title == "" || strings.Contains(c.Title+c.Body, "!") {
		t.Fatalf("a candidate has an id, a key and calm copy: %+v", c)
	}
	return c
}

func quiet(t *testing.T, id string, s Snapshot) {
	t.Helper()
	if got := run(id, s); len(got) != 0 {
		t.Fatalf("%s should stay quiet: %+v", id, got)
	}
}

func txn(id, merchant string, amount money.Cents, ago time.Duration) Txn {
	return Txn{ID: id, Merchant: merchant, Description: merchant, Amount: amount, SeenAt: now.Add(-ago), Date: today}
}

// usual puts five earlier $40 purchases at a merchant in the history.
func usual(s Snapshot, merchant string) Snapshot {
	for i := 0; i < 5; i++ {
		s.Txns = append(s.Txns, txn("h"+merchant+string(rune('a'+i)), merchant, -usd(40), time.Duration(200+i*24)*time.Hour))
	}
	return s
}

func TestS19_3_CatalogHasEveryAlertAndDefaultsPushOnlyFive(t *testing.T) {
	var on []string
	for _, d := range Catalog {
		if d.DefaultOn {
			on = append(on, d.ID)
		}
		if _, ok := Detectors[d.ID]; !ok && !d.Managed {
			t.Errorf("%s has no detector", d.ID)
		}
	}
	want := map[string]bool{"auth_failure": true, "sync_paused": true, "overspend": true, "projected_shortfall": true, "daily_review_reminder": true}
	if len(on) != 5 {
		t.Fatalf("push by default: %v", on)
	}
	for _, id := range on {
		if !want[id] {
			t.Errorf("%s is not one of the five", id)
		}
	}
	if len(Catalog) < 29 {
		t.Fatalf("the catalog of S19.3: %d", len(Catalog))
	}
}

func TestS19_3_Alert_low_balance(t *testing.T) {
	s := base()
	s.Accounts = []Account{{ID: "a", Name: "checking", Kind: "budget", Balance: ptr(usd(20))}, {ID: "c", Name: "visa", Kind: "budget", Subtype: "credit_card", Balance: ptr(-usd(900))}}
	fires(t, "low_balance", s)
	s.Accounts[0].Balance = ptr(usd(900))
	quiet(t, "low_balance", s)
}

func TestS19_3_Alert_projected_shortfall(t *testing.T) {
	s := base()
	quiet(t, "projected_shortfall", s)
	s.ShortfallDate, s.ShortfallCause = dp(civil.Date{Y: 2026, M: 10, D: 28}), "rent"
	c := fires(t, "projected_shortfall", s)
	if !strings.Contains(c.Body, "2026-10-28") || !strings.Contains(c.Body, "rent") || c.Severity != Critical {
		t.Fatalf("it names the day and the cause: %+v", c)
	}
}

func TestS19_3_Alert_large_transaction(t *testing.T) {
	s := usual(base(), "kroger")
	s.Txns = append(s.Txns, txn("big", "tv store", -usd(900), time.Hour))
	fires(t, "large_transaction", s)
	// a multiple of that merchant's median also counts
	s2 := usual(base(), "kroger")
	s2.Txns = append(s2.Txns, txn("x", "kroger", -usd(150), time.Hour))
	fires(t, "large_transaction", s2)
	quiet(t, "large_transaction", usual(base(), "kroger"))
}

func TestS19_3_Alert_unusual_amount(t *testing.T) {
	s := usual(base(), "kroger")
	s.Txns = append(s.Txns, txn("x", "kroger", -usd(120), time.Hour))
	fires(t, "unusual_amount", s)
	s = usual(base(), "kroger")
	s.Txns = append(s.Txns, txn("x", "kroger", -usd(45), time.Hour))
	quiet(t, "unusual_amount", s)
	s = base()
	s.Txns = append(s.Txns, txn("x", "new place", -usd(500), time.Hour))
	quiet(t, "unusual_amount", s) // no history is not "unusual"
}

func TestS19_3_Alert_new_merchant_large(t *testing.T) {
	s := base()
	s.Txns = []Txn{txn("x", "mystery llc", -usd(250), time.Hour)}
	fires(t, "new_merchant_large", s)
	s.Txns = append(usual(base(), "mystery llc").Txns, txn("x", "mystery llc", -usd(250), time.Hour))
	quiet(t, "new_merchant_large", s)
}

func TestS19_3_Alert_duplicate_suspected(t *testing.T) {
	s := base()
	tx := txn("x", "shop", -usd(30), time.Hour)
	tx.DuplicateOf = "y"
	s.Txns = []Txn{tx}
	fires(t, "duplicate_suspected", s)
}

func TestS19_3_Alert_price_increase(t *testing.T) {
	s := base()
	s.Signals = []ItemSignal{{ItemID: "n", Name: "netflix", Kind: "bill.price_change", Was: usd(15), Amount: usd(18)}}
	fires(t, "price_increase", s)
	s.Signals[0].Amount = usd(15) + 10
	quiet(t, "price_increase", s) // under three percent
}

func TestS19_3_Alert_new_recurring(t *testing.T) {
	s := base()
	quiet(t, "new_recurring", s)
	s.NewRecurring = 2
	fires(t, "new_recurring", s)
}

func TestS19_3_Alert_trial_converting(t *testing.T) {
	s := base()
	s.Trials = []Trial{{ID: "t", Name: "music app", ConvertsOn: today.AddDays(2), Amount: usd(11)}}
	fires(t, "trial_converting", s)
	s.Trials[0].ConvertsOn = today.AddDays(20)
	quiet(t, "trial_converting", s)
}

func TestS19_3_Alert_fees(t *testing.T) {
	s := base()
	tx := txn("f", "bank", -usd(35), time.Hour)
	tx.Description = "OVERDRAFT FEE"
	s.Txns = []Txn{tx}
	fires(t, "fees", s)
}

func TestS19_3_Alert_bill_due_reserve_short(t *testing.T) {
	s := base()
	s.Accounts = []Account{{ID: "a", Name: "checking", Kind: "budget", Balance: ptr(usd(300))}}
	s.Signals = []ItemSignal{{Name: "rent", Kind: "bill.due", Amount: usd(1200), On: today.AddDays(3)}}
	fires(t, "bill_due_reserve_short", s)
	s.Accounts[0].Balance = ptr(usd(2000))
	quiet(t, "bill_due_reserve_short", s)
}

func TestS19_3_Alert_bill_missing(t *testing.T) {
	s := base()
	s.Signals = []ItemSignal{{ItemID: "r", Name: "rent", Kind: "bill.missing", On: today.AddDays(-5)}}
	fires(t, "bill_missing", s)
}

func TestS19_3_Alert_overspend(t *testing.T) {
	s := base()
	quiet(t, "overspend", s)
	s.OverspendOpen = usd(25)
	if c := fires(t, "overspend", s); c.Severity != Critical {
		t.Fatal("overspend is critical")
	}
}

func TestS19_3_Alert_pot_unallocated(t *testing.T) {
	s := base()
	s.PotUnallocated = usd(300)
	fires(t, "pot_unallocated", s)
	s.Today = civil.Date{Y: 2026, M: 10, D: 5}
	quiet(t, "pot_unallocated", s) // early in the month it can wait
}

func TestS19_3_Alert_income_received(t *testing.T) {
	s := base()
	tx := txn("p", "acme payroll", usd(2000), time.Hour)
	tx.Category = "salary"
	s.Txns = []Txn{tx}
	fires(t, "income_received", s)
}

func TestS19_3_Alert_income_missing(t *testing.T) {
	s := base()
	s.Signals = []ItemSignal{{ItemID: "i", Name: "acme payroll", Kind: "income.missing", On: today.AddDays(-4)}}
	fires(t, "income_missing", s)
}

func TestS19_3_Alert_goal_behind(t *testing.T) {
	s := base()
	s.Goals = []Goal{{ID: "g", Name: "laptop", Target: usd(2000), Saved: usd(300), TargetDate: dp(today.AddDays(20))}}
	fires(t, "goal_behind", s)
	s.Goals[0].TargetDate = dp(today.AddDays(400))
	quiet(t, "goal_behind", s)
	s.Goals[0].ProjectedDate = dp(today.AddDays(500))
	fires(t, "goal_behind", s) // projected after the deadline
}

func TestS19_3_Alert_ef_below_target(t *testing.T) {
	s := base()
	s.EFTarget, s.EFBalance = usd(9000), usd(4000)
	fires(t, "ef_below_target", s)
	s.EFBalance = usd(9000)
	quiet(t, "ef_below_target", s)
}

func TestS19_3_Alert_receivable_overdue(t *testing.T) {
	s := base()
	s.Receivables = []Receivable{{ID: "r", Payer: "dad", Open: usd(11), AgeDays: 6, OverdueAt: 5}, {ID: "s", Payer: "aunt", Open: usd(20), AgeDays: 6, OverdueAt: 21}}
	c := fires(t, "receivable_overdue", s)
	if !strings.Contains(c.Body, "dad") {
		t.Fatalf("relative to the payer's own lag: %+v", c)
	}
}

func TestS19_3_Alert_receivable_paid(t *testing.T) {
	s := base()
	s.ReceivablePaid = []string{"dad"}
	fires(t, "receivable_paid", s)
}

func TestS19_3_Alert_ambiguous_payback(t *testing.T) {
	s := base()
	s.AmbiguousPaybacks = 1
	fires(t, "ambiguous_payback", s)
}

func TestS19_3_Alert_pattern_demoted(t *testing.T) {
	s := base()
	s.PatternsDemoted = 1
	fires(t, "pattern_demoted", s)
}

func TestS19_3_Alert_sync_failure(t *testing.T) {
	s := base()
	s.FailingConnection = true
	fires(t, "sync_failure", s)
	s.AuthFailed = true
	quiet(t, "sync_failure", s) // an auth failure has its own, louder alert
	fires(t, "auth_failure", s)
}

func TestS19_3_Alert_sync_paused(t *testing.T) {
	s := base()
	s.SyncPaused = true
	fires(t, "sync_paused", s)
}

func TestS19_3_Alert_stale_data(t *testing.T) {
	s := base()
	old := now.Add(-60 * time.Hour)
	s.LastGoodSync = &old
	fires(t, "stale_data", s)
	recent := now.Add(-2 * time.Hour)
	s.LastGoodSync = &recent
	quiet(t, "stale_data", s)
}

func TestS19_3_Alert_card_utilization_high(t *testing.T) {
	s := base()
	s.Accounts = []Account{{ID: "c", Name: "visa", Subtype: "credit_card", Limit: ptr(usd(1000)), CardBalance: usd(800)}}
	fires(t, "card_utilization_high", s)
	s.Accounts[0].CardBalance = usd(100)
	quiet(t, "card_utilization_high", s)
}

func TestS19_3_Alert_large_pending(t *testing.T) {
	s := base()
	tx := txn("p", "hotel", -usd(400), time.Hour)
	tx.Pending = true
	s.Txns = []Txn{tx}
	fires(t, "large_pending", s)
}

func TestS19_3_Alert_unusual_refund(t *testing.T) {
	s := base()
	tx := txn("r", "store", usd(300), time.Hour)
	tx.Description = "STORE REFUND"
	s.Txns = []Txn{tx}
	fires(t, "unusual_refund", s)
}

func TestS19_3_EachAlertFiresOnceNotEveryRun(t *testing.T) {
	// the same finding yields the same key on a later run, which is how the inbox avoids telling twice
	s := base()
	s.OverspendOpen = usd(10)
	a, b := run("overspend", s)[0].Key, run("overspend", s)[0].Key
	if a != b {
		t.Fatal("keys are stable")
	}
	s.Today = civil.Date{Y: 2026, M: 11, D: 2}
	if run("overspend", s)[0].Key == a {
		t.Fatal("a new month is a new overspend")
	}
}

func spend(id, merchant, cat string, amt money.Cents, d civil.Date) Txn {
	return Txn{ID: id, Merchant: merchant, Description: merchant, Category: cat, Amount: -amt, Date: d, SeenAt: now.Add(-time.Duration(today.DaysSince(d)) * 24 * time.Hour)}
}

func kinds(in []Insight) map[string]Insight {
	m := map[string]Insight{}
	for _, i := range in {
		m[i.Kind] = i
	}
	return m
}

func TestS19_3_InsightCategoryAndPaceAndConcentration(t *testing.T) {
	s := base()
	for _, ym := range []civil.YearMonth{{Y: 2026, M: 8}, {Y: 2026, M: 9}} {
		s.Txns = append(s.Txns, spend("a"+ym.String(), "kroger", "groceries", usd(100), civil.Date{Y: ym.Y, M: ym.M, D: 5}))
	}
	s.Txns = append(s.Txns, spend("n1", "kroger", "groceries", usd(300), civil.Date{Y: 2026, M: 10, D: 6}))
	got := kinds(Insights(s))
	c, ok := got["category_trend"]
	if !ok || !strings.Contains(c.Title, "groceries") || c.Why == "" {
		t.Fatalf("category trend with a why: %+v", got)
	}
	if _, ok := got["pace"]; !ok {
		t.Fatal("pace")
	}
	if _, ok := got["concentration"]; !ok {
		t.Fatal("one merchant is all of it")
	}
}

func TestS19_3_InsightQuietWhenSteady(t *testing.T) {
	s := base()
	for _, ym := range []civil.YearMonth{{Y: 2026, M: 8}, {Y: 2026, M: 9}, {Y: 2026, M: 10}} {
		s.Txns = append(s.Txns, spend("a"+ym.String(), "kroger", "groceries", usd(100), civil.Date{Y: ym.Y, M: ym.M, D: 5}))
		s.Txns = append(s.Txns, spend("b"+ym.String(), "shell", "gas", usd(60), civil.Date{Y: ym.Y, M: ym.M, D: 8}))
	}
	got := kinds(Insights(s))
	if _, bad := got["category_trend"]; bad {
		t.Fatalf("steady spending says nothing: %+v", got)
	}
	if _, bad := got["pace"]; bad {
		t.Fatal("no pace insight")
	}
}

func TestS19_3_InsightSavingsRateCreepAndAnomaly(t *testing.T) {
	s := usual(base(), "kroger")
	s.Txns = append(s.Txns, Txn{ID: "pay", Merchant: "acme", Category: "salary", Amount: usd(3000), Date: civil.Date{Y: 2026, M: 9, D: 1}, SeenAt: now.Add(-40 * 24 * time.Hour)})
	s.Txns = append(s.Txns, spend("x", "kroger", "groceries", usd(1000), civil.Date{Y: 2026, M: 9, D: 9}))
	s.Signals = []ItemSignal{{Name: "netflix", Kind: "bill.price_change", Was: usd(15), Amount: usd(18)}}
	big := spend("big", "kroger", "groceries", usd(300), today)
	big.SeenAt = now.Add(-time.Hour)
	s.Txns = append(s.Txns, big)
	got := kinds(Insights(s))
	for _, k := range []string{"savings_rate", "subscription_creep", "anomaly"} {
		if _, ok := got[k]; !ok {
			t.Errorf("missing %s: %+v", k, got)
		}
	}
	if !strings.Contains(got["savings_rate"].Title, "%") || strings.Contains(got["savings_rate"].Title+got["savings_rate"].Body, "!") {
		t.Fatal("calm copy")
	}
	in := Insights(s)
	for i := 1; i < len(in); i++ {
		if in[i].Score > in[i-1].Score {
			t.Fatal("ranked best first")
		}
	}
}

func TestS19_3_Alert_tax_estimate_due(t *testing.T) {
	s := base()
	s.TaxDue = []civil.Date{today.AddDays(5), today.AddDays(40), today.AddDays(-2)}
	c := fires(t, "tax_estimate_due", s)
	if !strings.Contains(c.Body, "not tax advice") {
		t.Fatalf("informational only: %+v", c)
	}
	s.TaxDue = nil
	quiet(t, "tax_estimate_due", s)
}

func TestS19_3_Alert_soft_target(t *testing.T) {
	s := base()
	s.SoftTargets = []SoftState{{ID: "a", Name: "groceries", Pct: 95, AlertPct: 90}, {ID: "b", Name: "dining", Pct: 40, AlertPct: 90}}
	c := fires(t, "soft_target", s)
	if !strings.Contains(c.Body, "only a guide") {
		t.Fatalf("%+v", c)
	}
	s.SoftTargets = s.SoftTargets[1:]
	quiet(t, "soft_target", s)
}
