//go:build integration

package api

import (
	"fmt"
	"testing"
	"time"
)

func TestS18a_RulesAPIFlow(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	tx := c.spend(acct, "2026-10-01", 1500, "TORCHYS TACOS #12")
	body := `{"name":"torchys","conditions":{"op":"contains","field":"merchant","value":"torchy"},"actions":{"category":"dining_out"}}`
	pre := c.must("POST", "/api/v1/rules/preview", body, 200)
	if pre["matches"] != float64(1) || pre["changes"] != float64(1) {
		t.Fatalf("%v", pre)
	}
	c.must("POST", "/api/v1/rules", `{"name":"bad","conditions":{"op":"regex","field":"merchant","value":"("},"actions":{"category":"dining_out"}}`, 400)
	r := c.must("POST", "/api/v1/rules", body, 201)
	id := str(r["id"])
	if r["layer"] != "user" || r["enabled"] != true {
		t.Fatalf("%v", r)
	}
	items := c.must("GET", "/api/v1/rules?layer=user", "", 200)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("%v", items)
	}
	d := c.must("GET", "/api/v1/debug/rules/"+tx, "", 200)
	if d["category"] != "dining_out" || len(d["steps"].([]any)) == 0 {
		t.Fatalf("the debugger shows the winner: %v", d)
	}
	c.must("POST", "/api/v1/rules/"+id+"/enabled", `{"enabled":false}`, 200)
	c.must("PATCH", "/api/v1/rules/"+id, fmt.Sprintf(`{"name":"torchys","enabled":true,"conditions":{"op":"contains","field":"merchant","value":"torchy"},"actions":{"category":"groceries"}}`), 200)
	ap := c.must("POST", "/api/v1/rules/apply-to-past", `{"name":"torchys","conditions":{"op":"contains","field":"merchant","value":"torchy"},"actions":{"category":"groceries"}}`, 200)
	if ap["changed"] != float64(1) {
		t.Fatalf("%v", ap)
	}
	c.must("POST", fmt.Sprintf("/api/v1/events/%d/undo", int64(ap["event_id"].(float64))), `{}`, 200)
	c.must("GET", "/api/v1/rules/health", "", 200)
	c.must("GET", "/api/v1/categorization/accuracy", "", 200)
	c.must("DELETE", "/api/v1/rules/"+id, "", 200)
	if items = c.must("GET", "/api/v1/rules?layer=user", "", 200)["items"].([]any); len(items) != 0 {
		t.Fatalf("archived: %v", items)
	}
}
