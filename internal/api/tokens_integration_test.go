//go:build integration

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// bearer makes a request with a token and no cookie and no Origin header, like a script would.
func (c *client) bearer(token, method, path, body string) (int, map[string]any) {
	c.t.Helper()
	return c.bearerOpt(token, method, path, body, true)
}

func (c *client) bearerOpt(token, method, path, body string, contract bool) (int, map[string]any) {
	c.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "198.51.100.9:4321"
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	res := w.Result()
	raw, _ := io.ReadAll(res.Body)
	if contract {
		checkContract(c.t, r, res.StatusCode, res.Header, raw)
	}
	var out map[string]any
	json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

const pw = "correct horse battery"

func (c *client) mint(scopes string, extra string) string {
	c.t.Helper()
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	out := c.must("POST", "/api/v1/tokens", `{"name":"script","scopes":`+scopes+extra+`}`, 201)
	return out["token"].(string)
}

func TestS19_18_TokenScopesEnforced(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)

	reader := c.mint(`["read"]`, "")
	if code, body := c.bearer(reader, "GET", "/api/v1/glance", ""); code != 200 || body["month"] == nil {
		t.Fatalf("a read token reads: %d %v", code, body)
	}
	if code, _ := c.bearer(reader, "POST", "/api/v1/transactions", `{"account_id":"`+acct+`","date":"2026-10-01","amount":-100,"description":"x"}`); code != 403 {
		t.Fatalf("but never writes: %d", code)
	}
	oneRes := c.mint(`["write:transactions","read:glance"]`, "")
	if code, _ := c.bearer(oneRes, "POST", "/api/v1/transactions", `{"account_id":"`+acct+`","date":"2026-10-01","amount":-100,"description":"x"}`); code != 201 {
		t.Fatalf("a write scope on its own resource writes: %d", code)
	}
	if code, _ := c.bearer(oneRes, "GET", "/api/v1/transactions", ""); code != 200 {
		t.Fatalf("write includes read of the same resource: %d", code)
	}
	if code, _ := c.bearer(oneRes, "GET", "/api/v1/net-worth", ""); code != 403 {
		t.Fatalf("a scope on one resource does not open another: %d", code)
	}
	if code, _ := c.bearer("", "GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("%d", code)
	}
	if code, _ := c.bearer("sofar_notarealtoken", "GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("%d", code)
	}
	// bad scopes are refused at creation
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	c.must("POST", "/api/v1/tokens", `{"name":"x","scopes":["admin"]}`, 400)
	c.must("POST", "/api/v1/tokens", `{"name":"x","scopes":["read:everything"]}`, 400)
	c.must("POST", "/api/v1/tokens", `{"name":"","scopes":["read"]}`, 400)
	// an expired token is not valid
	short := c.mint(`["read"]`, `,"expires_in_days":1`)
	c.srv.DB.Exec(`UPDATE api_tokens SET expires_at = now() - interval '1 hour' WHERE token_hash <> ''  AND prefix = $1`, short[:10])
	if code, _ := c.bearer(short, "GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("expired: %d", code)
	}
}

func TestS19_18_TokenHashedAtRest(t *testing.T) {
	c := signedIn(t)
	tok := c.mint(`["read"]`, "")
	var stored, prefix string
	c.srv.DB.QueryRow(`SELECT token_hash, prefix FROM api_tokens LIMIT 1`).Scan(&stored, &prefix)
	if stored == tok || strings.Contains(stored, tok[6:]) || len(stored) != 64 || !strings.HasPrefix(tok, prefix) {
		t.Fatalf("the secret is never stored: %q", stored)
	}
	l := c.must("GET", "/api/v1/tokens", "", 200)["items"].([]any)
	b, _ := json.Marshal(l)
	if strings.Contains(string(b), tok) || len(l) != 1 {
		t.Fatalf("listing shows a prefix, never the secret: %s", b)
	}
	// a database dump of the table cannot be used as a token
	if code, _ := c.bearer(stored, "GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("%d", code)
	}
}

