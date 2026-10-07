//go:build integration

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeModel answers from a script and records everything it was sent.
type fakeModel struct {
	mu      sync.Mutex
	replies []string
	got     []string
	calls   int
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.got = append(f.got, string(b))
	i := f.calls
	f.calls++
	reply := `{"answer":"nothing"}`
	if i < len(f.replies) {
		reply = f.replies[i]
	}
	f.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": reply}}}})
}

func (f *fakeModel) all() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.got, "\n")
}

func (c *client) enableAssistant(url, scope string) {
	c.t.Helper()
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	c.must("PUT", "/api/v1/assistant-settings", `{"enabled":true,"provider":"openai","endpoint":"`+url+`","model":"local-1","scope":"`+scope+`","redact":true,"allow_private":true,"external_suggester":true,"api_key":"sk-test"}`, 200)
}

func TestS19_17_OffByDefaultSendsNothing(t *testing.T) {
	c := signedIn(t)
	model := &fakeModel{}
	srv := httptest.NewServer(model)
	defer srv.Close()
	if st := c.must("GET", "/api/v1/assistant-settings", "", 200)["settings"].(map[string]any); st["enabled"] != false || st["scope"] != "aggregates" || st["redact"] != true {
		t.Fatalf("%v", st)
	}
	c.must("POST", "/api/v1/assistant/ask", `{"question":"hi"}`, 403)
	c.must("POST", "/api/v1/assistant/search", `{"text":"hi"}`, 403)
	c.must("POST", "/api/v1/assistant/rule-draft", `{"text":"hi"}`, 403)
	c.must("POST", "/api/v1/assistant/suggest-merchant", `{"description":"KROGER"}`, 403)
	if model.calls != 0 {
		t.Fatal("nothing is sent anywhere until it is turned on")
	}
	// turning it on needs a step-up, a provider and a model
	c.must("PUT", "/api/v1/assistant-settings", `{"enabled":true,"provider":"openai","endpoint":"`+srv.URL+`","model":"m","scope":"aggregates"}`, 403)
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	c.must("PUT", "/api/v1/assistant-settings", `{"enabled":true,"provider":"none","scope":"aggregates"}`, 400)
	c.must("PUT", "/api/v1/assistant-settings", `{"enabled":false,"provider":"openai","endpoint":"http://insecure.example","model":"m","scope":"aggregates"}`, 400)
	if model.calls != 0 {
		t.Fatal("configuring is not calling")
	}
	// the key is sealed and never returned
	c.enableAssistant(srv.URL, "aggregates")
	var sealed string
	c.srv.DB.QueryRow(`SELECT value::text FROM settings WHERE key='assistant'`).Scan(&sealed)
	b, _ := json.Marshal(c.must("GET", "/api/v1/assistant-settings", "", 200))
	if strings.Contains(sealed, "sk-test") || strings.Contains(string(b), "sk-test") {
		t.Fatal("the key is sealed at rest and never returned")
	}
}

