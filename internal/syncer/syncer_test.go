//go:build integration

package syncer_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/syncer"
	"github.com/alec-jensen/sofar/internal/testkit"
	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

type env struct {
	t      *testing.T
	db     *sql.DB
	fake   *fakesimplefin.Server
	svc    *syncer.Service
	budget *provider.Budget
	now    time.Time
	notes  []string
}

var home = time.FixedZone("CDT", -5*3600)

func setup(t *testing.T) *env {
	t.Helper()
	db := testkit.DB(t)
	e := &env{t: t, db: db, fake: fakesimplefin.New(t), now: time.Date(2026, 10, 5, 12, 0, 0, 0, home)}
	box, _ := crypt.New(make([]byte, 32))
	ing := ingest.New(db, events.NewRegistry(), home)
	ing.Now = func() time.Time { return e.now }
	e.budget = provider.NewBudget(db)
	e.budget.Now = func() time.Time { return e.now }
	e.svc = syncer.New(db, ing, e.budget, box, []string{e.fake.Host()}, home)
	e.svc.HTTP = e.fake.Client()
	e.svc.Now = func() time.Time { return e.now }
	e.svc.Notify = func(_ context.Context, _, body string) { e.notes = append(e.notes, body) }
	return e
}

func (e *env) ago(days int) time.Time { return e.now.AddDate(0, 0, -days) }

func (e *env) account(txs ...fakesimplefin.Txn) {
	e.fake.Accounts = []fakesimplefin.Account{{ID: "acc-1", Name: "Checking (1234)", ConnID: "c1", Currency: "USD", Balance: "100.00", BalanceDate: e.now.Unix(), Txns: txs}}
}

func (e *env) txn(id string, daysAgo int, amount string) fakesimplefin.Txn {
	return fakesimplefin.Txn{ID: id, Posted: e.ago(daysAgo).Unix(), Amount: amount, Description: "SHOP " + id}
}

func (e *env) connect() syncer.Connection {
	c, err := e.svc.Connect(context.Background(), e.fake.SetupToken())
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) count(q string, args ...any) int {
	var n int
	e.db.QueryRow(q, args...).Scan(&n)
	return n
}

func TestS15_ScheduledTimesInHomeTZ(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 10, 5, 5, 59, 0, 0, home), "sync:2026-10-04T18"},
		{time.Date(2026, 10, 5, 6, 0, 0, 0, home), "sync:2026-10-05T06"},
		{time.Date(2026, 10, 5, 17, 59, 0, 0, home), "sync:2026-10-05T06"},
		{time.Date(2026, 10, 5, 18, 0, 0, 0, home), "sync:2026-10-05T18"},
		// the server runs in UTC: 23:30 UTC is 18:30 home time
		{time.Date(2026, 10, 5, 23, 30, 0, 0, time.UTC), "sync:2026-10-05T18"},
	} {
		if got, _ := syncer.Slot(c.at, home); got != c.want {
			t.Errorf("%v -> %s want %s", c.at, got, c.want)
		}
	}
	// after downtime only the most recent slot is listed, never a burst
	keys := syncer.Periodic().NextKeys(time.Time{}, time.Date(2026, 10, 9, 7, 0, 0, 0, home), home)
	if len(keys) != 1 || keys[0].Key != "sync:2026-10-09T06" {
		t.Fatalf("%+v", keys)
	}
}

func TestS12a_T12_EveryScheduledPullSendsPending(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"), fakesimplefin.Txn{ID: "p", Amount: "-5.00", Description: "PENDING THING", Pending: true, TransactedAt: e.ago(1).Unix()})
	c := e.connect()
	e.now = e.now.Add(12 * time.Hour)
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:test"); err != nil {
		t.Fatal(err)
	}
	reqs := e.fake.Requests()
	n := 0
	for _, r := range reqs {
		if r.Path != "/simplefin/accounts" {
			continue
		}
		n++
		if r.Query.Get("pending") != "1" || r.Query.Get("version") != "2" {
			t.Fatalf("every pull sends pending=1: %v", r.Query)
		}
	}
	if n < 2 {
		t.Fatalf("the claim sync and the scheduled sync both pulled: %d", n)
	}
	if e.count(`SELECT count(*) FROM sync_runs WHERE requested_pending`) < 2 {
		t.Fatal("each run records that pending was requested")
	}
	if e.count(`SELECT count(*) FROM raw_transactions WHERE pending`) != 1 {
		t.Fatal("the pending row was stored")
	}
}

