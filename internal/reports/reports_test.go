package reports

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alec-jensen/sofar/internal/money"
)

func TestS19_20_CSVNeutralizesFormulasAndKeepsCents(t *testing.T) {
	r := Result{Spec: Spec{Metric: "spend"}, Months: []string{"2026-09", "2026-10"},
		Rows:   []Row{{Label: "=HYPERLINK(\"http://x\")", Series: []money.Cents{1050, 7}, Total: 1057}, {Label: "groceries, food", Series: []money.Cents{0, 100}, Total: 100}},
		Totals: []money.Cents{1050, 107}, Total: 1157}
	var b bytes.Buffer
	if err := r.CSV(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.Contains(out, "\n=HYPERLINK") || !strings.Contains(out, "'=HYPERLINK") || !strings.Contains(out, "10.50") || !strings.Contains(out, `"groceries, food"`) || !strings.HasSuffix(strings.TrimSpace(out), "11.57") {
		t.Fatalf("%s", out)
	}
}

func TestS19_20_SavingsRate(t *testing.T) {
	for _, c := range []struct {
		in, out money.Cents
		want    int
	}{{400000, 300000, 25}, {400000, 500000, 0}, {0, 100, 0}} {
		if got := SavingsRate(c.in, c.out); got != c.want {
			t.Errorf("%v %v: %d", c.in, c.out, got)
		}
	}
}

func TestS19_20_DefaultDashboardHasEveryListedCard(t *testing.T) {
	want := map[string]bool{"hero": true, "per_day": true, "pot": true, "timeline": true, "review_queue": true, "insights": true, "goals": true, "emergency_fund": true, "discretionary": true, "owed": true, "net_worth": true}
	for _, c := range DefaultLayout() {
		delete(want, c.Kind)
	}
	if len(want) != 0 {
		t.Fatalf("missing %v", want)
	}
}
