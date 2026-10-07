package search

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/alec-jensen/sofar/internal/civil"
)

var today = civil.Date{Y: 2026, M: 10, D: 20}

func TestS19_4_ParsesFieldsAmountsDatesAndNegation(t *testing.T) {
	q := Parse(`kroger -category:dining amount:10..50 date:2026-10 tag:trip is:unreviewed "eating out" amount:>$1,200.50`, today)
	if len(q.Terms) != 8 {
		t.Fatalf("%+v", q.Terms)
	}
	if q.Terms[0].Field != "" || q.Terms[0].Value != "kroger" {
		t.Fatal("free text")
	}
	if !q.Terms[1].Neg || q.Terms[1].Field != "category" {
		t.Fatal("negation")
	}
	a := q.Terms[2]
	if a.Lo == nil || *a.Lo != 1000 || *a.Hi != 5000 {
		t.Fatalf("a range in dollars is cents inside: %+v", a)
	}
	d := q.Terms[3]
	if d.From == nil || d.From.String() != "2026-10-01" || d.To.String() != "2026-10-31" {
		t.Fatalf("a month is a span: %+v", d)
	}
	if q.Terms[6].Value != "eating out" {
		t.Fatalf("a quoted phrase stays whole: %+v", q.Terms[6])
	}
	if big := q.Terms[7]; *big.Lo != 120050 || !big.LoOpen {
		t.Fatalf("%+v", big)
	}
}

func TestS19_4_RelativeDatesAndBounds(t *testing.T) {
	for in, want := range map[string][2]string{
		"date:today":                  {"2026-10-20", "2026-10-20"},
		"date:yesterday":              {"2026-10-19", "2026-10-19"},
		"date:7d":                     {"2026-10-14", "2026-10-20"},
		"date:lastmonth":              {"2026-09-01", "2026-09-30"},
		"date:2026-10-05..2026-10-09": {"2026-10-05", "2026-10-09"},
		"date:2026-09..2026-10":       {"2026-09-01", "2026-10-31"},
	} {
		tm := Parse(in, today).Terms[0]
		if tm.Unparsable || tm.From.String() != want[0] || tm.To.String() != want[1] {
			t.Errorf("%s: %+v", in, tm)
		}
	}
	if tm := Parse("before:2026-10-10", today).Terms[0]; tm.From != nil || tm.To.String() != "2026-10-09" {
		t.Fatalf("before is strictly earlier: %+v", tm)
	}
	if tm := Parse("after:2026-10-10", today).Terms[0]; tm.To != nil || tm.From.String() != "2026-10-11" {
		t.Fatalf("%+v", tm)
	}
	if tm := Parse("date:>2026-10-10", today).Terms[0]; tm.From.String() != "2026-10-11" {
		t.Fatalf("%+v", tm)
	}
}

func TestS19_4_UnreadableValuesMatchNothingAndWarn(t *testing.T) {
	for _, in := range []string{"amount:abc", "amount:50..10", "date:2026-13", "date:soon", "is:cheerful", "has:wings", "amount:>"} {
		q := Parse(in, today)
		if len(q.Terms) == 0 {
			if len(q.Warnings) == 0 {
				t.Errorf("%s vanished without a word", in)
			}
			continue
		}
		if !q.Terms[0].Unparsable || len(q.Warnings) == 0 {
			t.Errorf("%s: %+v %v", in, q.Terms, q.Warnings)
		}
		clause, _, _ := q.Where(1)
		if clause != "false" {
			t.Errorf("an unreadable filter finds nothing, never everything: %q", clause)
		}
	}
	// negated, it excludes nothing
	if c, _, _ := Parse("-amount:abc", today).Where(1); c != "true" {
		t.Fatalf("%q", c)
	}
	// an unknown field is just text
	if tm := Parse("zzz:hello", today).Terms[0]; tm.Field != "" || tm.Value != "zzz:hello" {
		t.Fatalf("%+v", tm)
	}
}

func TestS19_4_InputNeverReachesTheStatementText(t *testing.T) {
	evil := []string{
		`'; DROP TABLE raw_transactions; --`,
		`" OR 1=1 --`,
		`category:'); DELETE FROM events; --`,
		`tag:x" OR "1"="1`,
		`amount:1; SELECT pg_sleep(10)`,
		`%_\`,
		"\x00\xff",
	}
	for _, e := range evil {
		clause, args, _ := Parse(e, today).Where(1)
		for _, bad := range []string{"DROP", "DELETE", "pg_sleep", "1=1", "\x00"} {
			if strings.Contains(clause, bad) {
				t.Errorf("%q leaked %q into %q", e, bad, clause)
			}
		}
		if n := strings.Count(clause, "$"); n < len(args) {
			t.Errorf("%q: %d placeholders for %d values", e, n, len(args))
		}
	}
}

func TestS19_4_LikeWildcardsAreLiteral(t *testing.T) {
	_, args, _ := Parse(`100%_off`, today).Where(1)
	if got := args[0].(string); got != `%100\%\_off%` {
		t.Fatalf("%q", got)
	}
}

func TestS19_4_StringRoundTrips(t *testing.T) {
	for _, in := range []string{`a b -c`, `category:"eating out" amount:10..50`, `"-x" -tag:trip`, `date:7d is:unreviewed`, `before:2026-10-01`} {
		q := Parse(in, today)
		again := Parse(q.String(), today)
		if !reflect.DeepEqual(q.Terms, again.Terms) {
			t.Errorf("%q -> %q: %+v vs %+v", in, q.String(), q.Terms, again.Terms)
		}
	}
}

func FuzzS19_4_QueryParser(f *testing.F) {
	for _, s := range []string{"", "kroger", `"unterminated`, `-`, `--a`, `a:`, `:b`, `amount:..`, `date:..`, `amount:>=`, `x "y z" -is:pending`, `tag:"a b"`, "\t\n", `""`, `date:99999d`, `amount:99999999999999999999`, `category:-`, `before:`, `-"x"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		q := Parse(in, today) // must not panic
		clause, args, _ := q.Where(1)
		if clause == "" {
			t.Fatal("an empty clause")
		}
		max := 0
		for i := 1; i <= len(args)+5; i++ {
			if strings.Contains(clause, fmt.Sprintf("$%d", i)) {
				max = i
			}
		}
		if max != len(args) {
			t.Fatalf("placeholders reach $%d but %d values were given: %q", max, len(args), clause)
		}
		// writing it back reads to the same terms
		if again := Parse(q.String(), today); !reflect.DeepEqual(q.Terms, again.Terms) {
			t.Fatalf("%q -> %q: %+v vs %+v", in, q.String(), q.Terms, again.Terms)
		}
		// the statement text depends on the shape of the query, never on its words
		if c2, _, _ := Parse(q.String(), today).Where(1); c2 != clause {
			t.Fatal("not stable")
		}
	})
}
