//go:build integration

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// raw is do for responses that are files: it returns the bytes as they came.
func (c *client) raw(method, path, body string) (int, []byte, http.Header) {
	c.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "198.51.100.7:1234"
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	res := w.Result()
	b, _ := io.ReadAll(res.Body)
	checkContract(c.t, r, res.StatusCode, res.Header, b)
	return res.StatusCode, b, res.Header
}

func (c *client) stepUp() {
	c.t.Helper()
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 200)
}

func seededBudget(c *client) string {
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	return acct
}

func TestA9_6_BackupRestoreRebuildsTheSameNumbers(t *testing.T) {
	c := signedIn(t)
	seededBudget(c)
	before := c.must("GET", "/api/v1/home", "", 200)

	// a backup needs a fresh step-up, and a passphrase that is not trivial
	c.must("POST", "/api/v1/backup/download", `{"passphrase":"a long passphrase"}`, 403)
	c.stepUp()
	c.must("POST", "/api/v1/backup/download", `{"passphrase":"short"}`, 400)
	code, archive, h := c.raw("POST", "/api/v1/backup/download", `{"passphrase":"a long passphrase"}`)
	if code != 200 || !strings.Contains(h.Get("Content-Disposition"), ".sofarbak") || strings.Contains(string(archive), "GROCERY") {
		t.Fatalf("%d %s", code, h.Get("Content-Disposition"))
	}
	enc := base64.StdEncoding.EncodeToString(archive)

	// refused while the instance has data
	body, _ := json.Marshal(map[string]string{"passphrase": "a long passphrase", "data": enc})
	c.must("POST", "/api/v1/backup/restore", string(body), 409)

	// wipe asks for the phrase and a fresh step-up, then clears the owner's data
	c.must("POST", "/api/v1/wipe", `{"confirm":"wipe everything"}`, 200)
	if h := c.must("GET", "/api/v1/home", "", 200); h["has_data"] != false {
		t.Fatalf("wiped: %v", h)
	}

	// a wrong passphrase restores nothing
	bad, _ := json.Marshal(map[string]string{"passphrase": "not the passphrase", "data": enc})
	c.must("POST", "/api/v1/backup/restore", string(bad), 400)
	if h := c.must("GET", "/api/v1/home", "", 200); h["has_data"] != false {
		t.Fatal("a failed restore leaves the instance empty")
	}
	out := c.must("POST", "/api/v1/backup/restore", string(body), 200)
	if out["state_hash"] == "" {
		t.Fatal(out)
	}
	after := c.must("GET", "/api/v1/home", "", 200)
	bj, _ := json.Marshal(before)
	aj, _ := json.Marshal(after)
	if string(bj) != string(aj) {
		t.Fatalf("the budget numbers are the same after a restore:\nbefore %s\nafter  %s", bj, aj)
	}
	// the audit trail remembers all of it
	var n int
	c.srv.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action IN ('backup_downloaded','wipe_all','backup_restored')`).Scan(&n)
	if n != 3 {
		t.Fatalf("audit entries: %d", n)
	}
}

func TestS17_WipeAllRequiresConfirmAndStepUp(t *testing.T) {
	c := signedIn(t)
	seededBudget(c)
	c.must("POST", "/api/v1/wipe", `{"confirm":"wipe everything"}`, 403)
	c.stepUp()
	c.must("POST", "/api/v1/wipe", `{"confirm":"yes"}`, 400)
	c.must("POST", "/api/v1/wipe", `{}`, 400)
	if h := c.must("GET", "/api/v1/home", "", 200); h["has_data"] != true {
		t.Fatal("nothing was deleted without the phrase")
	}
	// a token can never wipe, whatever its scopes
	tok := c.mint(`["read","write"]`, "")
	if code, _ := c.bearerOpt(tok, "POST", "/api/v1/wipe", `{"confirm":"wipe everything"}`, false); code != 403 && code != 401 {
		t.Fatalf("a token wiped: %d", code)
	}
	c.must("POST", "/api/v1/wipe", `{"confirm":"wipe everything"}`, 200)
	if h := c.must("GET", "/api/v1/home", "", 200); h["has_data"] != false {
		t.Fatal("wiped")
	}
}

func TestS19_19_StepUpRequiredForExport(t *testing.T) {
	c := signedIn(t)
	seededBudget(c)
	c.must("GET", "/api/v1/export/transactions?format=csv", "", 403)
	c.must("GET", "/api/v1/tax/export/2026", "", 403)
	c.must("PUT", "/api/v1/backup/schedule", `{"enabled":false,"every":"daily","keep":3,"target":{}}`, 403)
	c.stepUp()
	c.must("GET", "/api/v1/tax/export/2026", "", 200)
	if code, _, _ := c.raw("GET", "/api/v1/export/transactions?format=csv", ""); code != 200 {
		t.Fatal(code)
	}
}

func TestS17_ExportEndpointsAndScheduledBackupToFolder(t *testing.T) {
	c := signedIn(t)
	seededBudget(c)
	c.stepUp()
	code, csv, h := c.raw("GET", "/api/v1/export/transactions?format=csv&from=2026-09-01", "")
	if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/csv") || !strings.Contains(string(csv), "GROCERY") || strings.Contains(string(csv), "2026-08-05") {
		t.Fatalf("%d %s", code, csv)
	}
	if code, b, _ := c.raw("GET", "/api/v1/export/transactions?format=ofx", ""); code != 200 || !strings.Contains(string(b), "<OFX>") {
		t.Fatalf("%d", code)
	}
	if code, b, _ := c.raw("GET", "/api/v1/export/transactions?format=json", ""); code != 200 || !strings.Contains(string(b), "sofar-export-1") {
		t.Fatalf("%d", code)
	}
	c.must("GET", "/api/v1/export/transactions?format=xls", "", 400)

	// the schedule: needs step-up, never shows a secret, and a run lands in the folder, encrypted
	dir := t.TempDir()
	sched := `{"enabled":true,"every":"daily","keep":3,"passphrase":"a long passphrase","target":{"kind":"local","path":` + jsonStr(dir) + `}}`
	v := c.must("PUT", "/api/v1/backup/schedule", sched, 200)
	if v["passphrase_set"] != true || strings.Contains(toJSON(v), "passphrase\":") && strings.Contains(toJSON(v), "a long") {
		t.Fatalf("%v", v)
	}
	var stored string
	c.srv.DB.QueryRow(`SELECT value::text FROM settings WHERE key='backup_schedule'`).Scan(&stored)
	if strings.Contains(stored, "a long passphrase") {
		t.Fatal("the passphrase is sealed at rest")
	}
	run := c.must("POST", "/api/v1/backup/run", `{}`, 200)
	if run["last_ok"] != true {
		t.Fatalf("%v", run)
	}
	files := globFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("%v", files)
	}
	tok := c.mint(`["read"]`, "")
	if code, _ := c.bearerOpt(tok, "GET", "/api/v1/export/transactions", "", false); code != 403 {
		t.Fatalf("exports are for the signed-in owner: %d", code)
	}
	c.must("PUT", "/api/v1/backup/schedule", `{"enabled":true,"every":"monthly","keep":3,"target":{"kind":"local","path":`+jsonStr(dir)+`}}`, 400)
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }
func toJSON(v any) string     { b, _ := json.Marshal(v); return string(b) }

func globFiles(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		if strings.HasSuffix(e.Name(), ".sofarbak") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestS19_5_ExportImportRoundTrip(t *testing.T) {
	c := signedIn(t)
	seededBudget(c)
	c.stepUp()
	_, csv, _ := c.raw("GET", "/api/v1/export/transactions?format=csv", "")
	acct2 := str(c.must("POST", "/api/v1/accounts", `{"name":"second","kind":"budget"}`, 201)["id"])
	mapping := `{"has_header":true,"date":"date","amount":"amount","description":"description","payee":"payee","memo":"memo","id":"id","category":"category"}`
	in, _ := json.Marshal(map[string]any{"account_id": acct2, "format": "csv", "filename": "sofar.csv", "content": string(csv), "mapping": json.RawMessage(mapping)})
	b := c.must("POST", "/api/v1/imports", string(in), 201)
	if b["summary"].(map[string]any)["add"] != float64(4) {
		t.Fatalf("%v", b["summary"])
	}
	// the wizard lists the file's labels with the owner's category of the same name
	cats := b["categories"].([]any)
	if len(cats) != 2 {
		t.Fatalf("%v", cats)
	}
	m := map[string]string{}
	for _, x := range cats {
		l := x.(map[string]any)
		if l["suggested"] == "" {
			t.Fatalf("a label with a category of the same name is suggested: %v", l)
		}
		m[l["label"].(string)] = l["suggested"].(string)
	}
	id := int(b["id"].(float64))
	apply := "/api/v1/imports/" + strconv.Itoa(id) + "/apply"
	bad, _ := json.Marshal(map[string]any{"category_map": map[string]string{"Groceries": "no_such_category"}})
	c.must("POST", apply, string(bad), 400)
	body, _ := json.Marshal(map[string]any{"category_map": m})
	c.must("POST", apply, string(body), 200)

	// the rows are in, none reviewed, and the mapped labels wait as pre-selected suggestions from the old app
	var rows, reviewed, labels int
	c.srv.DB.QueryRow(`SELECT count(*) FROM raw_transactions WHERE account_id=$1`, acct2).Scan(&rows)
	c.srv.DB.QueryRow(`SELECT count(*) FROM transaction_overlays o JOIN raw_transactions x ON x.id=o.raw_txn_id WHERE x.account_id=$1 AND (o.reviewed_at IS NOT NULL OR o.category_id IS NOT NULL)`, acct2).Scan(&reviewed)
	c.srv.DB.QueryRow(`SELECT count(*) FROM import_labels`).Scan(&labels)
	if rows != 4 || reviewed != 0 || labels != 4 {
		t.Fatalf("rows %d reviewed-or-categorized %d labels %d", rows, reviewed, labels)
	}
	tx, _ := c.srv.DB.Begin()
	if _, err := c.srv.Categorize.Refresh(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	var n int
	c.srv.DB.QueryRow(`SELECT count(*) FROM suggestions s JOIN raw_transactions x ON x.id=s.txn_id WHERE x.account_id=$1 AND s.source='import' AND s.confidence > 0.8`, acct2).Scan(&n)
	if n != 4 {
		t.Fatalf("each mapped row has an import suggestion: %d", n)
	}
	// importing the same file again adds nothing
	b2 := c.must("POST", "/api/v1/imports", string(in), 201)
	if b2["summary"].(map[string]any)["add"] != float64(0) {
		t.Fatalf("%v", b2["summary"])
	}
}

func TestA9_9_StepUpGuessesAreRateLimited(t *testing.T) {
	c := signedIn(t)
	for i := 0; i < 10; i++ {
		c.must("POST", "/api/v1/security/step-up", `{"password":"wrong wrong wrong"}`, 401)
	}
	// after ten failures from one address the eleventh is refused before the password is even checked
	c.must("POST", "/api/v1/security/step-up", `{"password":"`+pw+`"}`, 429)
}

// A passkey belongs to a domain name. Reached by an address (a trial on this machine, the demo), the passkey routes
// say so instead of failing.
func TestS19_19_PasskeysSayPlainlyWhenUnavailable(t *testing.T) {
	c := signedIn(t)
	deps := c.srv
	deps.Passkeys = nil
	c2 := &client{t: t, h: New(deps), srv: deps, cookie: c.cookie}
	c2.must("GET", "/api/v1/passkeys", "", 404)
	if code, _, _ := c2.do("POST", "/api/v1/auth/passkey/begin", `{}`); code != 404 {
		t.Fatalf("%d", code)
	}
}