func TestS15_ManualCooldownAndDailyCap(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	e.connect()
	ctx := context.Background()
	if _, st, err := e.svc.Manual(ctx); err != nil || st.UsedToday != 1 || st.Allowed {
		t.Fatalf("the first manual sync works and starts the cooldown: %+v %v", st, err)
	}
	_, st, err := e.svc.Manual(ctx)
	if !errors.Is(err, syncer.ErrCooldown) || !st.NextAllowed.Equal(e.now.Add(time.Hour)) {
		t.Fatalf("the response says when the next one is allowed: %+v %v", st, err)
	}
	for i := 2; i <= 6; i++ {
		e.now = e.now.Add(61 * time.Minute)
		if _, _, err := e.svc.Manual(ctx); err != nil {
			t.Fatalf("manual #%d: %v", i, err)
		}
	}
	e.now = e.now.Add(61 * time.Minute)
	if _, st, err := e.svc.Manual(ctx); !errors.Is(err, syncer.ErrDailyCap) || st.NextAllowed.IsZero() {
		t.Fatalf("about six a day: %+v %v", st, err)
	}
	e.now = e.now.Add(24 * time.Hour)
	if _, _, err := e.svc.Manual(ctx); err != nil {
		t.Fatalf("a day later it is allowed again: %v", err)
	}
}

func TestS15_GapRecoveryOverlapsSevenDays(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"), e.txn("b", 20, "-5.00"))
	c := e.connect()
	last := e.ago(70)
	e.db.Exec(`UPDATE connections SET last_ok_at=$2 WHERE id=$1`, c.ID, last)
	e.fake.Reset()
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:x"); err != nil {
		t.Fatal(err)
	}
	var minStart, maxEnd int64 = 1 << 60, 0
	chunks := 0
	for _, r := range e.fake.Requests() {
		if r.Query.Get("start-date") == "" {
			continue
		}
		var s, en int64
		fmt.Sscan(r.Query.Get("start-date"), &s)
		fmt.Sscan(r.Query.Get("end-date"), &en)
		if en-s > 45*86400 {
			t.Fatalf("a chunk is never larger than the window size: %d days", (en-s)/86400)
		}
		chunks++
		minStart, maxEnd = min(minStart, s), max(maxEnd, en)
	}
	want := last.AddDate(0, 0, -7).Unix()
	if minStart > want+60 || minStart < want-86400 || chunks < 2 {
		t.Fatalf("recovery reaches back to the last success minus seven days in chunks: start %d want %d chunks %d", minStart, want, chunks)
	}
}

func TestS15_GapLargerThanTheBridgeReturnsIsMarked(t *testing.T) {
	e := setup(t)
	// the bridge only has the last 45 days; we last synced 70 days ago
	e.account(e.txn("recent", 10, "-10.00"), e.txn("edge", 40, "-5.00"))
	c := e.connect()
	e.db.Exec(`UPDATE connections SET last_ok_at=$2 WHERE id=$1`, c.ID, e.ago(70))
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:x"); err != nil {
		t.Fatal(err)
	}
	var from, to sql.NullString
	e.db.QueryRow(`SELECT gap_from::text, gap_to::text FROM account_coverage`).Scan(&from, &to)
	if !from.Valid || !to.Valid {
		t.Fatalf("a gap the bridge cannot fill is marked as a data gap: %v %v", from, to)
	}
}

func TestS15_BackfillStopsOnEmptyWindow(t *testing.T) {
	e := setup(t)
	e.account(e.txn("recent", 5, "-1.00"), e.txn("old1", 60, "-2.00"), e.txn("old2", 100, "-3.00"), e.txn("old3", 150, "-4.00"))
	c := e.connect() // the claim sync pulls the recent window and takes up to two backfill windows
	cs, _ := e.svc.List(context.Background())
	if cs[0].BackfillDone {
		t.Fatal("two windows do not reach the oldest row, so the walk continues on a later run")
	}
	if e.count(`SELECT count(*) FROM raw_transactions`) != 3 {
		t.Fatalf("recent, old1 and old2 so far: %d", e.count(`SELECT count(*) FROM raw_transactions`))
	}
	e.now = e.now.Add(12 * time.Hour)
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:2"); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(12 * time.Hour)
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:3"); err != nil {
		t.Fatal(err)
	}
	cs, _ = e.svc.List(context.Background())
	if !cs[0].BackfillDone || e.count(`SELECT count(*) FROM raw_transactions`) != 4 {
		t.Fatalf("it walks back until a window comes back empty: done=%v rows=%d", cs[0].BackfillDone, e.count(`SELECT count(*) FROM raw_transactions`))
	}
	reqsBefore := len(e.fake.Requests())
	e.now = e.now.Add(12 * time.Hour)
	e.svc.Run(context.Background(), c.ID, "scheduled", "sync:4")
	for _, r := range e.fake.Requests()[reqsBefore:] {
		var s int64
		fmt.Sscan(r.Query.Get("start-date"), &s)
		if s < e.ago(60).Unix() {
			t.Fatal("a finished backfill asks for nothing older")
		}
	}
}

