//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestS16_SyncChangesSinceCursor(t *testing.T) {
	c := signedIn(t)
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	first := c.must("GET", "/api/v1/sync/changes", "", 200)
	if first["full_resync"] != true {
		t.Fatalf("no cursor means a full pull: %v", first)
	}
	cur := int64(first["cursor"].(float64))
	c.must("GET", "/api/v1/sync/changes?cursor=-1", "", 400)
	none := c.must("GET", "/api/v1/sync/changes?cursor="+itoa(cur), "", 200)
	if none["full_resync"] != false || len(none["changed_transactions"].([]any)) != 0 {
		t.Fatalf("%v", none)
	}
	id := c.spend(acct, "2026-10-02", 1500, "COFFEE")
	got := c.must("GET", "/api/v1/sync/changes?cursor="+itoa(cur), "", 200)
	txns := got["changed_transactions"].([]any)
	if len(txns) != 1 || txns[0] != id || got["review_count"] != float64(1) || got["cursor"].(float64) <= float64(cur) {
		t.Fatalf("%v", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestS16_StreamAnnouncesChanges(t *testing.T) {
	c := signedIn(t)
	c.srv.StreamPoll = 20 * time.Millisecond
	h := New(c.srv)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest("GET", "/api/v1/stream", nil).WithContext(ctx)
	r.Header.Set("Origin", origin)
	r.AddCookie(c.cookie)
	r.RemoteAddr = "198.51.100.7:1234"
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.ServeHTTP(w, r); close(done) }()
	time.Sleep(100 * time.Millisecond)
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	_ = acct
	<-done
	body := w.Body.String()
	if w.Result().Header.Get("Content-Type") != "text/event-stream" || strings.Count(body, "event: changed") < 2 {
		t.Fatalf("an initial event, then one per change: %q", body)
	}
	if http.StatusOK != w.Code {
		t.Fatal(w.Code)
	}
}

func TestS16_NotificationPrefsAPI(t *testing.T) {
	c := signedIn(t)
	d := c.must("GET", "/api/v1/settings/notifications", "", 200)
	if d["reminder_hour"] != float64(19) || d["enabled"] != true {
		t.Fatalf("%v", d)
	}
	c.must("PUT", "/api/v1/settings/notifications", `{"reminder_hour":99,"quiet_from":22,"quiet_to":8,"enabled":true,"away_days":3,"alerts":true}`, 400)
	got := c.must("PUT", "/api/v1/settings/notifications", `{"reminder_hour":8,"quiet_from":22,"quiet_to":7,"enabled":false,"away_days":5,"alerts":true}`, 200)
	if got["reminder_hour"] != float64(8) || got["enabled"] != false {
		t.Fatalf("%v", got)
	}
}
