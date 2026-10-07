//go:build integration

package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestS19_3_AlertsAPI(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }

	l := c.must("GET", "/api/v1/alerts", "", 200)
	on := 0
	for _, a := range l["alerts"].([]any) {
		if a.(map[string]any)["enabled"] == true {
			on++
		}
	}
	if on != 5 || l["quiet_hours"].(map[string]any)["from"] != float64(22) {
		t.Fatalf("five push by default, quiet 22 to 8: %v", l)
	}
	c.must("PUT", "/api/v1/alerts/low_balance", `{"enabled":true,"threshold":5000,"channels":["push"],"digest":true}`, 200)
	c.must("PUT", "/api/v1/alerts/no_such", `{"enabled":true}`, 400)
	c.must("PUT", "/api/v1/alerts/quiet-hours", `{"from":23,"to":7}`, 200)
	c.must("PUT", "/api/v1/alerts/quiet-hours", `{"from":25,"to":7}`, 400)

	c.must("PUT", "/api/v1/alert-channels/phone", `{"kind":"ntfy","options":{"url":"https://ntfy.example.org","topic":"sofar","token":"supersecret"}}`, 200)
	c.must("PUT", "/api/v1/alert-channels/bad", `{"kind":"ntfy","options":{}}`, 400)
	b, _ := json.Marshal(c.must("GET", "/api/v1/alert-channels", "", 200))
	raw := string(b)
	if strings.Contains(raw, "supersecret") || !strings.Contains(raw, `"token"`) {
		t.Fatalf("the secret is reported as set and never returned: %s", raw)
	}
	c.must("DELETE", "/api/v1/alert-channels/phone", "", 200)

	if in := c.must("GET", "/api/v1/inbox", "", 200); in["unread"] != float64(0) {
		t.Fatalf("%v", in)
	}
	c.must("POST", "/api/v1/inbox/abc/read", `{}`, 400)
	c.must("POST", "/api/v1/inbox/1/snooze", `{"days":0}`, 400)
	c.must("POST", "/api/v1/inbox/1/dismiss", `{}`, 200)
	c.must("POST", "/api/v1/inbox/1/explode", `{}`, 404)

	c.must("GET", "/api/v1/insights", "", 200)
	c.must("POST", "/api/v1/insights/dismiss", `{"key":"pace:2026-10"}`, 200)
	c.must("POST", "/api/v1/insights/snooze", `{"key":"pace:2026-10","days":0}`, 400)
}
