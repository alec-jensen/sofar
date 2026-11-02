//go:build integration

package api

import (
	"fmt"
	"testing"
	"time"
)

func TestS19_10_SubscriptionsOverHTTP(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	c.srv.Subs.Now = c.srv.Recompute.Now
	c.srv.Budget.Now = c.srv.Recompute.Now // services copy the clock when the server is built
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])

	c.must("GET", "/api/v1/subscriptions/overview?days=0", "", 400)
	ov := c.must("GET", "/api/v1/subscriptions/overview", "", 200)
	if ov["annual_total"] != float64(0) {
		t.Fatalf("%v", ov)
	}

	c.must("POST", "/api/v1/trials", `{"name":"music","started_on":"2026-10-14","converts_on":"2026-10-10","amount":1099}`, 400)
	c.must("POST", "/api/v1/trials", `{"name":"music","started_on":"soon","converts_on":"2026-10-22","amount":1099}`, 400)
	tr := c.must("POST", "/api/v1/trials", `{"name":"music","started_on":"2026-10-14","converts_on":"2026-10-22","amount":1099}`, 201)
	if l := c.must("GET", "/api/v1/trials", "", 200)["items"].([]any); len(l) != 1 {
		t.Fatal(l)
	}
	c.must("POST", "/api/v1/trials/"+str(tr["id"])+"/state", `{"state":"cancelled"}`, 200)
	c.must("POST", "/api/v1/trials/"+str(tr["id"])+"/state", `{"state":"weird"}`, 400)
	c.must("GET", "/api/v1/trials/detect", "", 200)

	c.spend(acct, "2026-09-05", 1599, "NETFLIX.COM")
	canc := c.must("POST", "/api/v1/cancellations", `{"name":"Netflix","cancelled_on":"2026-10-01","note":"in the app"}`, 201)
	c.spend(acct, "2026-10-15", 1599, "NETFLIX.COM")
	chk := c.must("POST", "/api/v1/cancellations/check", `{}`, 200)["items"].([]any)
	if chk[0].(map[string]any)["state"] != "charged" {
		t.Fatalf("%v", chk)
	}
	c.must("POST", "/api/v1/cancellations", `{"name":"x","cancelled_on":"2999-01-01"}`, 400)
	c.must("POST", "/api/v1/cancellations/"+str(canc["id"])+"/close", `{}`, 200)

	c.must("PUT", "/api/v1/cancel-guide/Netflix", `{"url":"https://example.com/cancel","steps":"settings, membership"}`, 200)
	c.must("PUT", "/api/v1/cancel-guide/Bad", `{"url":"javascript:x"}`, 400)
	c.must("DELETE", "/api/v1/cancel-guide/netflix", "", 200)
	c.must("DELETE", "/api/v1/cancel-guide/netflix", "", 404)

	tk := c.must("POST", "/api/v1/negotiations/toolkit", `{"name":"Internet","old_amount":6000,"current_amount":7500}`, 200)
	if tk["letter"] == "" || len(tk["talking_points"].([]any)) < 5 {
		t.Fatalf("%v", tk)
	}
	c.must("POST", "/api/v1/negotiations/toolkit", `{"name":"","current_amount":0}`, 400)
	n := c.must("POST", "/api/v1/negotiations", `{"name":"Internet","old_amount":7500,"asked_amount":6000}`, 201)
	c.must("POST", "/api/v1/negotiations/"+str(n["id"])+"/close", `{"outcome":"partial","new_amount":6800}`, 200)
	if s := c.must("GET", "/api/v1/negotiations", "", 200); s["monthly_saved"] != float64(700) {
		t.Fatalf("%v", s)
	}

	g := c.must("POST", "/api/v1/goals", `{"name":"laptop","target":200000,"monthly":20000}`, 201)
	p := c.must("GET", "/api/v1/goals/"+str(g["id"])+"/projection?extra=10000&lump=30000", "", 200)
	if p["what_if_finish"] == nil || p["baseline_finish"] == nil {
		t.Fatalf("%v", p)
	}
	c.must("GET", "/api/v1/goals/"+str(g["id"])+"/projection?extra=-5", "", 400)
	c.must("GET", "/api/v1/goals/00000000-0000-0000-0000-000000000000/projection", "", 404)
	_ = fmt.Sprint
}
