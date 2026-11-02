package simplefin_test

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

// Adversarial tests for the SimpleFIN client (S15, non-negotiables 8 and 9).

// Every request the client can make carries pending=1, exactly once, whatever
// the window, the account filter (even a hostile one), or the earlier failures.
func TestS15_Stress_EveryRequestShapeSendsPendingOnce(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	c := client(t, s, nil)
	ctx := context.Background()
	rng := rand.New(rand.NewSource(15))
	hostile := []string{"acc-1", "x&pending=0", "pending=0", "a=b&c", "%26pending%3D0", "", "snowman-" + string(rune(0x2603)), strings.Repeat("A", 4000), "acc 1", "a\r\nX-Evil: 1", "acc-1&balances-only=1"}
	for i := 0; i < 300; i++ {
		var ids []string
		for n := rng.Intn(4); n > 0; n-- {
			ids = append(ids, hostile[rng.Intn(len(hostile))])
		}
		start := base.Add(-time.Duration(rng.Intn(400)) * 24 * time.Hour)
		w := provider.Window{Start: start, End: start.Add(time.Duration(rng.Intn(100)) * 24 * time.Hour)}
		switch rng.Intn(3) {
		case 0:
			c.Transactions(ctx, w, ids)
		case 1:
			c.Balances(ctx, ids)
		default:
			c.Accounts(ctx)
		}
		switch rng.Intn(12) {
		case 0:
			s.Status = http.StatusInternalServerError
		case 1:
			s.Status = http.StatusTooManyRequests
		case 2:
			s.Status = http.StatusForbidden
		default:
			s.Status = 0
		}
	}
	reqs := s.Requests()
	if len(reqs) < 300 {
		t.Fatalf("%d requests", len(reqs))
	}
	for i, r := range reqs {
		if got := r.Query["pending"]; len(got) != 1 || got[0] != "1" {
			t.Fatalf("request %d: pending=%v (a hostile account id or an earlier failure changed it)", i, got)
		}
		if got := r.Query["version"]; len(got) != 1 || got[0] != "2" {
			t.Fatalf("request %d: version=%v", i, got)
		}
	}
}

