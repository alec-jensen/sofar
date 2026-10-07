// Package debt is the payoff planner and loan amortization (S19.12, S19.9). It is pure: integer cents, no I/O,
// no floats. Interest is charged monthly at the annual rate in basis points divided by twelve, rounded to the
// nearest cent (half up), so the same inputs always give the same plan.
package debt

import (
	"math/big"
	"sort"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Strategy orders the debts that receive extra money.
type Strategy string

// Strategies.
const (
	Avalanche Strategy = "avalanche" // highest rate first
	Snowball  Strategy = "snowball"  // smallest balance first
	Custom    Strategy = "custom"    // the owner's order
)

// MaxMonths bounds a simulation: a plan that is not paid off by then never is, at those payments.
const MaxMonths = 600

// Debt is one balance being paid down.
type Debt struct {
	ID      string
	Name    string
	Balance money.Cents
	APRBP   int // annual rate in basis points
	Minimum money.Cents
}

// interest is a month's interest on a balance, rounded half up.
func interest(balance money.Cents, aprBP int) money.Cents {
	// balance * apr / 10000 / 12 = balance * apr / 120000
	n := int64(balance) * int64(aprBP)
	return money.Cents((n + 60000) / 120000)
}

// Payoff is when one debt reaches zero.
type Payoff struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Month    civil.YearMonth `json:"month"`
	Months   int             `json:"months"` // from the start
	Interest money.Cents     `json:"interest"`
}

// Plan is a simulated payoff.
type Plan struct {
	Strategy      Strategy      `json:"strategy"`
	Extra         money.Cents   `json:"extra"`
	Months        int           `json:"months"`
	TotalInterest money.Cents   `json:"total_interest"`
	TotalPaid     money.Cents   `json:"total_paid"`
	Payoffs       []Payoff      `json:"payoffs"`
	NeverPaidOff  []string      `json:"never_paid_off"` // debts whose minimum does not cover the interest, with no extra reaching them
	Series        []money.Cents `json:"balance_series"` // total balance at the end of each month
}

type live struct {
	Debt
	bal      money.Cents
	interest money.Cents
	done     bool
	doneAt   int
}

// Simulate pays every debt its minimum each month, puts all the extra on the first debt in the strategy's order,
// and rolls the minimum of a cleared debt into the extra (the usual snowball effect). Month one is start.
func Simulate(debts []Debt, strategy Strategy, extra money.Cents, order []string, start civil.YearMonth) Plan {
	p := Plan{Strategy: strategy, Extra: extra, Payoffs: []Payoff{}, NeverPaidOff: []string{}, Series: []money.Cents{}}
	var ds []*live
	for _, d := range debts {
		if d.Balance > 0 {
			ds = append(ds, &live{Debt: d, bal: d.Balance})
		}
	}
	rank := map[string]int{}
	for i, id := range order {
		rank[id] = i
	}
	pick := func() []*live {
		out := append([]*live(nil), ds...)
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i], out[j]
			switch strategy {
			case Snowball:
				if a.bal != b.bal {
					return a.bal < b.bal
				}
			case Custom:
				ra, oka := rank[a.ID]
				rb, okb := rank[b.ID]
				if oka != okb {
					return oka
				}
				if oka && ra != rb {
					return ra < rb
				}
			default:
				if a.APRBP != b.APRBP {
					return a.APRBP > b.APRBP
				}
			}
			return a.ID < b.ID
		})
		return out
	}
	rolled := money.Cents(0) // minimums freed by debts already cleared
	for m := 1; m <= MaxMonths; m++ {
		open := 0
		for _, d := range ds {
			if !d.done {
				open++
			}
		}
		if open == 0 {
			break
		}
		// interest accrues first
		for _, d := range ds {
			if d.done {
				continue
			}
			i := interest(d.bal, d.APRBP)
			d.bal += i
			d.interest += i
			p.TotalInterest += i
		}
		// minimums
		pool := extra + rolled
		for _, d := range ds {
			if d.done {
				continue
			}
			pay := money.Min(d.Minimum, d.bal)
			d.bal -= pay
			p.TotalPaid += pay
			if d.bal == 0 {
				d.done, d.doneAt = true, m
				rolled += d.Minimum
				pool += d.Minimum
			}
		}
		// the extra, in order; money left from a debt it clears goes to the next
		for _, d := range pick() {
			if d.done || pool <= 0 {
				continue
			}
			pay := money.Min(pool, d.bal)
			d.bal -= pay
			pool -= pay
			p.TotalPaid += pay
			if d.bal == 0 {
				d.done, d.doneAt = true, m
				rolled += d.Minimum
			}
		}
		var total money.Cents
		for _, d := range ds {
			total += d.bal
		}
		p.Series = append(p.Series, total)
		p.Months = m
	}
	for _, d := range ds {
		if !d.done {
			p.NeverPaidOff = append(p.NeverPaidOff, d.ID)
			continue
		}
		p.Payoffs = append(p.Payoffs, Payoff{ID: d.ID, Name: d.Name, Month: start.AddMonths(d.doneAt - 1), Months: d.doneAt, Interest: d.interest})
	}
	sort.SliceStable(p.Payoffs, func(i, j int) bool { return p.Payoffs[i].Months < p.Payoffs[j].Months })
	if len(p.NeverPaidOff) > 0 {
		p.Months = 0
	}
	return p
}

