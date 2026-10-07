//go:build integration

package api

import (
	"fmt"
	"net/url"
	"testing"
	"time"
)

func TestS19_4_SearchSavedAndBulkOverHTTP(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	c.srv.Search.Now = c.srv.Recompute.Now
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	var ids []any
	for i, d := range []string{"2026-10-01", "2026-10-02", "2026-10-03"} {
		ids = append(ids, c.spend(acct, d, 1000*(i+1), "COFFEE SHOP"))
	}
	c.spend(acct, "2026-10-04", 7000, "HARDWARE")

	r := c.must("GET", "/api/v1/search?q="+url.QueryEscape("coffee amount:>15"), "", 200)
	if r["count"] != float64(2) || len(r["items"].([]any)) != 2 || r["spent"] != float64(5000) {
		t.Fatalf("%v", r)
	}
	if r = c.must("GET", "/api/v1/search?q=amount:soon", "", 200); r["count"] != float64(0) || len(r["warnings"].([]any)) != 1 {
		t.Fatalf("an unreadable filter finds nothing and says so: %v", r)
	}
	c.must("GET", "/api/v1/search?limit=0", "", 400)
	c.must("GET", "/api/v1/search?cursor=zzz", "", 400)

	s := c.must("POST", "/api/v1/saved-searches", `{"name":"coffee","query":"coffee","kind":"list","on_dashboard":true}`, 201)
	c.must("POST", "/api/v1/saved-searches", `{"name":"COFFEE","query":"x"}`, 400)
	l := c.must("GET", "/api/v1/saved-searches?counts=true", "", 200)["items"].([]any)
	if len(l) != 1 || l[0].(map[string]any)["count"] != float64(3) {
		t.Fatalf("%v", l)
	}
	c.must("PUT", "/api/v1/saved-searches/"+str(s["id"]), `{"name":"coffee runs","query":"coffee","kind":"view"}`, 200)
	c.must("PUT", "/api/v1/saved-searches/00000000-0000-0000-0000-000000000000", `{"name":"x","query":"","kind":"view"}`, 404)

	// a dry run reports and writes nothing
	var before int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&before)
	d := c.must("POST", "/api/v1/transactions/bulk", `{"action":"category","query":"coffee","category":"dining_out","dry_run":true}`, 200)
	var after int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&after)
	if d["changed"] != float64(3) || before != after {
		t.Fatalf("preview: %v events %d -> %d", d, before, after)
	}
	done := c.must("POST", "/api/v1/transactions/bulk", `{"action":"category","query":"coffee","category":"dining_out"}`, 200)
	if done["changed"] != float64(3) || done["event_id"] == nil {
		t.Fatalf("%v", done)
	}
	got := c.must("GET", "/api/v1/transactions/"+str(ids[0]), "", 200)
	if got["category_id"] != "dining_out" {
		t.Fatalf("%v", got)
	}
	c.must("POST", fmt.Sprintf("/api/v1/events/%v/undo", int64(done["event_id"].(float64))), `{}`, 200)
	if got = c.must("GET", "/api/v1/transactions/"+str(ids[0]), "", 200); got["category_id"] != nil && got["category_id"] != "" {
		t.Fatalf("one undo restores all: %v", got)
	}
	c.must("POST", fmt.Sprintf("/api/v1/events/%v/undo", int64(done["event_id"].(float64))), `{}`, 409)
	c.must("POST", "/api/v1/transactions/bulk", `{"action":"teleport","query":"coffee"}`, 400)
	c.must("POST", "/api/v1/transactions/bulk", `{"action":"category","category":"nope_not_real","query":"coffee"}`, 400)
	c.must("DELETE", "/api/v1/saved-searches/"+str(s["id"]), "", 200)
}