func TestS15_BackfillNeverSpendsTheDailyBudget(t *testing.T) {
	e := setup(t)
	e.account(e.txn("recent", 5, "-1.00"), e.txn("old", 60, "-2.00"), e.txn("older", 100, "-3.00"))
	e.budget.Limit = 9 // the floor is 8 remaining: only a request or two may be spent on history
	c := e.connect()
	rem, _ := e.budget.Remaining(context.Background(), c.BudgetKey)
	if rem < 8 {
		t.Fatalf("history must leave the budget for the daily pulls: %d left", rem)
	}
}

func TestS15_PartialFailureKeepsSuccessfulAccounts(t *testing.T) {
	e := setup(t)
	e.fake.Accounts = []fakesimplefin.Account{
		{ID: "good", Name: "Checking (1111)", ConnID: "c1", Balance: "1.00", Txns: []fakesimplefin.Txn{e.txn("g1", 2, "-1.00")}},
		{ID: "bad", Name: "Savings (2222)", ConnID: "c1", Balance: "1.00", Txns: []fakesimplefin.Txn{e.txn("b1", 2, "-2.00")}},
	}
	e.fake.Errlist = []map[string]string{{"code": "act.fail", "msg": "this account could not be refreshed", "conn_id": "c1", "account_id": "bad"}}
	e.connect()
	if e.count(`SELECT count(*) FROM raw_transactions`) != 1 || e.count(`SELECT count(*) FROM accounts WHERE name LIKE 'Checking%'`) != 1 || e.count(`SELECT count(*) FROM accounts WHERE name LIKE 'Savings%'`) != 0 {
		t.Fatal("what succeeded is kept; the failing account is retried alone later")
	}
}

func TestS15_AuthFailureStartsReclaim(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	c := e.connect()
	e.fake.Status = 403
	e.now = e.now.Add(12 * time.Hour)
	_, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:x")
	var pe provider.ProviderError
	if !errors.As(err, &pe) || pe.Kind != provider.KindAuth {
		t.Fatalf("%v", err)
	}
	cs, _ := e.svc.List(context.Background())
	if cs[0].Status != "auth_failed" || cs[0].LastError == "" {
		t.Fatalf("a persistent banner state: %+v", cs[0])
	}
	if len(e.notes) != 1 {
		t.Fatalf("and a push notification: %v", e.notes)
	}
	// later runs do not hammer a dead credential
	e.fake.Reset()
	if _, err = e.svc.Run(context.Background(), c.ID, "scheduled", "sync:y"); err == nil || len(e.fake.Requests()) != 0 {
		t.Fatal("no requests while the access is dead")
	}
	// the owner makes a new setup token and claims again
	e.fake.Status = 0
	token := e.fake.NewToken("setup-token-2")
	if err = e.svc.Disconnect(context.Background(), c.ID); err != nil {
		t.Fatal(err)
	}
	c2, err := e.svc.Connect(context.Background(), token)
	if err != nil || c2.Status != "ok" {
		t.Fatalf("re-claim: %+v %v", c2, err)
	}
	if e.count(`SELECT count(*) FROM accounts`) != 1 || e.count(`SELECT count(*) FROM raw_transactions`) != 1 {
		t.Fatal("history is merged by institution, name and mask, not duplicated")
	}
}

