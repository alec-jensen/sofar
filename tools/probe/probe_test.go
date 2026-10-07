package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

func newProbe(t *testing.T, fake *fakesimplefin.Server) *Probe {
	t.Helper()
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	return &Probe{Home: t.TempDir(), HTTP: fake.Client(), Allowed: []string{fake.Host()}, Access: fake.AccessURL(), Now: func() time.Time { return now }, Out: &bytes.Buffer{}, RunCap: 12, Rolling: 20}
}

func fixtureFake(t *testing.T) *fakesimplefin.Server {
	f := fakesimplefin.New(t)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	f.MaxWindowDays = 45
	f.Accounts = []fakesimplefin.Account{
		{ID: "A1", Name: "Checking (1111)", ConnID: "C1", Currency: "USD", Balance: "100.00", Available: "90.00", BalanceDate: now.Unix(), Txns: []fakesimplefin.Txn{
			{ID: "t1", Posted: now.Add(-48 * time.Hour).Unix(), Amount: "-12.34", Description: "COFFEE SHOP", Payee: "Coffee Shop", TransactedAt: now.Add(-50 * time.Hour).Unix()},
			{ID: "t2", Posted: now.Add(-72 * time.Hour).Unix(), Amount: "2500.00", Description: "ACME PAYROLL"},
			{ID: "p1", Amount: "-22.40", Description: "MCDONALDS", Pending: true},
		}},
		{ID: "A2", Name: "Savings (2222)", ConnID: "C1", Currency: "USD", Balance: "500.00", BalanceDate: now.Unix(), Txns: []fakesimplefin.Txn{
			{ID: "s1", Posted: now.Add(-24 * 30 * time.Hour).Unix(), Amount: "1.05", Description: "Dividend"},
		}},
	}
	return f
}

func TestProbe_NoCredentialMeansNothingIsMeasured(t *testing.T) {
	p := newProbe(t, fixtureFake(t))
	p.Access = ""
	_, err := p.Snapshot(context.Background())
	if err == nil || !strings.Contains(err.Error(), "SIMPLEFIN_ACCESS_URL") || !strings.Contains(err.Error(), "cannot measure") {
		t.Fatalf("%v", err)
	}
}

func TestProbe_SnapshotStaysWithinTheCapAndKeepsRawOutOfFindings(t *testing.T) {
	fake := fixtureFake(t)
	p := newProbe(t, fake)
	f, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.Requests > 12 || len(fake.Requests()) > 12 {
		t.Fatalf("a hard cap of 12 requests: %d", len(fake.Requests()))
	}
	if len(f.Accounts) != 2 {
		t.Fatalf("%+v", f)
	}
	a1 := f.Accounts[0]
	if a1.Txns != 3 || a1.Pending != 1 || a1.PendingZero != 1 || a1.Available != "lower" || a1.FieldShare["payee"] < 0.3 || a1.FieldShare["transacted_at"] < 0.3 {
		t.Fatalf("pending behaviour, fields present and the balance relation are measured: %+v", a1)
	}
	if f.Accounts[1].Available != "absent" {
		t.Fatalf("%+v", f.Accounts[1])
	}
	if f.RecommendedDay != 45 || len(f.WindowWarnings) == 0 {
		t.Fatalf("the exact window warning and its size are captured: %+v", f)
	}
	if len(f.NoPendingDiff) != 2 || f.NoPendingDiff[0] != 1 {
		t.Fatalf("the no-pending comparison found the pending row only pending=1 shows: %v", f.NoPendingDiff)
	}
	// the three kinds of request: balances-only, per account with pending=1, and the comparison without it
	var noPending, balances int
	for _, r := range fake.Requests() {
		if r.Query.Get("pending") == "" {
			noPending++
		}
		if r.Query.Get("balances-only") == "1" {
			balances++
		}
	}
	if noPending != 2 || balances != 1 {
		t.Fatalf("no-pending comparisons %d, balances-only %d", noPending, balances)
	}
	// findings hold counts and flags, never description text or the credential
	files, _ := filepath.Glob(filepath.Join(p.Home, "findings-*.json"))
	if len(files) != 1 {
		t.Fatal("findings were written")
	}
	b, _ := os.ReadFile(files[0])
	for _, leak := range []string{"COFFEE", "ACME", "MCDONALDS", "demo-pass", "demo-user"} {
		if strings.Contains(string(b), leak) {
			t.Fatalf("findings leaked %q", leak)
		}
	}
	raws, _ := filepath.Glob(filepath.Join(p.Home, "raw", "*.json"))
	if len(raws) < 4 {
		t.Fatalf("raw responses are kept (outside the repo): %d", len(raws))
	}
	for _, f := range raws {
		rb, _ := os.ReadFile(f)
		if strings.Contains(string(rb), "demo-pass") {
			t.Fatal("the credential never reaches a file")
		}
	}
	rep, _ := p.Report()
	if !strings.Contains(rep, "Account 1") || !strings.Contains(rep, "payee") || strings.Contains(rep, "COFFEE") {
		t.Fatalf("%s", rep)
	}
}

