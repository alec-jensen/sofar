// Package cashflow projects the owner's cash (S19.1): a balance per day for the
// next 60 to 90 days from the latest balance, with the schedules, pending
// items and card payments that are known. Projection is pure; the loader that
// gathers the flows is in service.go. Nothing here changes the budget math.
package cashflow

import (
	"sort"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Flow kinds.
const (
	KindBill    = "bill"
	KindIncome  = "income"
	KindPlan    = "payment_plan"
	KindPending = "pending"
	KindCardDue = "card_payment"
	KindOneOff  = "one_off"
	KindSandbox = "sandbox"
)

// Flow is one expected movement of cash. Amount is signed (negative leaves).
// Low and High bound it when it is uncertain (a variable bill); equal to Amount
// when it is not. Low is the worse case for the owner.
type Flow struct {
	Date      civil.Date
	Amount    money.Cents
	Low, High money.Cents
	Label     string
	Kind      string
}

// Certain builds a flow with no range.
func Certain(d civil.Date, amount money.Cents, label, kind string) Flow {
	return Flow{Date: d, Amount: amount, Low: amount, High: amount, Label: label, Kind: kind}
}

// Ranged builds a flow whose amount may vary by tolerance basis points either way.
func Ranged(d civil.Date, amount money.Cents, toleranceBP int, label, kind string) Flow {
	spread := money.Cents(int64(amount.Abs()) * int64(toleranceBP) / 10000)
	f := Flow{Date: d, Amount: amount, Label: label, Kind: kind}
	if amount < 0 {
		f.Low, f.High = amount-spread, amount+spread
	} else {
		f.Low, f.High = amount-spread, amount+spread
	}
	return f
}

// Input is everything a projection needs.
type Input struct {
	Start  money.Cents // the latest balance
	From   civil.Date  // the day the balance was true
	Days   int
	Flows  []Flow
	Buffer money.Cents // the owner's cushion; below it is a shortfall
}

// Day is one projected day, end of day.
type Day struct {
	Date     civil.Date
	Expected money.Cents
	Low      money.Cents
	High     money.Cents
}

// Shortfall names the first day the projection falls under the buffer and why.
type Shortfall struct {
	Date  civil.Date
	Short money.Cents // how far under the buffer
	Cause string      // the largest outflow on or just before that day
	Sure  bool        // true when the expected line crosses; false when only the low edge does
}

// Result is a projection.
type Result struct {
	Days      []Day
	Shortfall *Shortfall
	Lowest    Day
}

// Project walks day by day from the day after From.
func Project(in Input) Result {
	flows := append([]Flow(nil), in.Flows...)
	sort.SliceStable(flows, func(i, j int) bool { return flows[i].Date.Before(flows[j].Date) })
	var res Result
	exp, low, high := in.Start, in.Start, in.Start
	k := 0
	var recent []Flow // outflows since the balance was last healthy, for naming the cause
	for i := 1; i <= in.Days; i++ {
		d := in.From.AddDays(i)
		var today []Flow
		for k < len(flows) && !flows[k].Date.After(d) {
			f := flows[k]
			k++
			if f.Date.Before(in.From.AddDays(1)) {
				continue // already in the balance
			}
			exp += f.Amount
			low += f.Low
			high += f.High
			today = append(today, f)
		}
		day := Day{Date: d, Expected: exp, Low: low, High: high}
		res.Days = append(res.Days, day)
		if i == 1 || exp < res.Lowest.Expected {
			res.Lowest = day
		}
		for _, f := range today {
			if f.Amount < 0 {
				recent = append(recent, f)
			}
		}
		if exp >= in.Buffer {
			recent = recent[:0]
		}
		if res.Shortfall == nil && (exp < in.Buffer || low < in.Buffer) {
			sure := exp < in.Buffer
			under := in.Buffer - exp
			if !sure {
				under = in.Buffer - low
			}
			cause := "a low balance"
			var biggest money.Cents
			pool := recent
			if len(pool) == 0 {
				pool = today
			}
			for _, f := range pool {
				if f.Amount < 0 && -f.Amount > biggest {
					biggest, cause = -f.Amount, f.Label
				}
			}
			res.Shortfall = &Shortfall{Date: d, Short: under, Cause: cause, Sure: sure}
		}
	}
	return res
}

// FreeCash is the cash check's figure (S10): the start balance minus every
// known outflow up to and including a day, ignoring income that has not yet
// arrived. Card payments due count, because card spending is already in the plan.
func FreeCash(in Input, through civil.Date) money.Cents {
	free := in.Start
	for _, f := range in.Flows {
		if f.Amount < 0 && f.Date.After(in.From) && !f.Date.After(through) {
			free += f.Amount
		}
	}
	return free
}
