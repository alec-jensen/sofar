//go:build integration

package api

import (
	"testing"
	"time"
)

func TestS10_CanAffordNamesSourceHit(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.must("GET", "/api/v1/home/can-afford?amount=0", "", 400)
	small := c.must("GET", "/api/v1/home/can-afford?amount=5000", "", 200)
	if small["fits"] != true || small["overspend"] != float64(0) || small["source"] != nil {
		t.Fatalf("%v", small)
	}
	big := c.must("GET", "/api/v1/home/can-afford?amount=900000", "", 200)
	if big["fits"] != false || big["overspend"].(float64) <= 0 || big["source"] == nil {
		t.Fatalf("it names the source that would be hit: %v", big)
	}
}

func TestS10_CanAffordWritesNothing(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.must("GET", "/api/v1/home", "", 200)
	var ev, tx int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&ev)
	c.srv.DB.QueryRow(`SELECT count(*) FROM raw_transactions`).Scan(&tx)
	before := c.must("GET", "/api/v1/home", "", 200)["spend_left"]
	c.must("GET", "/api/v1/home/can-afford?amount=900000", "", 200)
	var ev2, tx2 int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&ev2)
	c.srv.DB.QueryRow(`SELECT count(*) FROM raw_transactions`).Scan(&tx2)
	if ev != ev2 || tx != tx2 || c.must("GET", "/api/v1/home", "", 200)["spend_left"] != before {
		t.Fatal("asking changes nothing")
	}
}
