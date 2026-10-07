package fx

import (
	"testing"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

func TestS19_14_ConvertRoundsHalfAwayFromZeroInIntegers(t *testing.T) {
	for _, c := range []struct {
		in   money.Cents
		rate int64
		want money.Cents
	}{{10000, 1_080_000_000, 10800}, {-10000, 1_080_000_000, -10800}, {1, 500_000_000, 1}, {-1, 500_000_000, -1}, {3, 333_333_333, 1}, {12345, 1_000_000_000, 12345}, {0, 5, 0}} {
		if got := Convert(c.in, c.rate); got != c.want {
			t.Errorf("%d at %d: %d, want %d", c.in, c.rate, got, c.want)
		}
	}
	if Convert(100_000_000_00, 1_100_000_000) != 110_000_000_00 {
		t.Fatal("large amounts do not overflow")
	}
}

func TestS19_14_CacheUsesTheLastRateOnOrBeforeTheDay(t *testing.T) {
	c := &Cache{rates: map[string][]point{"EUR>USD": {{civil.Date{Y: 2026, M: 10, D: 1}, 1_100_000_000}, {civil.Date{Y: 2026, M: 10, D: 2}, 1_120_000_000}}}}
	if r, ok := c.Lookup(civil.Date{Y: 2026, M: 10, D: 4}, "EUR", "USD"); !ok || r != 1_120_000_000 {
		t.Fatalf("a saturday uses friday's rate: %d %v", r, ok)
	}
	if _, ok := c.Lookup(civil.Date{Y: 2026, M: 9, D: 30}, "EUR", "USD"); ok {
		t.Fatal("no rate before the first one")
	}
	if r, ok := c.Lookup(civil.Date{Y: 2026, M: 10, D: 2}, "USD", "EUR"); !ok || r < 892_000_000 || r > 893_000_000 {
		t.Fatalf("the other way round is inverted: %d", r)
	}
	if r, ok := c.Lookup(civil.Date{Y: 2026, M: 10, D: 2}, "USD", "USD"); !ok || r != 1_000_000_000 {
		t.Fatal("same currency")
	}
}

func TestS19_14_FeeDetection(t *testing.T) {
	for _, d := range []string{"FOREIGN TRANSACTION FEE", "Intl Transaction Fee 2.7%", "currency conversion fee"} {
		if !IsFee(d) {
			t.Errorf("%q", d)
		}
	}
	if IsFee("ZARA PARIS") {
		t.Fatal("a purchase abroad is not a fee")
	}
}
