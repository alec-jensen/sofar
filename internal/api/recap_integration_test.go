//go:build integration

package api

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"
)

func TestS19_8_AsOfReconstructsPastState(t *testing.T) {
	c := signedIn(t)
	ctx := context.Background()
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	month := time.Now().Format("2006-01")
	coffee := c.must("POST", "/api/v1/transactions", fmt.Sprintf(`{"account_id":%q,"date":"%s-01","amount":-4500,"description":"COFFEE"}`, acct, month), 201)
	c.must("PATCH", "/api/v1/transactions/"+str(coffee["id"]), `{"category_id":"dining_out","reviewed":true}`, 200)
	if _, err := c.srv.Recompute.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	then := c.must("GET", "/api/v1/months/"+month+"/explain", "", 200)
	want := int64(then["spend_left"].(float64))
	time.Sleep(60 * time.Millisecond)
	t1 := time.Now()
	time.Sleep(60 * time.Millisecond)

	// later: a big purchase, a recategorization, a plan override, all after t1
	big := c.must("POST", "/api/v1/transactions", fmt.Sprintf(`{"account_id":%q,"date":"%s-02","amount":-30000,"description":"TV"}`, acct, month), 201)
	c.must("PATCH", "/api/v1/transactions/"+str(big["id"]), `{"category_id":"shopping","reviewed":true}`, 200)
	c.must("PATCH", "/api/v1/transactions/"+str(coffee["id"]), `{"category_id":"groceries"}`, 200)
	if _, err := c.srv.Recompute.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	now := c.must("GET", "/api/v1/months/"+month+"/explain", "", 200)
	if int64(now["spend_left"].(float64)) == want {
		t.Fatal("the later purchase changed the number")
	}

	got := c.must("GET", "/api/v1/months/"+month+"/as-of?at="+url.QueryEscape(t1.UTC().Format(time.RFC3339Nano)), "", 200)
	st := got["then"].(map[string]any)
	if int64(st["SpendLeft"].(float64)) != want {
		t.Fatalf("as of t1 the month read %d, not %v", want, st["SpendLeft"])
	}
	ch := got["changes"].([]any)
	if len(ch) == 0 {
		t.Fatalf("the diff against now shows what changed: %v", got)
	}
	if ch0 := ch[0].(map[string]any); ch0["then"] == ch0["now"] {
		t.Fatalf("%v", ch0)
	}
	// nothing was written by looking back
	c.must("GET", "/api/v1/months/"+month+"/as-of?at=2999-01-01", "", 422)
	c.must("GET", "/api/v1/months/"+month+"/as-of?at=garbage", "", 400)
	c.must("GET", "/api/v1/months/2020-01/as-of?at="+url.QueryEscape(t1.UTC().Format(time.RFC3339Nano)), "", 422)
}

func TestS19_8_RecapMatchesSnapshot(t *testing.T) {
	c := signedIn(t)
	c.srv.Recompute.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.must("GET", "/api/v1/months/2026-09/recap", "", 404) // not computed yet
	c.must("GET", "/api/v1/home", "", 200)                  // computes
	r := c.must("GET", "/api/v1/months/2026-09/recap", "", 200)
	if r["plan"] == nil || r["spent"] != float64(11000) || r["income"] != float64(400000) {
		t.Fatalf("the recap's numbers are the month's own: %v", r)
	}
	cats := r["category_changes"].([]any)
	if len(cats) == 0 {
		t.Fatalf("groceries moved against August: %v", r)
	}
	if big := r["biggest"].([]any); len(big) == 0 {
		t.Fatal("the biggest purchases are listed")
	}
	y := c.must("GET", "/api/v1/years/2026/review", "", 200)
	if y["months"].(float64) < 2 || y["income"].(float64) < 800000 {
		t.Fatalf("%v", y)
	}
	c.must("GET", "/api/v1/years/1999/review", "", 400)
	c.must("GET", "/api/v1/years/2031/review", "", 404)
}
