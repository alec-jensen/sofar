//go:build integration

package webhooks_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/testkit"
	"github.com/alec-jensen/sofar/internal/webhooks"
)

type recv struct {
	mu   sync.Mutex
	hits []struct {
		hdr  http.Header
		body string
	}
	status int
}

func (r *recv) handler(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.hits = append(r.hits, struct {
		hdr  http.Header
		body string
	}{req.Header.Clone(), string(b)})
	st := r.status
	r.mu.Unlock()
	if st == 0 {
		st = 200
	}
	w.WriteHeader(st)
}

type env struct {
	t   *testing.T
	db  *sql.DB
	svc *webhooks.Service
	now time.Time
	rc  *recv
	srv *httptest.Server
}

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	box, _ := crypt.New(make([]byte, 32))
	e := &env{t: t, db: db, now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), rc: &recv{}}
	e.srv = httptest.NewServer(http.HandlerFunc(e.rc.handler))
	t.Cleanup(e.srv.Close)
	e.svc = webhooks.New(db, box)
	e.svc.Now = func() time.Time { return e.now }
	return e
}

func TestS19_18_WebhookSignatureVerifies(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	secret, h, err := e.svc.Create(ctx, "home server", e.srv.URL, []string{"alert.fired", "review.completed"}, true)
	if err != nil || secret == "" {
		t.Fatal(err)
	}
	var stored string
	e.db.QueryRow(`SELECT secret_sealed FROM webhooks WHERE id=$1`, h.ID).Scan(&stored)
	if stored == secret {
		t.Fatal("the secret is sealed at rest")
	}
	if n, _ := e.svc.Emit(ctx, "alert.fired", map[string]any{"alert_id": "overspend"}); n != 1 {
		t.Fatalf("subscribed: %d", n)
	}
	if n, _ := e.svc.Emit(ctx, "goal.completed", map[string]any{}); n != 0 {
		t.Fatalf("not subscribed: %d", n)
	}
	if d, err := e.svc.Deliver(ctx); err != nil || d != 1 {
		t.Fatalf("%d %v", d, err)
	}
	hit := e.rc.hits[0]
	ts, sig := hit.hdr.Get("X-Sofar-Timestamp"), hit.hdr.Get("X-Sofar-Signature")
	if !alerts.Verify(secret, ts, []byte(hit.body), sig) || hit.hdr.Get("X-Sofar-Event") != "alert.fired" {
		t.Fatalf("the receiver can verify the delivery: %v", hit.hdr)
	}
	if alerts.Verify("whsec_other", ts, []byte(hit.body), sig) {
		t.Fatal("a different secret fails")
	}
	ds, _ := e.svc.Deliveries(ctx, "", 10)
	if len(ds) != 1 || ds[0].State != "delivered" || ds[0].Attempts != 1 {
		t.Fatalf("%+v", ds)
	}
	if st, err := e.svc.Test(ctx, h.ID); err != nil || st != 200 {
		t.Fatalf("test ping: %d %v", st, err)
	}
}

