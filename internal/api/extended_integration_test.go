//go:build integration

package api

import (
	"fmt"
	"testing"
	"time"
)

func TestS19_ExtendedSystemsOverHTTP(t *testing.T) {
	c := signedIn(t)
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	for _, f := range []*func() time.Time{&c.srv.Recompute.Now, &c.srv.Networth.Now, &c.srv.Trips.Now, &c.srv.Tax.Now, &c.srv.SoftTargets.Now, &c.srv.Pending.Now, &c.srv.Reports.Now, &c.srv.FX.Now, &c.srv.Search.Now} {
		*f = func() time.Time { return now }
	}
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.srv.DB.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1, 500000, '2026-10-19 10:00+00')`, acct)

	// currency and net worth
	if cur := c.must("GET", "/api/v1/settings/currency", "", 200); cur["home_currency"] != "USD" {
		t.Fatal(cur)
	}
	c.must("PUT", "/api/v1/settings/currency", `{"home_currency":"dollars"}`, 400)
	asset := c.must("POST", "/api/v1/assets", `{"name":"house","kind":"asset","category":"home","value":30000000,"on":"2026-09-01"}`, 201)
	c.must("POST", "/api/v1/assets", `{"name":"x","kind":"thing","value":1}`, 400)
	c.must("POST", "/api/v1/assets/"+str(asset["id"])+"/valuations", `{"value":31000000,"on":"2026-10-01"}`, 200)
	nw := c.must("GET", "/api/v1/net-worth", "", 200)
	if nw["total"] != float64(500000+31000000) || nw["assets"] != nw["total"] {
		t.Fatalf("%v", nw)
	}
	h := c.must("GET", "/api/v1/net-worth/history?from=2026-10-17&to=2026-10-20", "", 200)["points"].([]any)
	if len(h) != 4 || h[3].(map[string]any)["total"] != float64(500000+31000000) {
		t.Fatalf("%v", h)
	}
	c.must("GET", "/api/v1/net-worth/history?from=nope", "", 400)

	// holdings are shown against the balance, never added to it
	c.must("PUT", "/api/v1/accounts/"+acct+"/holdings/vti", `{"shares_e6":2000000,"market_value":500000,"cost_basis":400000}`, 200)
	p := c.must("GET", "/api/v1/accounts/"+acct+"/holdings", "", 200)
	if p["holdings_total"] != float64(500000) || p["total_gain"] != float64(100000) || p["holdings_disagree"] != false {
		t.Fatalf("%v", p)
	}
	if c.must("GET", "/api/v1/net-worth", "", 200)["total"] != nw["total"] {
		t.Fatal("holdings changed net worth")
	}
	c.must("DELETE", "/api/v1/accounts/"+acct+"/holdings/vti", "", 200)
	c.must("DELETE", "/api/v1/accounts/"+acct+"/holdings/vti", "", 404)
	c.must("DELETE", "/api/v1/assets/"+str(asset["id"]), "", 200)

	// debts
	card := c.must("POST", "/api/v1/debts", `{"name":"visa","apr_bp":2400,"minimum":9000,"balance":300000}`, 201)
	c.must("POST", "/api/v1/debts", `{"name":"store","apr_bp":1800,"minimum":4000,"balance":80000}`, 201)
	loan := c.must("POST", "/api/v1/debts", `{"name":"car","apr_bp":600,"minimum":86066,"balance":1000000,"principal":1000000,"term_months":12,"started_on":"2026-09-30"}`, 201)
	c.must("POST", "/api/v1/debts", `{"name":"","apr_bp":99999}`, 400)
	plans := c.must("GET", "/api/v1/debts/plan?extra=30000", "", 200)["plans"].([]any)
	if len(plans) != 2 || plans[0].(map[string]any)["strategy"] != "avalanche" {
		t.Fatalf("%v", plans)
	}
	c.must("GET", "/api/v1/debts/plan?strategy=chaos", "", 400)
	c.must("GET", "/api/v1/debts/plan?extra=-5", "", 400)
	sch := c.must("GET", "/api/v1/debts/"+str(loan["id"])+"/schedule", "", 200)
	if sch["payment"] != float64(86066) || len(sch["rows"].([]any)) != 12 {
		t.Fatalf("%v", sch)
	}
	c.must("GET", "/api/v1/debts/"+str(card["id"])+"/schedule", "", 400)
	c.must("PUT", "/api/v1/debts/"+str(card["id"]), `{"name":"visa","apr_bp":2200,"minimum":9000,"balance":250000}`, 200)
	c.must("POST", "/api/v1/debts/"+str(card["id"])+"/paid-off", `{}`, 200)

	// trips and travel
	tr := c.must("POST", "/api/v1/trips", `{"name":"Lisbon","destination":"Lisbon","starts_on":"2026-10-01","ends_on":"2026-10-06"}`, 201)
	c.spend(acct, "2026-10-02", 4000, "TASCA LISBOA")
	cands := c.must("GET", "/api/v1/trips/"+str(tr["id"])+"/candidates", "", 200)["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("%v", cands)
	}
	done := c.must("POST", "/api/v1/trips/"+str(tr["id"])+"/tag", `{}`, 200)
	if done["changed"] != float64(1) || done["event_id"] == nil {
		t.Fatalf("%v", done)
	}
	rep := c.must("GET", "/api/v1/trips/"+str(tr["id"])+"/report", "", 200)
	if rep["spent"] != float64(4000) {
		t.Fatalf("%v", rep)
	}
	c.must("PUT", "/api/v1/settings/travel", `{"on":true,"zone":"Europe/Lisbon","currency":"EUR"}`, 200)
	c.must("PUT", "/api/v1/settings/travel", `{"on":true,"zone":"Mars/Base"}`, 400)
	if tv := c.must("GET", "/api/v1/settings/travel", "", 200); tv["message"] == "" {
		t.Fatal(tv)
	}
	c.must("DELETE", "/api/v1/trips/"+str(tr["id"]), "", 200)

	// tax
	c.must("PUT", "/api/v1/tax", `{"enabled":true,"set_aside_bp":2500,"reminder_dates":["2026-10-25"]}`, 200)
	if tx := c.must("GET", "/api/v1/tax", "", 200); len(tx["upcoming"].([]any)) != 1 {
		t.Fatal(tx)
	}
	c.must("PUT", "/api/v1/tax", `{"set_aside_bp":99999}`, 400)
	m := c.must("POST", "/api/v1/tax/mileage", `{"date":"2026-10-03","miles_tenths":123,"purpose":"client"}`, 201)
	if l := c.must("GET", "/api/v1/tax/mileage?year=2026", "", 200); l["total_tenths"] != float64(123) {
		t.Fatal(l)
	}
	c.must("DELETE", "/api/v1/tax/mileage/"+str(m["id"]), "", 200)
	c.must("GET", "/api/v1/tax/export/2026", "", 403)
	c.stepUp()
	c.must("GET", "/api/v1/tax/export/2026", "", 200)
	c.must("GET", "/api/v1/tax/export/1900", "", 400)

	// soft targets
	st := c.must("POST", "/api/v1/soft-targets", `{"scope":"category","ref":"groceries","amount":50000}`, 201)
	c.must("POST", "/api/v1/soft-targets", `{"scope":"mood","ref":"x","amount":1}`, 400)
	l := c.must("GET", "/api/v1/soft-targets", "", 200)["items"].([]any)
	if len(l) != 1 || l[0].(map[string]any)["suggested"] == nil {
		t.Fatal(l)
	}
	c.must("GET", "/api/v1/soft-targets/suggest?scope=category&ref=groceries", "", 200)
	c.must("DELETE", "/api/v1/soft-targets/"+str(st["id"]), "", 200)

	// pending
	c.srv.DB.Exec(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, pending) VALUES ($1,'p1','2026-10-19',-2500,'GAS HOLD',true)`, acct)
	ps := c.must("GET", "/api/v1/pending", "", 200)
	if ps["out"] != float64(2500) || len(ps["items"].([]any)) != 1 {
		t.Fatalf("%v", ps)
	}
	c.must("PUT", "/api/v1/pending/settings", `{"drop_days":30}`, 200)
	c.must("PUT", "/api/v1/pending/settings", `{"drop_days":0}`, 400)
	home := c.must("GET", "/api/v1/home", "", 200)
	if home["pending_out"] != float64(2500) || home["safe_after_pending"] != float64(int64(home["spend_left"].(float64))-2500) {
		t.Fatalf("the secondary figure sits beside the hero: %v", home)
	}
	_ = fmt.Sprint
}
