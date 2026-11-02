//go:build integration

package reimburse_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/receivables"
	"github.com/alec-jensen/sofar/internal/reimburse"
	"github.com/alec-jensen/sofar/internal/sim"
	"github.com/alec-jensen/sofar/internal/testkit"
)

// Adversarial tests for reimbursement matching (S12a, S12b, non-negotiable 7):
// the system may only link tentatively in two cases (an exact receivable match
// and a proven pattern), never confirms, and a link never exceeds what is left.

// tryProcess runs the matcher and returns its error instead of failing, and turns a
// panic into an error, so hostile inputs can be asserted on.
func (e *env) tryProcess() (ds []reimburse.Decision, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	tx, err := e.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ds, err = e.svc.Process(context.Background(), tx)
	if err != nil {
		return ds, err
	}
	return ds, tx.Commit()
}

type linkRow struct {
	id                        int64
	pay, exp, state, by, recv string
	amount                    int64
}

func (e *env) allLinks() []linkRow {
	rs, err := e.db.Query(`SELECT id, payment_txn_id::text, expense_txn_id::text, state, created_by, coalesce(receivable_id::text,''), amount FROM links ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rs.Close()
	var out []linkRow
	for rs.Next() {
		var l linkRow
		rs.Scan(&l.id, &l.pay, &l.exp, &l.state, &l.by, &l.recv, &l.amount)
		out = append(out, l)
	}
	return out
}

// checkLinkInvariants is the property every state of the world must satisfy:
// active links never exceed their payment or their expense, amounts are positive,
// the system never confirms, and system links are one of the two allowed kinds.
func (e *env) checkLinkInvariants(confirmedByUser map[int64]bool) {
	e.t.Helper()
	paid := map[string]int64{}
	netted := map[string]int64{}
	for _, l := range e.allLinks() {
		if l.amount <= 0 {
			e.t.Errorf("link %d has a non-positive amount %d", l.id, l.amount)
		}
		if l.state == links.Confirmed && !confirmedByUser[l.id] {
			e.t.Errorf("link %d (%s) is confirmed but the user never confirmed it: nothing confirms on its own", l.id, l.by)
		}
		switch l.by {
		case links.ByAutoReceivable:
			if l.recv == "" {
				e.t.Errorf("link %d is auto_receivable with no receivable", l.id)
			}
			if l.state != links.Tentative && l.state != links.Rejected && l.state != links.Removed && !confirmedByUser[l.id] {
				e.t.Errorf("link %d auto state %s", l.id, l.state)
			}
		case links.ByAutoPattern, links.ByUser:
		default:
			e.t.Errorf("link %d created_by %q is not an allowed creator", l.id, l.by)
		}
		if l.state == links.Tentative || l.state == links.Confirmed {
			paid[l.pay] += l.amount
			netted[l.exp] += l.amount
		}
	}
	for p, sum := range paid {
		if a := e.amountOf(p); sum > a {
			e.t.Errorf("payment %s linked for %d but is only %d", p, sum, a)
		}
	}
	for x, sum := range netted {
		if a := e.amountOf(x); sum > -a {
			e.t.Errorf("expense %s netted by %d but is only %d", x, sum, -a)
		}
	}
}

// snapshot is a canonical dump of everything the matcher writes.
func (e *env) snapshot() string {
	var parts []string
	q := func(name, query string) {
		rs, err := e.db.Query(query)
		if err != nil {
			e.t.Fatalf("%s: %v", name, err)
		}
		defer rs.Close()
		cols, _ := rs.Columns()
		for rs.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			rs.Scan(ptrs...)
			var b strings.Builder
			b.WriteString(name)
			for _, v := range vals {
				fmt.Fprintf(&b, "|%v", v)
			}
			parts = append(parts, b.String())
		}
	}
	q("link", `SELECT id, payment_txn_id, expense_txn_id, amount, state, created_by FROM links`)
	q("sugg", `SELECT payment_txn_id, expense_txn_id, amount, rank FROM link_suggestions`)
	q("held", `SELECT txn_id, state FROM held_payments`)
	q("evts", `SELECT count(*) FROM events`)
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// ---------------------------------------------------------------------------
// many random lives

type lifeOpts struct {
	seed      int64
	months    int
	withhold  float64 // share of paybacks whose real expense is never visible (hidden pending)
	userTeach int     // the first n paybacks are labelled correctly by the user, so patterns can graduate
}

type lifeResult struct {
	paybacks, withheld     int
	autoLinks, autoWrong   int
	activeLinks            int
	suggestionsOnWithheld  int
	userLinks              int
	confirmedByUser        map[int64]bool
	autoWrongOnWithheld    int
	patternAutoWithoutPrev int
}

// playLife replays a synthetic life day by day through the matcher. A user
// oracle only acts on a payback whose real expense is visible.
func playLife(t *testing.T, o lifeOpts) (*env, lifeResult) {
	t.Helper()
	e := setup(t)
	e.dad()
	cfg := sim.DefaultConfig(o.seed)
	cfg.Months, cfg.OutageEvery, cfg.DuplicateRate, cfg.RotateRate = o.months, 0, 0, 0
	cfg.PaybackRate = 0.5
	life := sim.Generate(cfg)
	rng := rand.New(rand.NewSource(o.seed * 7919))
	ctx := context.Background()

	byDay := map[string][]sim.Txn{}
	for _, tx := range life.Txns {
		if tx.Truth.Kind == sim.KindSpending || tx.Truth.Kind == sim.KindReimbursement {
			byDay[tx.Raw.Posted.String()] = append(byDay[tx.Raw.Posted.String()], tx)
		}
	}
	withheld := map[string]bool{}
	for _, tx := range life.Txns {
		if tx.Truth.Kind == sim.KindReimbursement && rng.Float64() < o.withhold {
			withheld[tx.Truth.Reimburses] = true
		}
	}
	res := lifeResult{confirmedByUser: map[int64]bool{}}
	dbID := map[string]string{}
	truthExp := map[string]string{} // db payment id -> sim expense id
	handled := map[string]bool{}
	taught := 0

	for dayN := 0; dayN < o.months*31+10; dayN++ {
		d := cfg.Start.AddDays(dayN)
		e.now = time.Date(d.Y, d.M, d.D, 12, 0, 0, 0, time.UTC)
		txs := byDay[d.String()]
		sort.SliceStable(txs, func(i, j int) bool { return txs[i].Raw.ID < txs[j].Raw.ID })
		for _, tx := range txs {
			if tx.Truth.Kind == sim.KindSpending {
				if withheld[tx.Raw.ID] {
					continue // the real counterpart is invisible: the hidden pending case
				}
				id := testkit.RawTxn(t, e.db, e.acct, testkit.Raw{PostedOn: d.String(), TransactedOn: tx.Appears.String(), Amount: int64(tx.Raw.Amount), Description: tx.Raw.Description})
				e.setCategory(id, tx.Truth.Category, true)
				dbID[tx.Raw.ID] = id
			} else {
				id := testkit.RawTxn(t, e.db, e.acct, testkit.Raw{PostedOn: d.String(), TransactedOn: d.String(), Amount: int64(tx.Raw.Amount), Description: tx.Raw.Description})
				truthExp[id] = tx.Truth.Reimburses
				res.paybacks++
				if withheld[tx.Truth.Reimburses] {
					res.withheld++
				}
			}
		}
		if len(txs) == 0 {
			continue
		}
		ds, err := e.tryProcess()
		if err != nil {
			t.Fatalf("seed %d day %d: %v", o.seed, dayN, err)
		}
		for _, dec := range ds {
			simExp, isPay := truthExp[dec.PaymentID]
			if !isPay || handled[dec.PaymentID] {
				continue
			}
			isWithheld := withheld[simExp]
			want := dbID[simExp]
			switch dec.Kind {
			case reimburse.KindAuto:
				handled[dec.PaymentID] = true
				res.autoLinks++
				if dec.Chosen == nil || dec.Chosen.ExpenseID != want {
					res.autoWrong++
					if isWithheld {
						res.autoWrongOnWithheld++
					}
					for _, l := range e.allLinks() {
						if l.pay == dec.PaymentID && l.state == links.Tentative {
							e.tx(func(tx *sql.Tx) { e.svc.Reject(ctx, tx, events.ActorUser, l.id) })
						}
					}
				} else {
					for _, l := range e.allLinks() {
						if l.pay == dec.PaymentID && l.state == links.Tentative {
							e.tx(func(tx *sql.Tx) { e.svc.Confirm(ctx, tx, events.ActorUser, l.id) })
							res.confirmedByUser[l.id] = true
						}
					}
				}
			case reimburse.KindSuggest:
				if isWithheld {
					res.suggestionsOnWithheld++
					continue
				}
				if taught < o.userTeach && dec.Chosen != nil && dec.Chosen.ExpenseID == want {
					handled[dec.PaymentID] = true
					taught++
					res.userLinks++
					e.tx(func(tx *sql.Tx) {
						l, err := e.svc.AcceptSuggestion(ctx, tx, events.ActorUser, dec.PaymentID, 1)
						if err != nil {
							t.Fatal(err)
						}
						if _, err = e.svc.Confirm(ctx, tx, events.ActorUser, l.ID); err != nil {
							t.Fatal(err)
						}
						res.confirmedByUser[l.ID] = true
					})
				}
			}
		}
		if dayN%11 == 0 {
			e.checkLinkInvariants(res.confirmedByUser)
		}
	}
	for _, l := range e.allLinks() {
		if l.state == links.Tentative || l.state == links.Confirmed {
			res.activeLinks++
		}
	}
	return e, res
}

// With no user teaching and no receivables, neither of the two allowed cases can
// exist, so the system must make no link at all, however many unrelated expenses
// look plausible by amount and date (the reported bug, over many random lives).
func TestS12a_Stress_NoLinkWithoutProof_ManyLives(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	for _, seed := range []int64{1, 2, 3, 4} {
		for _, withhold := range []float64{0, 0.6} {
			seed, withhold := seed, withhold
			t.Run(fmt.Sprintf("seed%d_withhold%.0f", seed, withhold*100), func(t *testing.T) {
				e, r := playLife(t, lifeOpts{seed: seed, months: 3, withhold: withhold})
				if r.paybacks == 0 {
					t.Fatal("the life had no paybacks")
				}
				if r.activeLinks != 0 || r.autoLinks != 0 {
					t.Errorf("seed %d withhold %.1f: %d paybacks, %d auto links, %d active links: the system linked with no receivable and no proven pattern", seed, withhold, r.paybacks, r.autoLinks, r.activeLinks)
				}
				e.checkLinkInvariants(nil)
				// idempotent: a re-run, and a re-run after a day, change nothing
				before := e.snapshot()
				e.process()
				e.process()
				if after := e.snapshot(); after != before {
					t.Errorf("Process is not idempotent for seed %d withhold %.1f", seed, withhold)
				}
				t.Logf("seed %d withhold %.1f: paybacks %d (withheld %d), suggestions on withheld %d", seed, withhold, r.paybacks, r.withheld, r.suggestionsOnWithheld)
			})
		}
	}
}

// After the user has taught a pattern, auto-tentative links may exist. Across
// seeds the wrong ones must stay under the 1% gate, every auto link is
// tentative, below the materiality cap, and nothing is confirmed by the system.
func TestS12b_Stress_ProvenPatternAutoLinksStaySafe(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	var auto, wrong, wrongOnWithheld, withheld int
	for _, seed := range []int64{11, 12, 13} {
		e, r := playLife(t, lifeOpts{seed: seed, months: 6, withhold: 0.4, userTeach: 4})
		e.checkLinkInvariants(r.confirmedByUser)
		for _, l := range e.allLinks() {
			if l.by == links.ByAutoPattern && l.amount > reimburse.DefaultConfig().MaterialityCents {
				t.Errorf("seed %d: auto link %d is %d cents, above the materiality cap", seed, l.id, l.amount)
			}
			if l.by == links.ByAutoPattern && l.state == links.Confirmed && !r.confirmedByUser[l.id] {
				t.Errorf("seed %d: auto link %d was confirmed without the user", seed, l.id)
			}
		}
		auto += r.autoLinks
		wrong += r.autoWrong
		wrongOnWithheld += r.autoWrongOnWithheld
		withheld += r.withheld
		t.Logf("seed %d: paybacks %d withheld %d auto %d wrong %d", seed, r.paybacks, r.withheld, r.autoLinks, r.autoWrong)
	}
	t.Logf("auto %d, wrong %d (of which on withheld expenses %d), withheld paybacks %d", auto, wrong, wrongOnWithheld, withheld)
	if auto > 0 && float64(wrong)/float64(auto) > 0.01 {
		t.Errorf("wrong auto-tentative links: %d of %d (%.2f%%) exceeds the 1%% gate", wrong, auto, 100*float64(wrong)/float64(auto))
	}
	if wrongOnWithheld > 0 {
		t.Errorf("%d auto links were made to an unrelated expense while the real one was invisible", wrongOnWithheld)
	}
}

// ---------------------------------------------------------------------------
// payback shapes

// Every shape below ends with the invariant check, and none may produce a
// system-made link unless the scenario says one is legitimate.
func TestS12a_Stress_PaybackShapes(t *testing.T) {
	type pay struct {
		day   string
		cents int64
		desc  string
	}
	cases := []struct {
		name       string
		expense    int64
		expenseDay string
		pays       []pay
		wantNoAuto bool
	}{
		{"partial_quarter", 4000, "2026-10-10", []pay{{"2026-10-12", 1000, "VENMO PAYMENT FROM DAD"}}, true},
		{"partial_one_cent", 4000, "2026-10-10", []pay{{"2026-10-12", 1, "VENMO PAYMENT FROM DAD"}}, true},
		{"late_31_days", 2200, "2026-09-01", []pay{{"2026-10-02", 1100, "VENMO PAYMENT FROM DAD"}}, true},
		{"late_200_days", 2200, "2026-03-01", []pay{{"2026-09-17", 1100, "VENMO PAYMENT FROM DAD"}}, true},
		{"doubled_same_day", 2200, "2026-10-10", []pay{{"2026-10-12", 1100, "VENMO PAYMENT FROM DAD"}, {"2026-10-12", 1100, "VENMO PAYMENT FROM DAD"}}, true},
		{"tripled_overpays", 2200, "2026-10-10", []pay{{"2026-10-12", 1100, "VENMO PAYMENT FROM DAD"}, {"2026-10-13", 1100, "VENMO PAYMENT FROM DAD"}, {"2026-10-14", 1100, "VENMO PAYMENT FROM DAD"}}, true},
		{"overpay_more_than_expense", 2200, "2026-10-10", []pay{{"2026-10-12", 9999, "VENMO PAYMENT FROM DAD"}}, true},
		{"wrong_person_exact_half", 2200, "2026-10-10", []pay{{"2026-10-12", 1100, "ZELLE PAYMENT FROM MIKE RAY 8812"}}, true},
		{"not_a_person_exact_half", 2200, "2026-10-10", []pay{{"2026-10-12", 1100, "ACME PAYROLL DIRECT DEP"}}, true},
		{"payment_before_expense", 2200, "2026-10-14", []pay{{"2026-10-01", 1100, "VENMO PAYMENT FROM DAD"}}, true},
		{"payment_same_day", 2200, "2026-10-12", []pay{{"2026-10-12", 1100, "VENMO PAYMENT FROM DAD"}}, true},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.dad()
			exp := e.expense(c.expenseDay, c.expenseDay, c.expense, "TACO PLACE", "dining_out")
			// a few unrelated distractors with plausible amounts
			for i, amt := range []int64{c.expense * 2, c.expense / 2 * 2, 1100, 2200} {
				e.expense(fmt.Sprintf("2026-10-%02d", 8+i), fmt.Sprintf("2026-10-%02d", 8+i), amt, fmt.Sprintf("OTHER PLACE %d", i), "shopping")
			}
			var ids []string
			for _, p := range c.pays {
				ids = append(ids, e.payment(p.day, p.cents, p.desc, ""))
			}
			e.now = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
			for round := 0; round < 3; round++ {
				if _, err := e.tryProcess(); err != nil {
					t.Fatal(err)
				}
			}
			e.checkLinkInvariants(nil)
			if c.wantNoAuto && len(e.activeLinks()) != 0 {
				t.Fatalf("the system linked on a guess: %+v", e.activeLinks())
			}
			// the user accepts every suggestion offered; the rest must still respect the remaining amount
			for _, id := range ids {
				e.tx(func(tx *sql.Tx) { e.svc.AcceptSuggestion(context.Background(), tx, events.ActorUser, id, 1) })
			}
			e.checkLinkInvariants(nil)
			var sum int64
			for _, l := range e.activeLinks() {
				if l.ExpenseID == exp {
					sum += l.Amount
				}
			}
			if sum > c.expense {
				t.Fatalf("expense %d reimbursed for %d", c.expense, sum)
			}
		})
	}
}

// A payment from the wrong person must not be matched to another person's
// receivable, and several receivables that all fit mean asking, never linking.
func TestS12a_Stress_ReceivablesNeverCrossPayers(t *testing.T) {
	ctx := context.Background()
	t.Run("receivable_for_mom_dad_pays_same_amount", func(t *testing.T) {
		e := setup(t)
		dad := e.dad()
		var mom = struct{ id string }{}
		e.tx(func(tx *sql.Tx) {
			c, err := e.cps.Create(ctx, tx, events.ActorUser, "Mom", "ZELLE PAYMENT FROM MOM")
			if err != nil {
				t.Fatal(err)
			}
			mom.id = c.ID
		})
		_ = dad
		x := e.expense("2026-10-14", "2026-10-14", 2200, "TACO PLACE", "dining_out")
		e.tx(func(tx *sql.Tx) {
			if _, err := e.rcv.Create(ctx, tx, events.ActorUser, receivables.Params{ExpenseID: x, Amount: 1100, CounterpartyID: &mom.id}); err != nil {
				t.Fatal(err)
			}
		})
		pay := e.payment("2026-10-16", 1100, "VENMO PAYMENT FROM DAD", "")
		d := e.process()[pay]
		if d.Kind == reimburse.KindAuto {
			t.Fatalf("dad's payment matched mom's receivable automatically: %+v", d)
		}
		for _, l := range e.allLinks() {
			if l.by == links.ByAutoReceivable {
				t.Fatalf("auto_receivable link across payers: %+v", l)
			}
		}
		e.checkLinkInvariants(nil)
	})
	t.Run("many_receivables_same_amount_never_auto", func(t *testing.T) {
		rng := rand.New(rand.NewSource(99))
		for trial := 0; trial < 12; trial++ {
			e := setup(t)
			dad := e.dad()
			n := 2 + rng.Intn(4)
			for i := 0; i < n; i++ {
				day := fmt.Sprintf("2026-10-%02d", 3+i)
				x := e.expense(day, day, 2200, fmt.Sprintf("PLACE %d", i), "dining_out")
				e.tx(func(tx *sql.Tx) {
					if _, err := e.rcv.Create(ctx, tx, events.ActorUser, receivables.Params{ExpenseID: x, Amount: 1100, CounterpartyID: &dad.ID}); err != nil {
						t.Fatal(err)
					}
				})
			}
			pay := e.payment("2026-10-15", 1100, "VENMO PAYMENT FROM DAD", "")
			d := e.process()[pay]
			if d.Kind == reimburse.KindAuto {
				t.Fatalf("trial %d: %d identical receivables, yet it auto-linked: %+v", trial, n, d)
			}
			if n := len(e.activeLinks()); n != 0 {
				t.Fatalf("trial %d: %d active links on an ambiguous payment", trial, n)
			}
			e.checkLinkInvariants(nil)
		}
	})
	t.Run("receivable_amount_far_off_is_not_auto", func(t *testing.T) {
		e := setup(t)
		dad := e.dad()
		x := e.expense("2026-10-14", "2026-10-14", 8000, "BIG DINNER", "dining_out")
		e.tx(func(tx *sql.Tx) {
			if _, err := e.rcv.Create(ctx, tx, events.ActorUser, receivables.Params{ExpenseID: x, Amount: 4000, CounterpartyID: &dad.ID}); err != nil {
				t.Fatal(err)
			}
		})
		pay := e.payment("2026-10-16", 1300, "VENMO PAYMENT FROM DAD", "")
		d := e.process()[pay]
		if d.Kind == reimburse.KindAuto {
			t.Fatalf("a third of the receivable is not an exact match: %+v", d)
		}
		e.checkLinkInvariants(nil)
	})
	t.Run("exact_match_still_waits_for_review", func(t *testing.T) {
		e := setup(t)
		dad := e.dad()
		x := e.expense("2026-10-14", "2026-10-14", 2200, "TACO PLACE", "dining_out")
		e.tx(func(tx *sql.Tx) {
			if _, err := e.rcv.Create(ctx, tx, events.ActorUser, receivables.Params{ExpenseID: x, Amount: 1100, CounterpartyID: &dad.ID}); err != nil {
				t.Fatal(err)
			}
		})
		e.payment("2026-10-16", 1100, "VENMO PAYMENT FROM DAD", "")
		for i := 0; i < 4; i++ {
			e.process()
		}
		ls := e.allLinks()
		if len(ls) != 1 || ls[0].state != links.Tentative {
			t.Fatalf("one tentative link, never confirmed by a repeat run: %+v", ls)
		}
		e.checkLinkInvariants(nil)
	})
}

// A refund from a merchant is not a person paying back: the system may suggest
// at most, never link, and never to an unrelated purchase.
func TestS12a_Stress_RefundsNeverAutoLink(t *testing.T) {
	cases := []struct {
		name         string
		refund       int64
		refundDesc   string
		expenseCents int64
	}{
		{"exact_refund_same_merchant", 2500, "AMAZON MKTPLACE REFUND", 2500},
		{"partial_refund", 1000, "AMAZON MKTPLACE REFUND", 2500},
		{"refund_larger_than_purchase", 9000, "AMAZON MKTPLACE REFUND", 2500},
		{"refund_other_merchant_same_amount", 2500, "TARGET REFUND", 2500},
		{"refund_double", 2500, "AMAZON MKTPLACE REFUND", 2500},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.dad()
			e.expense("2026-10-10", "2026-10-10", c.expenseCents, "AMAZON MKTPLACE PMTS", "shopping")
			e.expense("2026-10-11", "2026-10-11", c.refund, "WHOLE FOODS", "groceries")
			r1 := e.payment("2026-10-15", c.refund, c.refundDesc, "")
			if c.name == "refund_double" {
				e.payment("2026-10-15", c.refund, c.refundDesc, "")
			}
			for i := 0; i < 2; i++ {
				if _, err := e.tryProcess(); err != nil {
					t.Fatal(err)
				}
			}
			for _, l := range e.allLinks() {
				if l.by != links.ByUser {
					t.Fatalf("a refund was linked by the system: %+v", l)
				}
			}
			if n := len(e.activeLinks()); n != 0 {
				t.Fatalf("active links on a refund with no user action: %+v", e.activeLinks())
			}
			e.checkLinkInvariants(nil)
			_ = r1
		})
	}
}

// ---------------------------------------------------------------------------
// hostile data

func TestS12a_Stress_HostilePaymentsAndExpensesNeverPanicOrLink(t *testing.T) {
	huge := strings.Repeat("VENMO PAYMENT FROM DAD ", 5000)
	descs := []string{
		"",
		" ",
		"VENMO PAYMENT FROM DAD'; DROP TABLE links;--",
		"VENMO PAYMENT FROM DAD‮",
		strings.ReplaceAll("VENMO PAYMENT FROM DAD", " ", "\u00a0"),
		"VENMO PAYMENT FROM D\u0430D", // cyrillic a
		"(((((((((((((((((((((((((((((((((a|a)*",
		`.*[`, `\`, `%`, `_`, "$1", "${jndi:ldap://x}",
		"\U0001F4B8\U0001F4B8\U0001F4B8 PAYMENT FROM \u2603",
		"ZELLE FROM " + strings.Repeat("\u0301", 4000),
		huge,
		"\ufeffVENMO PAYMENT FROM DAD",
		"VENMO\tPAYMENT\nFROM\rDAD",
	}
	e := setup(t)
	e.dad()
	for i, d := range descs {
		day := fmt.Sprintf("2026-10-%02d", 5+i%10)
		e.expenseIn(e.acct, day, day, int64(2200+i), d, "dining_out", false)
		e.payment(day, int64(1100+i), d, d)
	}
	for round := 0; round < 3; round++ {
		if _, err := e.tryProcess(); err != nil {
			t.Fatalf("hostile text broke the matcher: %v", err)
		}
	}
	for _, l := range e.allLinks() {
		if l.by != links.ByUser && l.by != links.ByAutoReceivable && l.by != links.ByAutoPattern {
			t.Fatalf("%+v", l)
		}
	}
	if n := len(e.activeLinks()); n != 0 {
		t.Fatalf("hostile descriptions produced %d links with no proof", n)
	}
	e.checkLinkInvariants(nil)
}

func TestS12a_Stress_ExtremeAmountsNeverPanicOrCorrupt(t *testing.T) {
	amounts := []struct {
		name         string
		expense, pay int64
	}{
		{"max_payment_normal_expense", 2200, math.MaxInt64},
		{"max_both", math.MaxInt64, math.MaxInt64},
		{"max_expense_small_payment", math.MaxInt64, 1100},
		{"min_int_expense", math.MinInt64 + 1, 1100}, // stored as -(2^63-1)
		{"one_cent_both", 1, 1},
		{"one_cent_pay_big_expense", 1000000000, 1},
		{"huge_share_ratio", 3, math.MaxInt64 / 2},
	}
	for _, c := range amounts {
		c := c
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.dad()
			expCents := c.expense
			if c.expense < 0 {
				expCents = -c.expense
			}
			e.expense("2026-10-12", "2026-10-12", expCents, "BIG THING", "shopping")
			e.payment("2026-10-14", c.pay, "VENMO PAYMENT FROM DAD", "")
			e.expense("2026-10-13", "2026-10-13", 2200, "NORMAL LUNCH", "dining_out")
			for i := 0; i < 2; i++ {
				if _, err := e.tryProcess(); err != nil {
					t.Fatalf("extreme amount broke the matcher: %v", err)
				}
			}
			if n := len(e.activeLinks()); n != 0 {
				t.Fatalf("a system link on an extreme amount: %+v", e.activeLinks())
			}
			e.checkLinkInvariants(nil)
		})
	}
	t.Run("raw_int64_min_expense_and_max_payment", func(t *testing.T) {
		e := setup(t)
		e.dad()
		x := testkit.RawTxn(t, e.db, e.acct, testkit.Raw{PostedOn: "2026-10-12", TransactedOn: "2026-10-12", Amount: math.MinInt64, Description: "MIN EXPENSE"})
		e.setCategory(x, "shopping", true)
		e.payment("2026-10-14", math.MaxInt64, "VENMO PAYMENT FROM DAD", "")
		e.payment("2026-10-14", 1100, "VENMO PAYMENT FROM DAD", "")
		if _, err := e.tryProcess(); err != nil {
			t.Fatalf("int64 min expense broke the matcher: %v", err)
		}
		if n := len(e.activeLinks()); n != 0 {
			t.Fatalf("links %+v", e.activeLinks())
		}
	})
	t.Run("zero_and_negative_payment_rows", func(t *testing.T) {
		e := setup(t)
		e.dad()
		e.expense("2026-10-12", "2026-10-12", 2200, "LUNCH", "dining_out")
		e.payment("2026-10-14", 0, "VENMO PAYMENT FROM DAD", "")
		testkit.RawTxn(t, e.db, e.acct, testkit.Raw{PostedOn: "2026-10-14", TransactedOn: "2026-10-14", Amount: 0, Description: "ZERO EXPENSE"})
		e.payment("2026-10-14", -1100, "VENMO PAYMENT FROM DAD", "") // an outflow described as a payment is an expense, not a payback
		if _, err := e.tryProcess(); err != nil {
			t.Fatalf("zero/negative: %v", err)
		}
		if n := len(e.activeLinks()); n != 0 {
			t.Fatalf("links %+v", e.activeLinks())
		}
		e.checkLinkInvariants(nil)
	})
}

// Manual (user) linking is the only way to exceed things, and even then the
// store never lets two links over-draw a payment.
func TestS12a_Stress_RandomUserLinksNeverOverdraw(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(2024))
	e := setup(t)
	e.dad()
	var exps, pays []string
	for i := 0; i < 12; i++ {
		day := fmt.Sprintf("2026-10-%02d", 1+i)
		exps = append(exps, e.expense(day, day, int64(500+rng.Intn(9000)), fmt.Sprintf("SHOP %d", i), "shopping"))
		pays = append(pays, e.payment(day, int64(100+rng.Intn(6000)), "VENMO PAYMENT FROM DAD", ""))
	}
	for i := 0; i < 300; i++ {
		p, x := pays[rng.Intn(len(pays))], exps[rng.Intn(len(exps))]
		amt := int64(rng.Intn(5000))
		tx, _ := e.db.Begin()
		l, err := e.lnk.Create(ctx, tx, events.ActorUser, links.Params{PaymentID: p, ExpenseID: x, Amount: amt})
		if err == nil && rng.Intn(4) == 0 {
			e.lnk.Remove(ctx, tx, events.ActorUser, l.ID)
		}
		tx.Commit()
		if i%25 == 0 {
			e.checkLinkInvariants(nil)
		}
	}
	e.checkLinkInvariants(nil)
	// the matcher after all that mess still respects remaining amounts
	if _, err := e.tryProcess(); err != nil {
		t.Fatal(err)
	}
	e.checkLinkInvariants(nil)
}