func TestS19_18_RetryAndReplay(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.rc.status = 500
	_, h, _ := e.svc.Create(ctx, "flaky", e.srv.URL, []string{"alert.fired"}, true)
	e.svc.Emit(ctx, "alert.fired", map[string]any{})
	if d, _ := e.svc.Deliver(ctx); d != 0 {
		t.Fatal("a 500 is not delivered")
	}
	ds, _ := e.svc.Deliveries(ctx, h.ID, 10)
	if ds[0].State != "pending" || ds[0].Attempts != 1 || ds[0].LastStatus == nil || *ds[0].LastStatus != 500 {
		t.Fatalf("%+v", ds[0])
	}
	// not due again until the backoff has passed
	if _, _ = e.svc.Deliver(ctx); len(e.rc.hits) != 1 {
		t.Fatalf("the retry waits: %d hits", len(e.rc.hits))
	}
	e.rc.status = 200
	e.now = e.now.Add(2 * time.Minute)
	if d, _ := e.svc.Deliver(ctx); d != 1 || len(e.rc.hits) != 2 {
		t.Fatalf("after a minute it is tried again and arrives: %d", d)
	}
	// five failures in a row end as failed, and a failed one can be replayed
	e.rc.status = 503
	e.svc.Emit(ctx, "alert.fired", map[string]any{})
	for i := 0; i < webhooks.MaxAttempts+1; i++ {
		e.now = e.now.Add(13 * time.Hour)
		e.svc.Deliver(ctx)
	}
	ds, _ = e.svc.Deliveries(ctx, h.ID, 10)
	var failed int64
	for _, d := range ds {
		if d.State == "failed" {
			failed = d.ID
			if d.Attempts != webhooks.MaxAttempts {
				t.Fatalf("%+v", d)
			}
		}
	}
	if failed == 0 {
		t.Fatalf("%+v", ds)
	}
	e.rc.status = 200
	if err := e.svc.Replay(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if d, _ := e.svc.Deliver(ctx); d != 1 {
		t.Fatal("the replay arrives")
	}
	if e.svc.Replay(ctx, 99999) == nil {
		t.Fatal("not found")
	}
}

func TestS19_18_WebhookTargetsAreGuarded(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, _, err := e.svc.Create(ctx, "x", "http://example.com/hook", []string{"alert.fired"}, false); err == nil {
		t.Fatal("plain http is refused")
	}
	if _, _, err := e.svc.Create(ctx, "x", "https://example.com/hook", []string{"nonsense"}, false); err == nil {
		t.Fatal("unknown event")
	}
	// a loopback address is blocked by default, even with https scheme
	_, h, err := e.svc.Create(ctx, "local", "https://127.0.0.1:9/hook", []string{"alert.fired"}, false)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Emit(ctx, "alert.fired", map[string]any{})
	if d, _ := e.svc.Deliver(ctx); d != 0 {
		t.Fatal("netguard blocks a private address unless the owner allowed it")
	}
	ds, _ := e.svc.Deliveries(ctx, h.ID, 5)
	if len(ds) != 1 || ds[0].Attempts != 1 || ds[0].LastError == "" {
		t.Fatalf("%+v", ds)
	}
	if err = e.svc.SetEnabled(ctx, h.ID, false); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.svc.Emit(ctx, "alert.fired", nil); n != 0 {
		t.Fatal("paused webhooks get nothing")
	}
	if err = e.svc.Delete(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
}

func TestS19_18_DispatchNoticesWhatHappenedAndNeverReplaysHistory(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	acct := testkit.Account(t, e.db, "checking")
	old := testkit.RawTxn(t, e.db, acct, testkit.Raw{PostedOn: "2026-10-01", Amount: -100, Description: "OLD"})
	_, _, _ = e.svc.Create(ctx, "all", e.srv.URL, webhooks.Events, true)
	if n, err := e.svc.Dispatch(ctx); err != nil || n != 0 {
		t.Fatalf("the first run only notes where things stand: %d %v", n, err)
	}
	reg := events.NewRegistry()
	led := ledger.New(e.db, reg)
	fresh := testkit.RawTxn(t, e.db, acct, testkit.Raw{PostedOn: "2026-10-19", Amount: -500, Description: "NEW"})
	tx, _ := e.db.Begin()
	c := "groceries"
	led.Apply(ctx, tx, events.ActorUser, fresh, ledger.KindSetCategory, ledger.SetCategory{TxnID: fresh, CategoryID: &c}, "")
	led.Apply(ctx, tx, events.ActorUser, fresh, ledger.KindSetReviewed, ledger.SetReviewed{TxnID: fresh, Reviewed: true}, "")
	tx.Commit()
	e.db.Exec(`INSERT INTO alert_inbox (alert_id, key, title, severity) VALUES ('overspend','k1','over',2),('goal_behind','k2','g',0)`)
	n, err := e.svc.Dispatch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	rows, _ := e.db.Query(`SELECT event, count(*) FROM webhook_deliveries GROUP BY 1`)
	for rows.Next() {
		var ev string
		var c int
		rows.Scan(&ev, &c)
		got[ev] = c
	}
	rows.Close()
	if got["transaction.created"] != 1 || got["transaction.updated"] != 1 || got["review.completed"] != 1 || got["alert.fired"] != 2 || got["overspend.created"] != 1 || n != 6 {
		t.Fatalf("%d %v", n, got)
	}
	var body string
	e.db.QueryRow(`SELECT payload::text FROM webhook_deliveries WHERE event='transaction.created'`).Scan(&body)
	if !contains(body, fresh) || contains(body, old) || contains(body, "NEW") || contains(body, "500") {
		t.Fatalf("the new one only, by id, with no description or amount: %s", body)
	}
	if n, _ = e.svc.Dispatch(ctx); n != 0 {
		t.Fatalf("nothing twice: %d", n)
	}
}

func contains(s, sub string) bool { return len(sub) > 0 && indexOf(s, sub) >= 0 }
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