// Compare simulates the same debts under several strategies and extra amounts.
func Compare(debts []Debt, order []string, start civil.YearMonth, extras []money.Cents, strategies []Strategy) []Plan {
	var out []Plan
	for _, e := range extras {
		for _, s := range strategies {
			out = append(out, Simulate(debts, s, e, order, start))
		}
	}
	return out
}

// Row is one month of a loan's schedule.
type Row struct {
	N         int             `json:"n"`
	Month     civil.YearMonth `json:"month"`
	Payment   money.Cents     `json:"payment"`
	Interest  money.Cents     `json:"interest"`
	Principal money.Cents     `json:"principal"`
	Balance   money.Cents     `json:"balance"`
}

// Payment is the level monthly payment of a loan of principal over term months at an annual rate in basis points,
// rounded to the nearest cent, computed exactly with rationals so no float touches the money.
func Payment(principal money.Cents, aprBP, termMonths int) money.Cents {
	if termMonths <= 0 || principal <= 0 {
		return 0
	}
	if aprBP == 0 {
		return money.Cents((int64(principal) + int64(termMonths)/2) / int64(termMonths))
	}
	r := big.NewRat(int64(aprBP), 120000) // monthly rate
	one := big.NewRat(1, 1)
	pow := new(big.Rat).Set(one)
	onePlusR := new(big.Rat).Add(one, r)
	for i := 0; i < termMonths; i++ {
		pow.Mul(pow, onePlusR)
	}
	// P * r * (1+r)^n / ((1+r)^n - 1)
	num := new(big.Rat).Mul(big.NewRat(int64(principal), 1), r)
	num.Mul(num, pow)
	den := new(big.Rat).Sub(pow, one)
	q := new(big.Rat).Quo(num, den)
	// round half up
	two := big.NewRat(1, 2)
	q.Add(q, two)
	f := new(big.Int).Quo(q.Num(), q.Denom())
	return money.Cents(f.Int64())
}

// Amortize builds a loan's schedule: each payment is split into interest on the balance and principal, and the
// last payment clears whatever is left. extra is an additional principal payment every month (a loan paid early).
func Amortize(principal money.Cents, aprBP, termMonths int, start civil.YearMonth, extra money.Cents) []Row {
	rows := []Row{}
	pay := Payment(principal, aprBP, termMonths)
	bal := principal
	for n := 1; bal > 0 && n <= termMonths; n++ {
		i := interest(bal, aprBP)
		part := pay + extra - i
		if part >= bal || n == termMonths {
			part = bal
		}
		if part < 0 {
			part = 0
		}
		bal -= part
		rows = append(rows, Row{N: n, Month: start.AddMonths(n - 1), Payment: part + i, Interest: i, Principal: part, Balance: bal})
	}
	return rows
}