func TestProbe_RunCapAndRollingBudget(t *testing.T) {
	fake := fixtureFake(t)
	p := newProbe(t, fake)
	p.RunCap = 3
	if _, err := p.Snapshot(context.Background()); !errors.Is(err, ErrRunCap) {
		t.Fatalf("stops at the run cap: %v", err)
	}
	if n := len(fake.Requests()); n != 3 {
		t.Fatalf("exactly the capped number of requests: %d", n)
	}
	// the rolling budget persists across runs
	p2 := newProbe(t, fixtureFake(t))
	p2.Home, p2.Rolling = p.Home, 3
	if _, err := p2.Observe(context.Background()); err == nil {
		t.Fatal("the persisted budget is already spent")
	}
}

func TestProbe_QuotaWarningStopsAndPauses(t *testing.T) {
	fake := fixtureFake(t)
	fake.Errlist = []map[string]string{{"code": "gen.quota", "msg": "Daily request quota nearly exceeded"}}
	p := newProbe(t, fake)
	if _, err := p.Snapshot(context.Background()); err == nil {
		t.Fatal("a quota warning stops the run")
	}
	n := len(fake.Requests())
	p.used = 0
	if _, err := p.Observe(context.Background()); err == nil || !strings.Contains(err.Error(), "paused") || len(fake.Requests()) != n {
		t.Fatalf("no further requests while paused: %v", err)
	}
}

func TestProbe_ObserveDetectsChangesAndIDRotation(t *testing.T) {
	fake := fixtureFake(t)
	p := newProbe(t, fake)
	first, err := p.Observe(context.Background())
	if err != nil || first.Changed {
		t.Fatalf("the first run has nothing to compare with: %+v %v", first, err)
	}
	// the pending item posts under a new id with a tip, a new transaction arrives, and one id rotates
	now := p.Now()
	fake.Accounts[0].Txns = []fakesimplefin.Txn{
		{ID: "t1-new", Posted: now.Add(-48 * time.Hour).Unix(), Amount: "-12.34", Description: "COFFEE SHOP", Payee: "Coffee Shop", TransactedAt: now.Add(-50 * time.Hour).Unix()},
		{ID: "t2", Posted: now.Add(-72 * time.Hour).Unix(), Amount: "2500.00", Description: "ACME PAYROLL"},
		{ID: "p1", Posted: now.Add(-1 * time.Hour).Unix(), Amount: "-25.00", Description: "MCDONALDS"},
		{ID: "t3", Posted: now.Add(-2 * time.Hour).Unix(), Amount: "-3.00", Description: "NEWLY ARRIVED"},
	}
	p.used = 0
	d, err := p.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !d.Changed || d.New != 2 || d.PendingToPost != 1 || d.IDChanged != 1 || d.Vanished != 1 {
		t.Fatalf("%+v", d)
	}
	state, _ := os.ReadFile(filepath.Join(p.Home, "state.json"))
	if strings.Contains(string(state), "COFFEE") || strings.Contains(string(state), "ACME") {
		t.Fatal("state holds hashes, not text")
	}
	rep, _ := p.Report()
	if !strings.Contains(rep, "id changes (same content, new id): 1") {
		t.Fatalf("%s", rep)
	}
}

func TestProbe_FixturesAreRedacted(t *testing.T) {
	fake := fixtureFake(t)
	fake.Accounts[0].Txns[0].Description = "Transfer from SMITH,JOHN Q"
	p := newProbe(t, fake)
	if _, err := p.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "fixtures")
	names, err := p.Fixtures(out, "seed")
	if err != nil || len(names) < 4 {
		t.Fatalf("%v %v", names, err)
	}
	for _, n := range names {
		b, _ := os.ReadFile(filepath.Join(out, n))
		for _, leak := range []string{"SMITH", "JOHN", "Checking (1111)", "demo-pass", `"id": "A1"`, `"id": "t1"`} {
			if strings.Contains(string(b), leak) {
				t.Errorf("%s leaked %q", n, leak)
			}
		}
	}
}
