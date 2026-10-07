package cashflow

import (
	"testing"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

func d(day int) civil.Date    { return civil.Date{Y: 2026, M: 10, D: day} }
func usd(n int64) money.Cents { return money.Cents(n * 100) }

func TestS19_1_ProjectionAppliesFlowsOnTheirDays(t *testing.T) {
	r := Project(Input{Start: usd(1000), From: d(1), Days: 10, Flows: []Flow{
		Certain(d(3), -usd(200), "rent", KindBill),
		Certain(d(5), usd(500), "paycheck", KindIncome),
		Certain(d(1), -usd(999), "already in the balance", KindBill),
	}})
	if len(r.Days) != 10 || r.Days[0].Date != d(2) {
		t.Fatalf("%+v", r.Days[:2])
	}
	got := map[int]money.Cents{}
	for _, x := range r.Days {
		got[x.Date.D] = x.Expected
	}
	if got[2] != usd(1000) || got[3] != usd(800) || got[5] != usd(1300) || got[11] != usd(1300) {
		t.Fatalf("%v", got)
	}
	if r.Shortfall != nil {
		t.Fatal("no shortfall")
	}
}

func TestS19_1_ShortfallNamesDayAndCause(t *testing.T) {
	r := Project(Input{Start: usd(300), From: d(1), Days: 20, Flows: []Flow{
		Certain(d(4), -usd(40), "netflix", KindBill),
		Certain(d(9), -usd(350), "car insurance", KindBill),
		Certain(d(15), usd(1000), "paycheck", KindIncome),
	}})
	s := r.Shortfall
	if s == nil || s.Date != d(9) || s.Cause != "car insurance" || !s.Sure || s.Short != usd(90) {
		t.Fatalf("the earliest day and the cause: %+v", s)
	}
	if r.Lowest.Expected != -usd(90) || r.Lowest.Date != d(9) {
		t.Fatalf("%+v", r.Lowest)
	}
	// a buffer moves the line up
	r = Project(Input{Start: usd(300), From: d(1), Days: 20, Buffer: usd(100), Flows: []Flow{Certain(d(4), -usd(250), "dentist", KindBill)}})
	if r.Shortfall == nil || r.Shortfall.Date != d(4) || r.Shortfall.Short != usd(50) {
		t.Fatalf("%+v", r.Shortfall)
	}
}

func TestS19_1_UncertainAmountShowsARangeAndOnlyAWarning(t *testing.T) {
	r := Project(Input{Start: usd(250), From: d(1), Days: 5, Flows: []Flow{Ranged(d(3), -usd(200), 3000, "electric", KindBill)}})
	day := r.Days[2]
	if day.Expected != usd(50) || day.Low != -usd(10) || day.High != usd(110) {
		t.Fatalf("%+v", day)
	}
	if r.Shortfall == nil || r.Shortfall.Sure {
		t.Fatalf("only the low edge crosses, so it is a possibility, not a fact: %+v", r.Shortfall)
	}
}

func TestS19_1_FlowsBeyondTheWindowAreIgnoredAndOrderDoesNotMatter(t *testing.T) {
	a := Project(Input{Start: usd(100), From: d(1), Days: 3, Flows: []Flow{Certain(d(3), -usd(10), "b", KindBill), Certain(d(2), -usd(5), "a", KindBill), Certain(d(20), -usd(999), "later", KindBill)}})
	b := Project(Input{Start: usd(100), From: d(1), Days: 3, Flows: []Flow{Certain(d(2), -usd(5), "a", KindBill), Certain(d(3), -usd(10), "b", KindBill)}})
	if len(a.Days) != 3 || a.Days[2].Expected != usd(85) || a.Days[2] != b.Days[2] {
		t.Fatalf("%+v %+v", a.Days, b.Days)
	}
}

func TestS10_CashCheckAmberLine(t *testing.T) {
	in := Input{Start: usd(900), From: d(1), Days: 30, Flows: []Flow{
		Certain(d(10), -usd(400), "rent", KindBill),
		Certain(d(20), -usd(300), "visa payment", KindCardDue),
		Certain(d(25), usd(2000), "paycheck", KindIncome), // not counted: it has not arrived
	}}
	free := FreeCash(in, d(31))
	if free != usd(200) {
		t.Fatalf("free cash is what is left after the known bills and the card: %v", free)
	}
	if FreeCash(in, d(15)) != usd(500) {
		t.Fatal("only what falls due by the day counts")
	}
}
