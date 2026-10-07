//go:build integration

package api

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestS19_20_PlanHistoryMatchesSnapshots(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	c.srv.Reports.Now = c.srv.Recompute.Now
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.must("GET", "/api/v1/home", "", 200)

	h := c.must("GET", "/api/v1/reports/plan-history?from=2026-08&to=2026-10", "", 200)["months"].([]any)
	if len(h) < 2 {
		t.Fatalf("%v", h)
	}
	for _, m := range h {
		row := m.(map[string]any)
		snap := c.must("GET", "/api/v1/months/"+row["month"].(string)+"/explain", "", 200)
		if snap["plan"] != nil && snap["plan"] != row["plan"] {
			t.Fatalf("plan history row %v differs from the month's own plan %v", row, snap["plan"])
		}
		if row["plan"] == nil || row["spend_base"] == nil {
			t.Fatalf("%v", row)
		}
	}
	c.must("GET", "/api/v1/reports/plan-history?from=2026-10&to=2026-01", "", 400)
}

func TestS19_20_ReportsBuilderSavedAndDashboard(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	c.srv.Reports.Now = c.srv.Recompute.Now
	c.srv.Search.Now = c.srv.Recompute.Now
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	tag := c.spend(acct, "2026-10-02", 3000, "UBER TRIP")
	c.must("PATCH", "/api/v1/transactions/"+tag, `{"category_id":"auto_transit","tags":["Work"],"reviewed":true}`, 200)

	r := c.must("GET", "/api/v1/reports/run?metric=spend&group_by=category&from=2026-08&to=2026-10", "", 200)
	if r["spent"] != float64(10000+11000+3000) || len(r["months"].([]any)) != 3 {
		t.Fatalf("%v", r)
	}
	var cats int
	for _, row := range r["rows"].([]any) {
		if row.(map[string]any)["key"] == "groceries" {
			cats++
			if row.(map[string]any)["total"] != float64(21000) {
				t.Fatalf("%v", row)
			}
		}
	}
	if cats != 1 {
		t.Fatal("groceries row")
	}
	if tg := c.must("GET", "/api/v1/reports/run?metric=spend&group_by=tag&from=2026-10&to=2026-10", "", 200)["rows"].([]any); len(tg) == 0 {
		t.Fatal("by tag")
	}
	narrow := c.must("GET", "/api/v1/reports/run?metric=spend&group_by=none&from=2026-08&to=2026-10&q=tag%3Awork", "", 200)
	if narrow["total"] != float64(3000) {
		t.Fatalf("the search language narrows a report: %v", narrow)
	}
	inc := c.must("GET", "/api/v1/reports/run?metric=income&group_by=month&from=2026-08&to=2026-09", "", 200)
	if inc["total"] != float64(800000) {
		t.Fatalf("%v", inc)
	}
	c.must("GET", "/api/v1/reports/run?metric=teleport", "", 400)
	c.must("GET", "/api/v1/reports/run?from=2020-01&to=2026-10", "", 400)

	flow := c.must("GET", "/api/v1/reports/flow?from=2026-08&to=2026-09", "", 200)["months"].([]any)
	if len(flow) != 2 || flow[1].(map[string]any)["cumulative"] != float64(400000-10000+400000-11000) || flow[0].(map[string]any)["savings_rate"] != float64(97) {
		t.Fatalf("%v", flow)
	}
	sk := c.must("GET", "/api/v1/reports/sankey?from=2026-08&to=2026-09", "", 200)
	var in, out float64
	for _, l := range sk["links"].([]any) {
		m := l.(map[string]any)
		if m["target"] == "hub" {
			in += m["value"].(float64)
		} else {
			out += m["value"].(float64)
		}
	}
	if in != out || in != 800000 {
		t.Fatalf("money in equals money out, with what is left shown as left over: in %v out %v", in, out)
	}
	c.must("GET", "/api/v1/reports/pace", "", 200)

	sv := c.must("POST", "/api/v1/reports/saved", `{"name":"transport","spec":{"metric":"spend","group_by":"category","query":"category:transit"}}`, 201)
	c.must("POST", "/api/v1/reports/saved", `{"name":"TRANSPORT","spec":{}}`, 400)
	c.must("GET", "/api/v1/reports/saved/"+str(sv["id"]), "", 200)
	if l := c.must("GET", "/api/v1/reports/saved", "", 200)["items"].([]any); len(l) != 1 {
		t.Fatal(l)
	}
	if p := c.must("GET", "/api/v1/reports/presets", "", 200)["items"].([]any); len(p) < 6 {
		t.Fatal(p)
	}

	d := c.must("GET", "/api/v1/dashboard", "", 200)
	if len(d["cards"].([]any)) < 11 {
		t.Fatalf("%v", d)
	}
	c.must("PUT", "/api/v1/dashboard", `{"cards":[{"kind":"hero","enabled":true},{"kind":"report","ref":"`+str(sv["id"])+`","enabled":true}]}`, 200)
	c.must("PUT", "/api/v1/dashboard", `{"cards":[{"kind":"report","ref":"00000000-0000-0000-0000-000000000000","enabled":true}]}`, 400)
	c.must("PUT", "/api/v1/dashboard", `{"cards":[{"kind":"teleport","enabled":true}]}`, 400)
	if got := c.must("GET", "/api/v1/dashboard", "", 200)["cards"].([]any); len(got) != 2 {
		t.Fatalf("%v", got)
	}
	c.must("DELETE", "/api/v1/reports/saved/"+str(sv["id"]), "", 200)
	_ = fmt.Sprint
}

func TestS19_20_GlanceReadOnly(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.spend(acct, "2026-10-03", 4500, "COFFEE")
	var before int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&before)
	g := c.must("GET", "/api/v1/glance", "", 200)
	if g["spend_left"] != float64(400000-4500) || g["review_count"] != float64(1) || g["month"] != "2026-10" || g["per_day"] == nil {
		t.Fatalf("%v", g)
	}
	var after int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&after)
	if before != after {
		t.Fatal("reading the glance wrote an event")
	}
	// the feed is a GET and only a GET: the contract has no other method on it
	spec, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(spec)
	start := strings.Index(text, "/api/v1/glance:")
	block := text[start+len("/api/v1/glance:"):]
	if i := strings.Index(block, "  /api/"); i >= 0 {
		block = block[:i]
	}
	for _, m := range []string{"post:", "put:", "patch:", "delete:"} {
		if strings.Contains(block, "    "+m) {
			t.Fatalf("glance has a %s", m)
		}
	}
}