// Even a bank that never returns pending items still gets pending=1 asked.
func TestS15_Stress_PendingAskedEvenWhenBankIgnoresIt(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	s.ServePending = false
	c := client(t, s, nil)
	b, err := c.Transactions(context.Background(), win(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := s.Requests()[0]; r.Query.Get("pending") != "1" {
		t.Fatal("pending=1 must be sent even if the bank ignores it")
	}
	for _, a := range b.Accounts {
		for _, tx := range a.Txns {
			if tx.Pending {
				t.Fatalf("the bank served no pending rows, yet %s is pending", tx.ProviderID)
			}
		}
	}
}

func rawServer(t *testing.T, body string) *simplefin.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	c, err := simplefin.New("https://u:p@"+u.Host+"/simplefin", []string{u.Hostname()}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func oneTxn(fields string) string {
	return `{"errlist":[],"accounts":[{"id":"a1","name":"Checking","conn_id":"c1","currency":"USD","balance":"100.00","available-balance":"100.00","balance-date":1700000000,"transactions":[` + fields + `]}]}`
}

// Hostile amounts: exact cents or a clean skip, never a wrong number, never a panic.
func TestS15_Stress_HostileAmountsExactOrSkipped(t *testing.T) {
	cases := []struct {
		amount string
		want   int64
		ok     bool
	}{
		{`"-12.34"`, -1234, true},
		{`-12.34`, -1234, true},
		{`"0.005"`, 1, true},
		{`"-0.005"`, -1, true},
		{`"0.004"`, 0, true},
		{`"0"`, 0, true},
		{`"-0.00"`, 0, true},
		{`" 5.10 "`, 510, true},
		{`"+5.10"`, 510, true},
		{`".5"`, 50, true},
		{`"92233720368547758.07"`, 9223372036854775807, true},
		{`"-92233720368547758.08"`, -9223372036854775808, true},
		{`"92233720368547758.08"`, 0, false},
		{`"99999999999999999999999999"`, 0, false},
		{`"1e2"`, 0, false},
		{`"1e400"`, 0, false},
		{`"NaN"`, 0, false},
		{`"Infinity"`, 0, false},
		{`"-Infinity"`, 0, false},
		{`"0x10"`, 0, false},
		{`"1,234.56"`, 0, false},
		{`"12.34.56"`, 0, false},
		{`"--5"`, 0, false},
		{`""`, 0, false},
		{`null`, 0, false},
		{`true`, 0, false},
		{`"\u0000"`, 0, false},
		{`"\u0663.\u0664\u0665"`, 0, false}, // arabic-indic digits
		{`"12.34\u0000"`, 0, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.amount, func(t *testing.T) {
			cl := rawServer(t, oneTxn(fmt.Sprintf(`{"id":"t1","posted":1700000000,"amount":%s,"description":"X"}`, c.amount)))
			b, err := cl.Transactions(context.Background(), win(), nil)
			if err != nil {
				t.Fatalf("one odd amount fails the whole pull: %v", err)
			}
			n := len(b.Accounts[0].Txns)
			if !c.ok {
				if n != 0 {
					t.Fatalf("amount %s was accepted as %d", c.amount, b.Accounts[0].Txns[0].Amount)
				}
				return
			}
			if n != 1 || int64(b.Accounts[0].Txns[0].Amount) != c.want {
				t.Fatalf("amount %s: got %+v, want %d", c.amount, b.Accounts[0].Txns, c.want)
			}
		})
	}
}

// Hostile timestamps must come out as a zero time or a sane instant, never one
// that later breaks a date column.
func TestS15_Stress_HostileTimestampsStaySane(t *testing.T) {
	for _, ts := range []string{`1e30`, `-1e30`, `9223372036854775807`, `-9223372036854775808`, `99999999999999999999`, `253402300800`, `-62135596801`, `-1`, `0`, `"NaN"`, `"abc"`, `1.7e9`, `null`, `[]`, `{}`} {
		ts := ts
		t.Run(ts, func(t *testing.T) {
			cl := rawServer(t, oneTxn(fmt.Sprintf(`{"id":"t1","posted":%s,"transacted_at":%s,"amount":"-1.00","description":"X"}`, ts, ts)))
			b, err := cl.Transactions(context.Background(), win(), nil)
			if err != nil {
				return // refusing a nonsense response is fine
			}
			for _, tx := range b.Accounts[0].Txns {
				for _, tm := range []time.Time{tx.Posted, tx.TransactedAt} {
					if !tm.IsZero() && (tm.Year() < 1990 || tm.Year() > 2200) {
						t.Fatalf("timestamp %s became %s: it will fail or corrupt a date column", ts, tm.Format(time.RFC3339))
					}
				}
			}
		})
	}
}

// Structurally odd rows: no id, odd id types, repeated ids, a huge description.
func TestS15_Stress_HostileRowShapes(t *testing.T) {
	huge := strings.Repeat("A", 3<<20)
	cases := []struct {
		name, body string
		wantRows   int // -1: refusing the whole response is acceptable
	}{
		{"no_id", `{"posted":1700000000,"amount":"-1.00","description":"X"}`, 0},
		{"empty_id", `{"id":"","posted":1700000000,"amount":"-1.00","description":"X"}`, 0},
		{"null_id", `{"id":null,"posted":1700000000,"amount":"-1.00","description":"X"}`, 0},
		{"numeric_id", `{"id":12345,"posted":1700000000,"amount":"-1.00","description":"X"}`, -1},
		{"two_good_rows_one_numeric_id", `{"id":"a","posted":1700000000,"amount":"-1.00","description":"X"},{"id":9,"amount":"-2.00"}`, -1},
		{"null_description", `{"id":"t1","posted":1700000000,"amount":"-1.00","description":null}`, 1},
		{"numeric_description", `{"id":"t1","posted":1700000000,"amount":"-1.00","description":42}`, -1},
		{"unicode_description", `{"id":"t1","posted":1700000000,"amount":"-1.00","description":"\u202e\ud83d` + `\udcb8\u0000\ud800"}`, 1},
		{"huge_description", `{"id":"t1","posted":1700000000,"amount":"-1.00","description":"` + huge + `"}`, 1},
		{"pending_string", `{"id":"t1","posted":0,"amount":"-1.00","description":"X","pending":"yes"}`, -1},
		{"extra_unknown_fields", `{"id":"t1","posted":1700000000,"amount":"-1.00","description":"X","evil":{"a":[1,2,3]},"extra":{"category":{"x":1}}}`, -1},
		{"repeated_id", `{"id":"t1","posted":1700000000,"amount":"-1.00","description":"X"},{"id":"t1","posted":1700000000,"amount":"-1.00","description":"X"}`, 2},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			cl := rawServer(t, oneTxn(c.body))
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic: %v", r)
				}
			}()
			b, err := cl.Transactions(context.Background(), win(), nil)
			if err != nil {
				if c.wantRows != -1 {
					t.Fatalf("a response with one odd row fails the whole pull: %v", err)
				}
				t.Logf("whole response refused: %v", err)
				return
			}
			if c.wantRows >= 0 && len(b.Accounts[0].Txns) != c.wantRows {
				t.Fatalf("%d rows, want %d", len(b.Accounts[0].Txns), c.wantRows)
			}
		})
	}
}

// Whole-document garbage never panics.
func TestS15_Stress_GarbageDocuments(t *testing.T) {
	for i, body := range []string{``, `null`, `[]`, `"x"`, `{`, `{"accounts":null}`, `{"accounts":[null]}`, `{"accounts":[{}]}`, `{"accounts":"x"}`, `{"accounts":[{"transactions":null}]}`,
		`{"errlist":[null]}`, `{"errlist":"x"}`, `{"errors":[1,2]}`, `{"connections":[{"conn_id":null}],"accounts":[{"id":"a","transactions":[{"id":"t","amount":"1"}]}]}`, strings.Repeat("[", 100000)} {
		body := body
		t.Run(fmt.Sprintf("doc%d", i), func(t *testing.T) {
			cl := rawServer(t, body)
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic: %v", r)
				}
			}()
			cl.Transactions(context.Background(), win(), nil)
			cl.Accounts(context.Background())
			cl.Balances(context.Background(), nil)
		})
	}
}
