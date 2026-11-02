//go:build integration

package reimburse_test

import (
	"testing"

	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/reimburse"
)

// After a pattern graduates, the second allowed auto case exists. Every
// variation that is not exactly the proven pattern must still only ask.
// (S12b: proven pattern, materiality cap, mixed payers, ambiguity.)
func TestS12b_Stress_ProvenPatternOnlyAutoLinksWhatFitsExactly(t *testing.T) {
	type spec struct {
		name        string
		setup       func(e *env)
		payDay      string
		payCents    int64
		payDesc     string
		wantNotAuto bool
	}
	exp := func(e *env, d string, cents int64, desc, cat string) { e.expense(d, d, cents, desc, cat) }
	cases := []spec{
		{"exact_fit_is_the_one_allowed_case", func(e *env) { exp(e, day(20), 2000, "NEW DINER", "dining_out") }, day(22), 1000, "VENMO PAYMENT FROM DAD", false},
		{"above_materiality_cap", func(e *env) { exp(e, day(20), 30000, "BIG DINNER", "dining_out") }, day(22), 15000, "VENMO PAYMENT FROM DAD", true},
		{"just_above_cap_101_dollars", func(e *env) { exp(e, day(20), 20200, "BIG DINNER", "dining_out") }, day(22), 10100, "VENMO PAYMENT FROM DAD", true},
		{"other_category", func(e *env) { exp(e, day(20), 2000, "HARDWARE", "home_household") }, day(22), 1000, "VENMO PAYMENT FROM DAD", true},
		{"lag_far_beyond_pattern", func(e *env) { exp(e, day(20), 2000, "NEW DINER", "dining_out") }, day(32), 1000, "VENMO PAYMENT FROM DAD", true},
		{"ratio_off", func(e *env) { exp(e, day(20), 2000, "NEW DINER", "dining_out") }, day(22), 600, "VENMO PAYMENT FROM DAD", true},
		{"ratio_whole_expense", func(e *env) { exp(e, day(20), 2000, "NEW DINER", "dining_out") }, day(22), 2000, "VENMO PAYMENT FROM DAD", true},
		{"two_equal_candidates", func(e *env) {
			exp(e, day(20), 2000, "NEW DINER A", "dining_out")
			exp(e, day(20), 2000, "NEW DINER B", "dining_out")
		}, day(22), 1000, "VENMO PAYMENT FROM DAD", true},
		{"stranger_same_numbers", func(e *env) { exp(e, day(20), 2000, "NEW DINER", "dining_out") }, day(22), 1000, "ZELLE PAYMENT FROM MIKE RAY 8812", true},
		{"expense_missing_entirely", func(e *env) {}, day(22), 1000, "VENMO PAYMENT FROM DAD", true},
		{"expense_after_payment_by_a_month", func(e *env) { exp(e, day(60), 2000, "NEW DINER", "dining_out") }, day(22), 1000, "VENMO PAYMENT FROM DAD", true},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.dad()
			e.graduate()
			c.setup(e)
			pay := e.payment(c.payDay, c.payCents, c.payDesc, "")
			d := e.process()[pay]
			for round := 0; round < 3; round++ {
				e.process() // re-running never upgrades a suggestion into a link
			}
			confirmed := map[int64]bool{}
			for _, l := range e.allLinks() {
				if l.state == links.Confirmed {
					confirmed[l.id] = true // the graduation rounds were confirmed by the user
				}
			}
			e.checkLinkInvariants(confirmed)
			var mine []linkRow
			for _, l := range e.allLinks() {
				if l.pay == pay {
					mine = append(mine, l)
				}
			}
			if c.wantNotAuto {
				if d.Kind == reimburse.KindAuto || len(mine) != 0 {
					t.Fatalf("%s must not auto-link: %+v, links %+v", c.name, d, mine)
				}
				return
			}
			if d.Kind != reimburse.KindAuto || len(mine) != 1 || mine[0].state != links.Tentative || mine[0].by != links.ByAutoPattern {
				t.Logf("the exact pattern fit was not auto-linked (allowed, it is only a permission): %+v links %+v", d.Kind, mine)
				return
			}
			if mine[0].amount > reimburse.DefaultConfig().MaterialityCents {
				t.Fatalf("auto link above the materiality cap: %+v", mine[0])
			}
		})
	}
}