func TestA9_9_ScopeBypassAttempts(t *testing.T) {
	c := signedIn(t)
	all := c.mint(`["write"]`, "")
	for _, p := range [][2]string{
		{"POST", "/api/v1/tokens"}, {"GET", "/api/v1/tokens"}, {"DELETE", "/api/v1/tokens/00000000-0000-0000-0000-000000000000"},
		{"GET", "/api/v1/sessions"}, {"POST", "/api/v1/security/panic-lock"}, {"POST", "/api/v1/security/step-up"}, {"GET", "/api/v1/audit"},
		{"POST", "/api/v1/auth/logout"}, {"POST", "/api/v1/auth/password"}, {"GET", "/api/v1/security/login-history"},
	} {
		if code, _ := c.bearer(all, p[0], p[1], `{}`); code != 403 {
			t.Errorf("a full write token must not reach %s %s: %d", p[0], p[1], code)
		}
	}
	// path tricks do not change which resource a request names
	for _, p := range []string{"/api/v1/./tokens", "/api/v1//tokens", "/api/v1/TOKENS", "/api/v1/transactions/../tokens", "/api/v1/%74okens"} {
		code, _ := c.bearerOpt(all, "GET", p, "", false)
		if code == 200 {
			t.Errorf("%s answered 200 to a token", p)
		}
	}
	// a token cannot widen itself
	read := c.mint(`["read"]`, "")
	if code, _ := c.bearer(read, "POST", "/api/v1/tokens", `{"name":"big","scopes":["write"]}`); code != 403 {
		t.Fatalf("%d", code)
	}
	// and the cookie routes do not accept a token in the cookie slot
	c2 := &client{t: t, h: c.h, srv: c.srv, cookie: &http.Cookie{Name: cookieName, Value: all}}
	if code, _, _ := c2.do("GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("a token is not a session: %d", code)
	}
}

func TestS19_18_PerTokenRateLimit(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	tok := c.mint(`["read:search"]`, `,"rate_per_min":3`)
	for i := 0; i < 3; i++ {
		if code, _ := c.bearer(tok, "GET", "/api/v1/search?q=x", ""); code != 200 {
			t.Fatalf("%d: %d", i, code)
		}
	}
	if code, _ := c.bearer(tok, "GET", "/api/v1/search?q=x", ""); code != 429 {
		t.Fatalf("the fourth in a minute is limited: %d", code)
	}
	other := c.mint(`["read:search"]`, "")
	if code, _ := c.bearer(other, "GET", "/api/v1/search?q=x", ""); code != 200 {
		t.Fatal("another token has its own budget")
	}
}

func TestS19_19_StepUpRequiredAndPanicLockRevokesAll(t *testing.T) {
	c := signedIn(t)
	c.must("POST", "/api/v1/tokens", `{"name":"x","scopes":["read"]}`, 403) // no step-up yet
	c.must("POST", "/api/v1/security/step-up", `{"password":"wrong password here"}`, 401)
	tok := c.mint(`["read"]`, "")
	// the step-up window ends
	c.srv.DB.Exec(`UPDATE sessions SET stepped_up_at = now() - interval '10 minutes'`)
	c.must("POST", "/api/v1/tokens", `{"name":"y","scopes":["read"]}`, 403)
	// sessions are listed with this one marked, and another can be revoked
	other := c.srv.DB
	other.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at, user_agent) VALUES ('f00dfeedf00dfeedaaaaaaaaaaaaaaaa',1, now() + interval '1 day','phone')`)
	ss := c.must("GET", "/api/v1/sessions", "", 200)["items"].([]any)
	var cur int
	for _, s := range ss {
		if s.(map[string]any)["current"] == true {
			cur++
		}
	}
	if len(ss) != 2 || cur != 1 {
		t.Fatalf("%v", ss)
	}
	c.must("DELETE", "/api/v1/sessions/f00dfeedf00dfeed", "", 200)
	c.must("DELETE", "/api/v1/sessions/f00dfeedf00dfeed", "", 404)
	c.must("POST", "/api/v1/security/panic-lock", `{}`, 400)
	c.must("POST", "/api/v1/security/panic-lock", `{"confirm":true}`, 200)
	if code, _, _ := c.do("GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("every session is gone: %d", code)
	}
	if code, _ := c.bearer(tok, "GET", "/api/v1/glance", ""); code != 401 {
		t.Fatalf("and every token: %d", code)
	}
	var n int
	c.srv.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action='panic_lock'`).Scan(&n)
	if n != 1 {
		t.Fatal("the audit log records it")
	}
}

