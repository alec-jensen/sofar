package money

import (
	"testing"

	"pgregory.net/rapid"
)

func TestS19_6_ApportionKeepsTheTotalAndTheSign(t *testing.T) {
	got := Apportion(-10001, []int64{70, 30})
	if got[0]+got[1] != -10001 || got[0] != -7001 || got[1] != -3000 {
		t.Fatalf("%v", got)
	}
	if got := Apportion(100, []int64{1, 1, 1}); got[0] != 34 || got[1] != 33 || got[2] != 33 {
		t.Fatalf("the spare cent goes to the first: %v", got)
	}
	if got := Apportion(5, []int64{0, 0}); got[0]+got[1] != 5 {
		t.Fatalf("%v", got)
	}
	if got := Apportion(7, []int64{0, 3}); got[0] != 0 || got[1] != 7 {
		t.Fatalf("a part with no weight gets nothing: %v", got)
	}
	if Apportion(10, nil) != nil {
		t.Fatal("nothing to divide among")
	}
}

func TestA9_Inv9_ApportionSumsAndNeverFlipsSign(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		total := Cents(rapid.Int64Range(-5_000_000_00, 5_000_000_00).Draw(t, "total"))
		w := rapid.SliceOfN(rapid.Int64Range(0, 10_000), 1, 12).Draw(t, "weights")
		parts := Apportion(total, w)
		var sum Cents
		for i, p := range parts {
			sum += p
			if total >= 0 && p < 0 || total <= 0 && p > 0 {
				t.Fatalf("part %d has the wrong sign: %v of %v", i, p, total)
			}
			if w[i] == 0 && p != 0 {
				allZero := true
				for _, x := range w {
					allZero = allZero && x == 0
				}
				if !allZero {
					t.Fatalf("a part with no weight got %v", p)
				}
			}
		}
		if sum != total {
			t.Fatalf("%v + ... = %v, want %v", parts, sum, total)
		}
	})
}
