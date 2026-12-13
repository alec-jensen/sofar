//go:build integration

package api

import "testing"

// Every account lists its latest balance on file, whatever its kind; one with none says so with null.
func TestS19_13_AccountsListCarriesLatestBalance(t *testing.T) {
	c := signedIn(t)
	a := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	b := str(c.must("POST", "/api/v1/accounts", `{"name":"brokerage","kind":"balance_only"}`, 201)["id"])
	c.srv.DB.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1, 100, now() - interval '1 day'), ($1, 250075, now())`, a)

	got := map[string]map[string]any{}
	for _, it := range c.must("GET", "/api/v1/accounts", "", 200)["items"].([]any) {
		m := it.(map[string]any)
		got[str(m["id"])] = m
	}
	if got[a]["balance"] != float64(250075) || got[a]["balance_as_of"] == nil {
		t.Fatalf("the newest balance is listed: %v", got[a])
	}
	if got[b]["balance"] != nil || got[b]["balance_as_of"] != nil {
		t.Fatalf("no balance on file is null, not zero: %v", got[b])
	}
}
