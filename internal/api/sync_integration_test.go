//go:build integration

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

func TestS17_SyncAPIFlowAndAccessURLNeverReturned(t *testing.T) {
	c := signedIn(t)
	fake := fakesimplefin.New(t)
	now := time.Now()
	fake.Accounts = []fakesimplefin.Account{{ID: "acc-1", Name: "Checking (1234)", ConnID: "c1", Currency: "USD", Balance: "100.00", BalanceDate: now.Unix(),
		Txns: []fakesimplefin.Txn{{ID: "t1", Posted: now.Add(-48 * time.Hour).Unix(), Amount: "-12.34", Description: "COFFEE SHOP"}}}}
	c.srv.Syncer.Allowed = []string{fake.Host()}
	c.srv.Syncer.HTTP = fake.Client()

	c.must("POST", "/api/v1/connections/simplefin/claim", `{"token":""}`, 400)
	c.must("POST", "/api/v1/connections/simplefin/claim", `{"token":"not-a-token-at-all"}`, 400)
	conn := c.must("POST", "/api/v1/connections/simplefin/claim", `{"token":"`+fake.SetupToken()+`"}`, 201)
	id := str(conn["id"])
	if conn["status"] != "ok" || conn["last_ok_at"] == nil || conn["needs_reclaim"] != false {
		t.Fatalf("the first sync ran at claim: %v", conn)
	}
	if code, body, _ := c.do("POST", "/api/v1/connections/simplefin/claim", `{"token":"`+fake.SetupToken()+`"}`); code != 400 || body["error"].(map[string]any)["code"] != "token_used" {
		t.Fatalf("a token is claimed once: %d %v", code, body)
	}
	list := c.must("GET", "/api/v1/connections", "", 200)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["manual_cap"] != float64(6) {
		t.Fatalf("%v", list)
	}
	txns := c.must("GET", "/api/v1/transactions", "", 200)["items"].([]any)
	if len(txns) != 1 || !strings.Contains(str(txns[0].(map[string]any)["description"]), "COFFEE") {
		t.Fatalf("synced: %v", txns)
	}

	// a manual sync, then the cooldown answers with when the next one is allowed
	first := c.must("POST", "/api/v1/sync", `{}`, 200)
	if first["next_manual_sync"] == nil {
		t.Fatalf("%v", first)
	}
	code, body, res := c.do("POST", "/api/v1/sync", `{}`)
	if code != 429 || body["error"].(map[string]any)["code"] != "cooldown" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("%d %v", code, body)
	}

	c.must("DELETE", "/api/v1/connections/"+id, "", 200)
	c.must("DELETE", "/api/v1/connections/"+id, "", 404)
	if left := c.must("GET", "/api/v1/connections", "", 200)["items"].([]any); len(left) != 0 {
		t.Fatalf("%v", left)
	}
	if got := c.must("GET", "/api/v1/transactions", "", 200)["items"].([]any); len(got) != 1 {
		t.Fatal("disconnecting keeps the history")
	}
	if code, body, _ := c.do("POST", "/api/v1/sync", `{}`); code != 409 || body["error"].(map[string]any)["code"] != "not_connected" {
		t.Fatalf("%d %v", code, body)
	}
}