func TestS19_17_AggregatesOnlyUnlessWidened(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"Chase Checking 123456789","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.spend(acct, "2026-10-02", 4500, "TORCHYS TACOS 9876543210")
	model := &fakeModel{replies: []string{
		`{"tool":"search_transactions","args":{"q":"torchys"}}`,
		`{"tool":"spending_query","args":{"metric":"spend","group_by":"category","from":"2026-08","to":"2026-10"}}`,
		`{"answer":"you spent $230 on food. see the first one.","citations":["not-a-real-id"]}`,
	}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	c.enableAssistant(srv.URL, "aggregates")
	a := c.must("POST", "/api/v1/assistant/ask", `{"question":"what did i spend on tacos at account 123456789?"}`, 200)
	if a["text"] == "" || len(a["citations"].([]any)) != 0 {
		t.Fatalf("a citation the tools never produced is dropped: %v", a)
	}
	sent := model.all()
	if strings.Contains(sent, "TORCHYS") || strings.Contains(sent, "Chase Checking") || strings.Contains(sent, "123456789") && !strings.Contains(sent, "••••6789") {
		t.Fatalf("aggregates only: no description, no account name, account numbers masked: %s", sent)
	}
	if !strings.Contains(sent, "not available") || strings.Contains(sent, "search_transactions: ") {
		t.Fatalf("the detail tool is not offered and is refused when asked for: %s", sent)
	}
	if !strings.Contains(sent, "spending_query") {
		t.Fatal("the aggregate tool is offered")
	}
	// widening the scope offers individual transactions, still redacted
	model2 := &fakeModel{replies: []string{`{"tool":"search_transactions","args":{"q":"torchys"}}`, `{"answer":"one purchase, id given","citations":[]}`}}
	srv2 := httptest.NewServer(model2)
	defer srv2.Close()
	c.enableAssistant(srv2.URL, "transactions")
	c.must("POST", "/api/v1/assistant/ask", `{"question":"find the tacos"}`, 200)
	s2 := model2.all()
	if !strings.Contains(s2, "TORCHYS TACOS") || strings.Contains(s2, "9876543210") || !strings.Contains(s2, "••••3210") {
		t.Fatalf("with transactions allowed the description is shared, with the long number masked: %s", s2)
	}
}

func TestS19_17_EveryCallAudited(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	model := &fakeModel{replies: []string{`{"tool":"glance","args":{}}`, `{"answer":"your number is on the home screen","citations":[]}`, "spending is steady this month."}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	c.enableAssistant(srv.URL, "aggregates")
	c.must("POST", "/api/v1/assistant/ask", `{"question":"what is my number"}`, 200)
	c.must("GET", "/api/v1/assistant/narrative/2026-09", "", 200)
	log := c.must("GET", "/api/v1/assistant-settings/audit", "", 200)["items"].([]any)
	kinds := map[string]int{}
	for _, e := range log {
		kinds[e.(map[string]any)["kind"].(string)]++
	}
	if kinds["prompt"] != 2 || kinds["tool"] != 1 || kinds["answer"] != 2 || kinds["settings"] < 1 {
		t.Fatalf("every prompt, every tool call, every answer: %v", kinds)
	}
	// the log is append-only
	if _, err := c.srv.DB.Exec(`DELETE FROM assistant_audit`); err == nil {
		t.Fatal("append-only")
	}
	// a token cannot read or change the assistant
	if code, _ := c.bearerOpt(c.mint(`["write"]`, ""), "PUT", "/api/v1/assistant-settings", `{}`, false); code != 403 {
		t.Fatalf("%d", code)
	}
}

func TestS18a_ExternalSuggesterSendsOnlyMerchant(t *testing.T) {
	c := signedIn(t)
	model := &fakeModel{replies: []string{"groceries"}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	c.enableAssistant(srv.URL, "aggregates")
	out := c.must("POST", "/api/v1/assistant/suggest-merchant", `{"description":"KROGER #4412 ATLANTA GA 5551234567 $54.20"}`, 200)
	if out["category_id"] != "groceries" {
		t.Fatalf("%v", out)
	}
	sent := model.all()
	for _, leak := range []string{"5551234567", "54.20", "ATLANTA", "4412"} {
		if strings.Contains(strings.ToUpper(sent), strings.ToUpper(leak)) {
			t.Fatalf("only the normalized merchant string leaves; %q went out: %s", leak, sent)
		}
	}
}

func TestS19_17_RuleDraftIsNeverApplied(t *testing.T) {
	c := signedIn(t)
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.spend(acct, "2026-10-02", 5000, "UBER TRIP")
	model := &fakeModel{replies: []string{`{"name":"uber is transport","conditions":{"field":"merchant","op":"contains","value":"uber"},"actions":{"category":"auto_transit"}}`}}
	srv := httptest.NewServer(model)
	defer srv.Close()
	c.enableAssistant(srv.URL, "aggregates")
	var before int
	c.srv.DB.QueryRow(`SELECT count(*) FROM rules`).Scan(&before)
	out := c.must("POST", "/api/v1/assistant/rule-draft", `{"text":"uber is transport"}`, 200)
	if out["applied"] != false || out["preview"].(map[string]any)["matches"] == nil {
		t.Fatalf("%v", out)
	}
	var after int
	c.srv.DB.QueryRow(`SELECT count(*) FROM rules`).Scan(&after)
	if before != after {
		t.Fatal("a draft is never saved")
	}
}

func TestS19_17_MCPReadOnlyByDefault(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	tx := c.spend(acct, "2026-10-02", 4500, "COFFEE")
	rpc := func(tok, method, params string) (int, map[string]any) {
		return c.bearer(tok, "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
	}
	c.must("GET", "/api/v1/home", "", 200) // computes the months
	reader := c.mint(`["read"]`, "")
	if code, out := rpc(reader, "initialize", `{}`); code != 200 || out["result"] == nil {
		t.Fatalf("%d %v", code, out)
	}
	_, list := rpc(reader, "tools/list", `{}`)
	var names []string
	for _, tl := range list["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if strings.Contains(strings.Join(names, ","), "categorize_transaction") || !strings.Contains(strings.Join(names, ","), "explain_number") {
		t.Fatalf("a read token is not even shown the write tool: %v", names)
	}
	_, call := rpc(reader, "tools/call", `{"name":"explain_number","arguments":{"month":"2026-10"}}`)
	if call["result"] == nil || !strings.Contains(call["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "safe_to_spend") {
		t.Fatalf("%v", call)
	}
	_, w := rpc(reader, "tools/call", `{"name":"categorize_transaction","arguments":{"id":"`+tx+`","category_id":"dining_out","confirm":true}}`)
	if w["error"] == nil {
		t.Fatalf("a read-only token cannot write: %v", w)
	}
	got := c.must("GET", "/api/v1/transactions/"+tx, "", 200)
	if got["category_id"] == "dining_out" {
		t.Fatal("it was written anyway")
	}
	// a write token still needs confirm, and the change is one undoable event
	writer := c.mint(`["write"]`, "")
	_, noConfirm := rpc(writer, "tools/call", `{"name":"categorize_transaction","arguments":{"id":"`+tx+`","category_id":"dining_out"}}`)
	if noConfirm["result"].(map[string]any)["isError"] != true {
		t.Fatalf("%v", noConfirm)
	}
	_, ok := rpc(writer, "tools/call", `{"name":"categorize_transaction","arguments":{"id":"`+tx+`","category_id":"dining_out","confirm":true}}`)
	if ok["result"].(map[string]any)["isError"] == true {
		t.Fatalf("%v", ok)
	}
	if c.must("GET", "/api/v1/transactions/"+tx, "", 200)["category_id"] != "dining_out" {
		t.Fatal("the confirmed write happened")
	}
	// a browser session is not a token
	if code, _, _ := c.do("POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != 401 {
		t.Fatalf("MCP is for tokens: %d", code)
	}
	if code, out := rpc(reader, "nope", `{}`); code != 200 || out["error"] == nil {
		t.Fatal("unknown methods are JSON-RPC errors")
	}
}
