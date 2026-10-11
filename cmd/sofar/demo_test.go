package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// M12.5: the demo can be looked at and signed in to, and nothing else can be changed.
func TestA9_DemoIsReadOnly(t *testing.T) {
	var reached []string
	h := readOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = append(reached, r.Method+" "+r.URL.Path) }))
	for _, c := range []struct {
		method, path string
		allowed      bool
	}{
		{"GET", "/api/v1/home", true},
		{"HEAD", "/api/v1/home", true},
		{"POST", "/api/v1/auth/login", true},
		{"POST", "/api/v1/auth/logout", true},
		{"POST", "/api/v1/transactions", false},
		{"PATCH", "/api/v1/transactions/x", false},
		{"PUT", "/api/v1/settings/notifications", false},
		{"DELETE", "/api/v1/rules/x", false},
		{"POST", "/api/v1/wipe", false},
		{"POST", "/api/v1/backup/restore", false},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, strings.NewReader("{}")))
		if c.allowed && w.Code == http.StatusForbidden || !c.allowed && w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d", c.method, c.path, w.Code)
		}
		if !c.allowed && !strings.Contains(w.Body.String(), "demo_readonly") {
			t.Errorf("%s %s says why: %s", c.method, c.path, w.Body.String())
		}
	}
	for _, r := range reached {
		if strings.Contains(r, "transactions") || strings.Contains(r, "wipe") || strings.Contains(r, "restore") {
			t.Errorf("a write reached the app: %s", r)
		}
	}
}
