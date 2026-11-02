//go:build integration

package api

import (
	"fmt"
	"testing"
	"time"
)

func TestS19_1_TimelineAndCardsAPI(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	c.srv.Cash.Now = c.srv.Recompute.Now // the cash service copied the clock when the server was built
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	card := str(c.must("POST", "/api/v1/accounts", `{"name":"visa","kind":"budget"}`, 201)["id"])
	c.srv.DB.Exec(`UPDATE accounts SET subtype='credit_card' WHERE id=$1`, card)
	c.srv.DB.Exec(`INSERT INTO balance_snapshots (account_id, balance) VALUES ($1, 100000)`, acct)

	c.must("GET", "/api/v1/timeline?days=3", "", 400)
	tl := c.must("GET", "/api/v1/timeline?days=30", "", 200)
	if tl["start"] != float64(100000) || len(tl["days"].([]any)) != 30 {
		t.Fatalf("%v", tl)
	}
	c.must("PUT", "/api/v1/cash/cards/"+card, `{"statement_balance":150000,"current_balance":180000,"min_due":3500,"due_date":"2026-10-20","credit_limit":500000}`, 200)
	tl = c.must("GET", "/api/v1/timeline?days=30", "", 200)
	sf, _ := tl["shortfall"].(map[string]any)
	if sf == nil || sf["date"] != "2026-10-20" || sf["cause"] != "visa payment" || sf["sure"] != true {
		t.Fatalf("the card payment pushes cash under zero, and the alert says when and why: %v", tl["shortfall"])
	}
	cards := c.must("GET", "/api/v1/cash/cards", "", 200)["items"].([]any)
	if len(cards) != 1 || cards[0].(map[string]any)["utilization_bp"] != float64(3600) {
		t.Fatalf("%v", cards)
	}
	c.must("PUT", "/api/v1/cash/cards/"+acct, `{"statement_balance":1}`, 404)
	c.must("PUT", "/api/v1/cash/cards/"+card, `{"statement_balance":-1}`, 400)
	c.must("PUT", "/api/v1/settings/cash-buffer", `{"buffer":-5}`, 400)
	c.must("PUT", "/api/v1/settings/cash-buffer", `{"buffer":20000}`, 200)
	home := c.must("GET", "/api/v1/home", "", 200)
	cc, _ := home["cash_check"].(map[string]any)
	if cc == nil || cc["amber"] != true {
		t.Fatalf("free cash after the card payment is below what the plan says is safe: %v", home)
	}
}

func TestS19_1_ScenariosAPIWritesNothing(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	c.srv.Cash.Now = c.srv.Recompute.Now // the cash service copied the clock when the server was built
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	var before, after int
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&before)
	res := c.must("POST", "/api/v1/scenarios", `{"months":6,"scenarios":[{"name":"new bill","kind":"new_bill","amount":30000,"offset":0},{"name":"laptop","kind":"big_purchase","amount":120000,"offset":2}]}`, 200)["results"].([]any)
	if len(res) != 3 || len(res[0].(map[string]any)["months"].([]any)) != 6 {
		t.Fatalf("%v", res)
	}
	c.srv.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&after)
	if before != after {
		t.Fatal("the sandbox wrote an event")
	}
	c.must("POST", "/api/v1/scenarios", `{"scenarios":[{"kind":"teleport"}]}`, 400)
	c.must("POST", "/api/v1/scenarios", fmt.Sprintf(`{"months":3,"scenarios":[{"kind":"raise","offset":7}]}`), 400)
}

func TestS19_2_HealthAPI(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	c.srv.Cash.Now = c.srv.Recompute.Now // the cash service copied the clock when the server was built
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.srv.DB.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1,100000,'2026-10-01 10:00+00'),($1,90000,'2026-10-05 10:00+00')`, acct)
	h := c.must("GET", "/api/v1/health", "", 200)
	d := h["drift"].([]any)
	if len(d) != 1 || d[0].(map[string]any)["difference"] != float64(-10000) || d[0].(map[string]any)["cause"] != "missing_transaction" {
		t.Fatalf("%v", h)
	}
	r := c.must("POST", "/api/v1/health/reconcile/"+acct, `{}`, 200)
	if r["transaction_id"] == nil {
		t.Fatalf("%v", r)
	}
	c.must("POST", "/api/v1/health/reconcile/"+acct, `{}`, 400)
}