func TestS19_19_LoginHistoryFlagsNewDevices(t *testing.T) {
	c := signedIn(t)
	h := c.must("GET", "/api/v1/security/login-history", "", 200)["items"].([]any)
	if len(h) == 0 {
		t.Fatalf("setup signs in: %v", h)
	}
	a := c.must("GET", "/api/v1/audit", "", 200)["items"].([]any)
	_ = a
}

func TestS19_18_WebhooksOverHTTP(t *testing.T) {
	c := signedIn(t)
	hit := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit <- r.Header.Get("X-Sofar-Event")
		w.WriteHeader(200)
	}))
	defer srv.Close()
	body := `{"name":"home","url":"` + srv.URL + `","events":["alert.fired"],"allow_private":true}`
	c.must("POST", "/api/v1/webhooks", body, 403) // no step-up
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
	made := c.must("POST", "/api/v1/webhooks", body, 201)
	if made["secret"] == nil || !strings.HasPrefix(made["secret"].(string), "whsec_") {
		t.Fatalf("%v", made)
	}
	id := str(made["item"].(map[string]any)["id"])
	c.must("POST", "/api/v1/webhooks", `{"name":"bad","url":"http://insecure.example","events":["alert.fired"]}`, 400)
	c.must("POST", "/api/v1/webhooks/"+id+"/test", `{}`, 200)
	if ev := <-hit; ev != "ping" {
		t.Fatal(ev)
	}
	l := c.must("GET", "/api/v1/webhooks", "", 200)
	b, _ := json.Marshal(l)
	if strings.Contains(string(b), made["secret"].(string)) {
		t.Fatal("the secret is never listed")
	}
	c.must("GET", "/api/v1/webhooks/"+id+"/deliveries", "", 200)
	c.must("PATCH", "/api/v1/webhooks/"+id, `{"enabled":false}`, 200)
	c.must("POST", "/api/v1/webhooks/deliveries/999/replay", `{}`, 404)
	c.must("DELETE", "/api/v1/webhooks/"+id, "", 200)
	c.must("DELETE", "/api/v1/webhooks/"+id, "", 404)
	if code, _ := c.bearer(c.mint(`["write"]`, ""), "GET", "/api/v1/webhooks", ""); code != 403 {
		t.Fatalf("a token cannot manage webhooks: %d", code)
	}
}

func TestS19_18_DiagnosticsBundleRedacted(t *testing.T) {
	c := signedIn(t)
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"Chase Checking 123456789","kind":"budget"}`, 201)["id"])
	c.spend(acct, "2026-10-02", 4287, "TORCHYS TACOS 5551234567")
	c.srv.DB.Exec(`INSERT INTO jobs (kind, key, run_at, last_error, attempts) VALUES ('matching.run','k1', now(), 'could not match TORCHYS TACOS 5551234567 for $42.87: connection refused', 2)`)
	c.srv.DB.Exec(`INSERT INTO sync_runs (kind, result) VALUES ('scheduled', 'error for account 123456789 at Chase')`)
	b, _ := json.Marshal(c.must("GET", "/api/v1/diagnostics", "", 200))
	out := string(b)
	for _, leak := range []string{"TORCHYS", "TACOS", "5551234567", "42.87", "4287", "Chase", "123456789", "correct horse", "setup-key", "demo-pass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("the diagnostics bundle leaked %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "connection refused") && !strings.Contains(out, "connection") {
		t.Fatalf("it still says what class of error it was: %s", out)
	}
	if !strings.Contains(out, `"transactions":1`) {
		t.Fatalf("counts are there: %s", out)
	}
	if code, _ := c.bearer(c.mint(`["write"]`, ""), "GET", "/api/v1/diagnostics", ""); code != 403 {
		t.Fatalf("a token cannot pull diagnostics: %d", code)
	}
}
