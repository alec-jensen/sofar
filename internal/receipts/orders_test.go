package receipts

import (
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/alec-jensen/sofar/internal/money"
)

const amazonCSV = "\ufeffOrder ID,Order Date,Title,Category,Item Total\n" +
	"111-1,2026-10-01,\"Paper towels, 12 pack\",Household,$24.99\n" +
	"111-1,2026-10-01,Dish soap,Household,$4.50\n" +
	"111-2,2026-10-02,USB cable,Electronics,\"$1,010.00\"\n" +
	"111-2,2026-10-02,USB cable,Electronics,\"$1,010.00\"\n" +
	"111-3,10/03/2026,Free sample,Other,$0.00\n" +
	"111-4,2026-10-03,Refunded thing,Other,-$5.00\n" +
	",2026-10-03,No id,Other,$5.00\n"

func TestS19_6_ParseOrdersReadsHeadersSkipsRefundsAndKeepsDuplicates(t *testing.T) {
	lines, err := ParseOrders(strings.NewReader(amazonCSV))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 4 {
		t.Fatalf("free, refunded and id-less rows are skipped: %+v", lines)
	}
	if lines[0].Title != "Paper towels, 12 pack" || lines[0].Amount != 2499 || lines[2].Amount != 101000 {
		t.Fatalf("%+v", lines)
	}
	if lines[2].Seq != 0 || lines[3].Seq != 1 {
		t.Fatalf("two identical lines of one order are two lines, numbered so a re-import adds nothing: %+v", lines[2:])
	}
	alt, err := ParseOrders(strings.NewReader("order id,order date,product name,total owed\nA,10/03/2026,Thing,\"$3.00\"\n"))
	if err != nil || len(alt) != 1 || alt[0].Date != "2026-10-03" {
		t.Fatalf("other header names and date styles work: %+v %v", alt, err)
	}
	for _, bad := range []string{"", "a,b,c\n1,2,3\n", "order id,order date\nx,y\n"} {
		if _, err := ParseOrders(strings.NewReader(bad)); err == nil {
			t.Errorf("%q should say what is missing", bad)
		}
	}
}

func TestS19_6_SubsetSumFindsTheSmallestExactCombination(t *testing.T) {
	u := func(amts ...int64) []Line {
		var l []Line
		for _, a := range amts {
			l = append(l, Line{Amount: a})
		}
		return l
	}
	units := [][]Line{u(1000, 500), u(2500), u(700), u(800)}
	if got := subsetSums(units, 4000); len(got) != 1 || len(got[0]) != 2 {
		t.Fatalf("1500 + 2500 is the only pair: %v", got)
	}
	// 1500 + 700 = 2200, and 700 + 800 + ... other ways of the same size are ambiguous
	if got := subsetSums([][]Line{u(500), u(500), u(900)}, 500); len(got) != 2 {
		t.Fatalf("two equal orders could each be the one: %v", got)
	}
	if got := subsetSums(units, 123); len(got) != 0 {
		t.Fatal("no combination, no match")
	}
	if got := subsetSums(make([][]Line, 20), 100); got != nil {
		t.Fatal("too many to search honestly")
	}
}

func TestS19_6_ItemKeyIgnoresSizesAndNumbers(t *testing.T) {
	if a, b := ItemKey("Paper Towels, 12 pack"), ItemKey("PAPER TOWELS 8-roll"); a != "paper towels pack" && a != b {
		t.Fatalf("%q %q", a, b)
	}
	if ItemKey("12 34") != "" {
		t.Fatal("nothing left to remember")
	}
}

func TestS19_6_SniffTrustsBytesNotNames(t *testing.T) {
	for _, c := range []struct {
		b  []byte
		ok bool
	}{{[]byte("%PDF-1.7 ..."), true}, {[]byte{0xFF, 0xD8, 0xFF, 0xE0, 0}, true}, {[]byte("\x89PNG\r\n\x1a\nxxxx"), true}, {[]byte("<html><script>"), false}, {[]byte("MZ\x90\x00"), false}} {
		if _, ok := sniff(c.b); ok != c.ok {
			t.Errorf("%q: %v", c.b, ok)
		}
	}
}

func TestA9_Inv9_ReceiptPartsAlwaysSumToTheTransaction(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		total := money.Cents(-rapid.Int64Range(1, 500_000_00).Draw(t, "total"))
		n := rapid.IntRange(1, 15).Draw(t, "n")
		var items []Item
		for i := 0; i < n; i++ {
			items = append(items, Item{Description: "x", Amount: rapid.Int64Range(1, 100_000).Draw(t, "amt"), Category: rapid.SampledFrom([]string{"groceries", "home_household", "fuel", "dining_out"}).Draw(t, "cat")})
		}
		ps, err := parts(total, items)
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		seen := map[string]bool{}
		for _, p := range ps {
			sum += p.Amount
			if p.Amount >= 0 {
				t.Fatalf("a part of an expense is an outflow: %+v", p)
			}
			if seen[p.CategoryID] {
				t.Fatalf("one part per category, so nothing is counted in two buckets: %+v", ps)
			}
			seen[p.CategoryID] = true
		}
		if sum != int64(total) {
			t.Fatalf("%d vs %d", sum, total)
		}
	})
}
