package debt

import (
	"testing"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"pgregory.net/rapid"
)

var start = civil.YearMonth{Y: 2026, M: 11}

var sample = []Debt{
	{ID: "card", Name: "visa", Balance: 300000, APRBP: 2400, Minimum: 9000},
	{ID: "store", Name: "store card", Balance: 80000, APRBP: 1800, Minimum: 4000},
	{ID: "car", Name: "car loan", Balance: 900000, APRBP: 600, Minimum: 25000},
}

func TestS19_12_AvalancheVsSnowball(t *testing.T) {
	av := Simulate(sample, Avalanche, 30000, nil, start)
	sn := Simulate(sample, Snowball, 30000, nil, start)
	if len(av.NeverPaidOff) != 0 || len(sn.NeverPaidOff) != 0 {
		t.Fatalf("%v %v", av.NeverPaidOff, sn.NeverPaidOff)
	}
	if av.TotalInterest > sn.TotalInterest {
		t.Fatalf("avalanche never costs more interest: %d vs %d", av.TotalInterest, sn.TotalInterest)
	}
	if av.Payoffs[0].ID != "store" && av.Payoffs[0].ID != "card" {
		t.Fatalf("%+v", av.Payoffs)
	}
	if sn.Payoffs[0].ID != "store" {
		t.Fatalf("snowball clears the smallest balance first: %+v", sn.Payoffs)
	}
	if av.Months != sn.Months && (av.Months > sn.Months+2 || sn.Months > av.Months+2) {
		t.Fatalf("%d %d", av.Months, sn.Months)
	}
	// paying more is sooner and cheaper
	more := Simulate(sample, Avalanche, 60000, nil, start)
	if more.Months >= av.Months || more.TotalInterest >= av.TotalInterest {
		t.Fatalf("%d/%d vs %d/%d", more.Months, more.TotalInterest, av.Months, av.TotalInterest)
	}
	// money paid is the starting balances plus the interest, to the cent
	var bal money.Cents
	for _, d := range sample {
		bal += d.Balance
	}
	if av.TotalPaid != bal+av.TotalInterest {
		t.Fatalf("paid %d, owed %d plus %d interest", av.TotalPaid, bal, av.TotalInterest)
	}
	cu := Simulate(sample, Custom, 30000, []string{"car"}, start)
	if cu.Payoffs[len(cu.Payoffs)-1].ID == "car" && len(cu.Payoffs) == 3 && cu.TotalInterest < av.TotalInterest {
		t.Fatalf("a custom order that is not the cheapest cannot beat avalanche")
	}
	if got := Compare(sample, nil, start, []money.Cents{0, 30000}, []Strategy{Avalanche, Snowball}); len(got) != 4 {
		t.Fatal("scenario comparison")
	}
}

func TestS19_12_MinimumBelowInterestNeverPaysOff(t *testing.T) {
	p := Simulate([]Debt{{ID: "x", Name: "x", Balance: 1000000, APRBP: 3600, Minimum: 1000}}, Avalanche, 0, nil, start)
	if len(p.NeverPaidOff) != 1 || p.Months != 0 {
		t.Fatalf("a minimum under the interest says so instead of looping: %+v", p)
	}
}

func TestS19_9_AmortizationSplitsInterestPrincipal(t *testing.T) {
	rows := Amortize(1000000, 600, 12, start, 0) // $10,000 at 6% for a year
	if len(rows) != 12 {
		t.Fatalf("%d", len(rows))
	}
	pay := Payment(1000000, 600, 12)
	if pay != 86066 {
		t.Fatalf("the known level payment is $860.66: %d", pay)
	}
	var in, pr money.Cents
	for _, r := range rows {
		if r.Interest+r.Principal != r.Payment {
			t.Fatalf("each payment is exactly interest plus principal: %+v", r)
		}
		in += r.Interest
		pr += r.Principal
	}
	if pr != 1000000 || rows[len(rows)-1].Balance != 0 {
		t.Fatalf("the principal paid is the loan: %d", pr)
	}
	if rows[0].Interest != 5000 || rows[0].Principal != 81066 {
		t.Fatalf("the first month is half a percent of $10,000 in interest: %+v", rows[0])
	}
	if rows[0].Interest <= rows[11].Interest {
		t.Fatal("interest falls as the balance does")
	}
	early := Amortize(1000000, 600, 12, start, 20000)
	var ein money.Cents
	for _, r := range early {
		ein += r.Interest
	}
	if len(early) >= 12 || ein >= in {
		t.Fatalf("extra principal ends it sooner and costs less: %d months, %d vs %d", len(early), ein, in)
	}
	if z := Amortize(120000, 0, 12, start, 0); z[0].Interest != 0 || z[0].Payment != 10000 {
		t.Fatalf("no interest: %+v", z[0])
	}
	if len(Amortize(0, 500, 12, start, 0)) != 0 {
		t.Fatal("nothing owed")
	}
}

func TestS19_12_PropertyPlansConserveMoney(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(t, "n")
		var ds []Debt
		var owed money.Cents
		for i := 0; i < n; i++ {
			d := Debt{ID: string(rune('a' + i)), Balance: money.Cents(rapid.Int64Range(1000, 2_000_000).Draw(t, "bal")), APRBP: rapid.IntRange(0, 3000).Draw(t, "apr"), Minimum: money.Cents(rapid.Int64Range(2_000, 60_000).Draw(t, "min"))}
			ds = append(ds, d)
			owed += d.Balance
		}
		extra := money.Cents(rapid.Int64Range(0, 100_000).Draw(t, "extra"))
		for _, st := range []Strategy{Avalanche, Snowball} {
			p := Simulate(ds, st, extra, nil, start)
			if len(p.NeverPaidOff) == 0 && p.TotalPaid != owed+p.TotalInterest {
				t.Fatalf("%s: paid %d != owed %d + interest %d", st, p.TotalPaid, owed, p.TotalInterest)
			}
			for i := 1; i < len(p.Series); i++ {
				if p.Series[i] < 0 {
					t.Fatal("balance went negative")
				}
			}
		}
	})
}
