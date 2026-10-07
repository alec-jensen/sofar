//go:build integration

package api

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"
)

func TestS19_6_ReceiptsSplitsTagsAndOrdersOverHTTP(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	exp := c.spend(acct, "2026-10-04", 10800, "TARGET #1234")

	jpg := base64.StdEncoding.EncodeToString(append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, []byte("fake")...))
	c.must("POST", "/api/v1/receipts", `{"filename":"x.jpg","content_base64":"%%%"}`, 400)
	c.must("POST", "/api/v1/receipts", fmt.Sprintf(`{"filename":"x.html","content_base64":%q}`, base64.StdEncoding.EncodeToString([]byte("<script>"))), 400)
	r := c.must("POST", "/api/v1/receipts", fmt.Sprintf(`{"filename":"t.jpg","content_base64":%q}`, jpg), 201)
	id := str(r["id"])
	r = c.must("PUT", "/api/v1/receipts/"+id, `{"merchant":"Target","date":"2026-10-04","total":10800,"items":[{"description":"Bananas","amount":900},{"description":"Light bulbs","amount":9900}]}`, 200)
	if r["match_state"] != "suggested" || r["suggested_txn_id"] != exp {
		t.Fatalf("%v", r)
	}
	got := c.must("GET", "/api/v1/receipts/"+id, "", 200)
	if len(got["candidates"].([]any)) != 1 {
		t.Fatalf("%v", got)
	}
	c.must("POST", "/api/v1/receipts/"+id+"/confirm", fmt.Sprintf(`{"txn_id":%q}`, exp), 200)
	if l := c.must("GET", "/api/v1/transactions/"+exp+"/receipts", "", 200)["items"].([]any); len(l) != 1 {
		t.Fatal("attached")
	}
	p := c.must("GET", "/api/v1/receipts/"+id+"/proposal", "", 200)
	if p["missing"] != float64(2) {
		t.Fatalf("%v", p)
	}
	ev := c.must("POST", "/api/v1/receipts/"+id+"/apply", `{"items":[{"description":"Bananas","amount":900,"category":"groceries"},{"description":"Light bulbs","amount":9900,"category":"home_household"}]}`, 200)
	if ev["event_id"] == nil {
		t.Fatal("one event")
	}
	txn := c.must("GET", "/api/v1/transactions/"+exp, "", 200)
	if parts, _ := txn["splits"].([]any); len(parts) != 2 {
		t.Fatalf("%v", txn)
	}
	c.must("POST", fmt.Sprintf("/api/v1/events/%d/undo", int64(ev["event_id"].(float64))), `{}`, 200)
	if txn = c.must("GET", "/api/v1/transactions/"+exp, "", 200); len(asList(txn["splits"])) != 0 {
		t.Fatalf("the split is one undoable event: %v", txn)
	}
	c.must("GET", "/api/v1/receipts/"+id+"/file", "", 200)
	c.must("GET", "/api/v1/receipts/not-an-id", "", 404)
	c.must("GET", "/api/v1/receipts?state=nonsense", "", 400)

	st := c.must("PUT", "/api/v1/receipts/settings", `{"retention_days":365,"ocr":{"url":"","allow_private":false}}`, 200)
	if st["retention_days"] != float64(365) {
		t.Fatalf("%v", st)
	}
	c.must("PUT", "/api/v1/receipts/settings", `{"retention_days":-5}`, 400)
	c.must("PUT", "/api/v1/receipts/settings", `{"ocr":{"url":"ftp://x"}}`, 400)
	c.must("DELETE", "/api/v1/receipts/"+id, "", 200)
	c.must("DELETE", "/api/v1/receipts/"+id, "", 404)

	// tags and a refund across a split
	c.must("PUT", "/api/v1/tags/Work", `{"kind":"reimbursable"}`, 200)
	c.must("PUT", "/api/v1/tags/x", `{"kind":"mystery"}`, 400)
	if tg := c.must("GET", "/api/v1/tags", "", 200)["tags"].([]any); len(tg) != 1 {
		t.Fatalf("%v", tg)
	}
	c.must("POST", "/api/v1/transactions/"+exp+"/split", `{"parts":[{"amount":-7560,"category_id":"groceries"},{"amount":-3240,"category_id":"home_household"}]}`, 200)
	refund := str(c.must("POST", "/api/v1/transactions", fmt.Sprintf(`{"account_id":%q,"date":"2026-10-09","amount":5000,"description":"TARGET REFUND"}`, acct), 201)["id"])
	al := c.must("POST", "/api/v1/transactions/"+refund+"/allocate-refund", fmt.Sprintf(`{"expense_id":%q}`, exp), 200)["allocations"].([]any)
	if len(al) != 2 || al[0].(map[string]any)["amount"].(float64)+al[1].(map[string]any)["amount"].(float64) != 5000 {
		t.Fatalf("%v", al)
	}
	if s := c.must("GET", "/api/v1/transactions/"+exp+"/split-suggestion", "", 200); s["suggestion"] != nil {
		t.Fatalf("an already split transaction has nothing to suggest: %v", s)
	}
	c.must("GET", "/api/v1/transactions/"+exp+"/tag-suggestions", "", 200)

	// order history
	c.must("POST", "/api/v1/orders/import", `{"content":"nope"}`, 400)
	im := c.must("POST", "/api/v1/orders/import", `{"content":"Order ID,Order Date,Title,Item Total\nA-1,2026-10-01,Paper towels,$24.99\nA-1,2026-10-01,Dish soap,$4.51\n"}`, 200)
	if im["new"] != float64(2) {
		t.Fatalf("%v", im)
	}
	ch := str(c.must("POST", "/api/v1/transactions", fmt.Sprintf(`{"account_id":%q,"date":"2026-10-03","amount":-2950,"description":"AMAZON.COM*AB12"}`, acct), 201)["id"])
	ms := c.must("POST", "/api/v1/orders/match", `{}`, 200)["matches"].([]any)
	if len(ms) != 1 || ms[0].(map[string]any)["txn_id"] != ch {
		t.Fatalf("%v", ms)
	}
	pp := c.must("GET", "/api/v1/orders/charges/"+ch+"/proposal", "", 200)
	if pp["missing"] != float64(2) {
		t.Fatalf("%v", pp)
	}
	c.must("POST", "/api/v1/orders/charges/"+ch+"/apply", `{"items":[{"description":"Paper towels","amount":2499,"category":"home_household"},{"description":"Dish soap","amount":451,"category":"groceries"}]}`, 200)
}

func asList(v any) []any { l, _ := v.([]any); return l }