func TestS15_DisconnectKeepsHistory(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	c := e.connect()
	if err := e.svc.Disconnect(context.Background(), c.ID); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM raw_transactions`) != 1 || e.count(`SELECT count(*) FROM accounts WHERE disconnected_at IS NOT NULL`) != 1 {
		t.Fatal("a disconnected account keeps its history")
	}
	if err := e.svc.Disconnect(context.Background(), c.ID); !errors.Is(err, syncer.ErrNotConnected) {
		t.Fatalf("%v", err)
	}
	if _, _, err := e.svc.Manual(context.Background()); !errors.Is(err, syncer.ErrNotConnected) {
		t.Fatalf("%v", err)
	}
}

func TestS15_WindowWarningResizesFutureWindows(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	e.fake.MaxWindowDays = 30
	c := e.connect()
	cs, _ := e.svc.List(context.Background())
	// the first pull asked for 44 days: the bridge recommended 30, and the next windows follow it
	if cs[0].WindowDays != 30 {
		t.Fatalf("the recommended size is remembered: %d", cs[0].WindowDays)
	}
	e.fake.Reset()
	e.now = e.now.Add(12 * time.Hour)
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:x"); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.fake.Requests() {
		var s, en int64
		fmt.Sscan(r.Query.Get("start-date"), &s)
		fmt.Sscan(r.Query.Get("end-date"), &en)
		if en-s > 31*86400 {
			t.Fatalf("a window larger than recommended: %d days", (en-s)/86400)
		}
	}
	if e.count(`SELECT count(*) FROM sync_runs WHERE errlist::text LIKE '%window_warning%'`) < 1 {
		t.Fatal("the warning is recorded in the run, not treated as a failure")
	}
}

func TestS15_QuotaWarningPausesAndNotifies(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	e.fake.Errlist = []map[string]string{{"code": "gen.quota", "msg": "Daily request quota nearly exceeded"}}
	c := e.connect()
	if len(e.notes) == 0 {
		t.Fatal("the owner is told")
	}
	e.fake.Reset()
	e.now = e.now.Add(time.Hour)
	if _, err := e.svc.Run(context.Background(), c.ID, "scheduled", "sync:x"); !errors.Is(err, provider.ErrPaused) || len(e.fake.Requests()) != 0 {
		t.Fatalf("sync is paused for a day: %v", err)
	}
}

func TestS17_AccessURLNeverStoredInTheClear(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	e.connect()
	var sealed []byte
	e.db.QueryRow(`SELECT access_sealed FROM connections`).Scan(&sealed)
	if len(sealed) == 0 || contains(string(sealed), "demo-pass") || contains(string(sealed), "demo-user") {
		t.Fatal("the access URL is encrypted at rest")
	}
	var logged string
	e.db.QueryRow(`SELECT coalesce(string_agg(errlist::text || result, ' '), '') FROM sync_runs`).Scan(&logged)
	if contains(logged, "demo-pass") {
		t.Fatal("never in a run record")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// A9.5: a bank that times out leaves what was already stored alone, and the next pull picks up where it should without
// duplicating anything.
func TestA9_5_ProviderTimeoutKeepsDataAndRetryDuplicatesNothing(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"), e.txn("b", 2, "-20.00"))
	e.connect()
	before := e.count(`SELECT count(*) FROM raw_transactions`)
	if before != 2 {
		t.Fatalf("%d", before)
	}
	good := e.svc.HTTP
	e.svc.HTTP = &http.Client{Transport: failingTransport{context.DeadlineExceeded}}
	e.now = e.now.Add(2 * time.Hour)
	if _, _, err := e.svc.Manual(context.Background()); err == nil {
		t.Fatal("a timeout is reported")
	}
	if e.count(`SELECT count(*) FROM raw_transactions`) != before {
		t.Fatal("a failed pull changes nothing")
	}
	e.svc.HTTP = good
	e.fake.Accounts[0].Txns = append(e.fake.Accounts[0].Txns, e.txn("c", 1, "-5.00"))
	e.now = e.now.Add(2 * time.Hour)
	if _, _, err := e.svc.Manual(context.Background()); err != nil {
		t.Fatalf("the next pull works: %v", err)
	}
	if e.count(`SELECT count(*) FROM raw_transactions`) != 3 {
		t.Fatal("the new row arrived once and the old rows were not doubled")
	}
}

// A9.5: if the clock jumps backwards (a bad NTP step, a restored VM), the manual-sync cooldown and daily cap still hold.
func TestA9_5_ClockMovingBackwardsNeverWeakensTheCooldown(t *testing.T) {
	e := setup(t)
	e.account(e.txn("a", 3, "-10.00"))
	e.connect()
	ctx := context.Background()
	if _, _, err := e.svc.Manual(ctx); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(-3 * time.Hour)
	if _, _, err := e.svc.Manual(ctx); err == nil {
		t.Fatal("a clock that went back must not open the cooldown")
	}
	if e.count(`SELECT count(*) FROM raw_transactions`) != 1 {
		t.Fatal("and nothing was duplicated")
	}
}
