package simplefin_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

var base = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func fixtureAccounts() []fakesimplefin.Account {
	return []fakesimplefin.Account{{
		ID: "acc-1", Name: "Checking", ConnID: "conn-1", Currency: "USD", Balance: "1234.56", Available: "1200.00", BalanceDate: base.Unix(),
		Txns: []fakesimplefin.Txn{
			{ID: "t1", Posted: base.Add(-24 * time.Hour).Unix(), Amount: "-12.34", Description: "COFFEE SHOP", Payee: "Coffee Shop", TransactedAt: base.Add(-26 * time.Hour).Unix()},
			{ID: "t2", Posted: base.Add(-48 * time.Hour).Unix(), Amount: "2500.00", Description: "ACME PAYROLL"},
			{ID: "p1", Posted: 0, Amount: "-22.40", Description: "MCDONALDS", Pending: true},
		},
	}}
}

func client(t *testing.T, s *fakesimplefin.Server, lim simplefin.Limiter) *simplefin.Client {
	t.Helper()
	c, err := simplefin.New(s.AccessURL(), []string{s.Host()}, s.Client())
	if err != nil {
		t.Fatal(err)
	}
	c.Limiter, c.Key = lim, "test"
	return c
}

func win() provider.Window {
	return provider.Window{Start: base.Add(-30 * 24 * time.Hour), End: base.Add(24 * time.Hour)}
}

func TestS15_EveryPullSendsPending(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	c := client(t, s, nil)
	ctx := context.Background()
	if _, _, err := c.Accounts(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Balances(ctx, []string{"acc-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Transactions(ctx, win(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Transactions(ctx, win(), []string{"acc-1"}); err != nil {
		t.Fatal(err)
	}
	reqs := s.Requests()
	if len(reqs) != 4 {
		t.Fatalf("four requests: %d", len(reqs))
	}
	for i, r := range reqs {
		if r.Query.Get("pending") != "1" || r.Query.Get("version") != "2" {
			t.Fatalf("request %d (%s %v) must carry pending=1 and version=2", i, r.Path, r.Query)
		}
	}
	if reqs[0].Query.Get("balances-only") != "1" || reqs[1].Query.Get("balances-only") != "1" || reqs[2].Query.Get("balances-only") != "" {
		t.Fatalf("only the cheap refreshes are balances-only")
	}
	if reqs[3].Query.Get("account") != "acc-1" || reqs[2].Query.Get("start-date") == "" || reqs[2].Query.Get("end-date") == "" {
		t.Fatalf("filters and windows: %v %v", reqs[3].Query, reqs[2].Query)
	}
	c2 := client(t, s, nil)
	if b, err := c2.Transactions(context.Background(), win(), nil); err != nil || !b.RequestedPending {
		t.Fatalf("the batch records that pending was requested: %+v %v", b, err)
	}
}

func TestS15_ParsesAccountsAndTransactions(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	b, err := client(t, s, nil).Transactions(context.Background(), win(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a := b.Accounts[0]
	if a.Account.Balance == nil || *a.Account.Balance != 123456 || *a.Account.Available != 120000 || a.Account.BalanceDate == nil || a.Account.Institution != "Demo Credit Union" {
		t.Fatalf("account: %+v", a.Account)
	}
	if len(a.Txns) != 3 {
		t.Fatalf("%d transactions", len(a.Txns))
	}
	got := map[string]provider.Txn{}
	for _, tx := range a.Txns {
		got[tx.ProviderID] = tx
	}
	if got["t1"].Amount != -1234 || got["t1"].Payee != "Coffee Shop" || got["t1"].TransactedAt.IsZero() || got["t1"].Pending {
		t.Fatalf("t1: %+v", got["t1"])
	}
	if got["t2"].Amount != 250000 {
		t.Fatalf("t2: %+v", got["t2"])
	}
}

func TestS15_PostedZeroWhilePending(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	b, _ := client(t, s, nil).Transactions(context.Background(), win(), nil)
	for _, tx := range b.Accounts[0].Txns {
		if tx.ProviderID == "p1" && (!tx.Pending || !tx.Posted.IsZero() || tx.Amount != -2240) {
			t.Fatalf("a pending row has posted 0: %+v", tx)
		}
	}
	// an institution that never returns pending items: nothing breaks
	s.ServePending = false
	b, err := client(t, s, nil).Transactions(context.Background(), win(), nil)
	if err != nil || len(b.Accounts[0].Txns) != 2 {
		t.Fatalf("pending never provided is a normal path: %+v %v", b, err)
	}
}

func TestS15_MissingOptionalFields(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = []fakesimplefin.Account{{ID: "a", Name: "X", ConnID: "c", Balance: "10.5", Txns: []fakesimplefin.Txn{{ID: "t", Posted: base.Unix(), Amount: "-1.00", Description: "BARE"}}}}
	b, err := client(t, s, nil).Transactions(context.Background(), win(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tx := b.Accounts[0].Txns[0]
	if tx.Payee != "" || tx.Memo != "" || tx.MCC != "" || !tx.TransactedAt.IsZero() || b.Accounts[0].Account.Currency != "USD" || b.Accounts[0].Account.Available != nil {
		t.Fatalf("no payee, memo, MCC, transacted_at, available balance or currency: %+v %+v", tx, b.Accounts[0].Account)
	}
}

func TestS15_ErrlistParsedAndWindowWarningNonFatal(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	s.MaxWindowDays = 45
	s.Errlist = []map[string]string{{"code": "con.auth", "msg": "login needed", "conn_id": "conn-2"}}
	long := provider.Window{Start: base.Add(-90 * 24 * time.Hour), End: base}
	b, err := client(t, s, nil).Transactions(context.Background(), long, nil)
	if err != nil {
		t.Fatalf("a window warning is not a failure: %v", err)
	}
	if len(b.Accounts[0].Txns) == 0 {
		t.Fatal("the data still comes back")
	}
	kinds := map[provider.ErrKind]provider.ProviderError{}
	for _, e := range b.Errors {
		kinds[e.Kind] = e
	}
	if w, ok := kinds[provider.KindWindowWarning]; !ok || w.RecommendedDays != 45 {
		t.Fatalf("window warning with the recommended size: %+v", b.Errors)
	}
	if a, ok := kinds[provider.KindAuth]; !ok || a.ConnID != "conn-2" {
		t.Fatalf("a connection auth error is classified: %+v", b.Errors)
	}
}

func TestS15_V1ErrorsListStillParsed(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	s.ErrorsV1 = []string{"Requested date range exceeds recommended range of 45 days."}
	b, err := client(t, s, nil).Transactions(context.Background(), win(), nil)
	if err != nil || len(b.Errors) != 1 || b.Errors[0].Kind != provider.KindWindowWarning || b.Errors[0].RecommendedDays != 45 {
		t.Fatalf("%+v %v", b.Errors, err)
	}
}

func TestS15_FatalStatusesAreClassified(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	for status, kind := range map[int]provider.ErrKind{403: provider.KindAuth, 402: provider.KindSubscription, 429: provider.KindQuota} {
		s.Status = status
		_, err := client(t, s, nil).Transactions(context.Background(), win(), nil)
		var pe provider.ProviderError
		if !errors.As(err, &pe) || pe.Kind != kind {
			t.Fatalf("HTTP %d: %v", status, err)
		}
	}
	s.Status = 500
	if _, err := client(t, s, nil).Transactions(context.Background(), win(), nil); err == nil {
		t.Fatal("a server error is an error")
	}
}

func TestS15_ClaimOnceAndHostAllowlist(t *testing.T) {
	s := fakesimplefin.New(t)
	access, err := simplefin.Claim(context.Background(), s.Client(), []string{s.Host()}, s.SetupToken())
	if err != nil || access != s.AccessURL() {
		t.Fatalf("%q %v", access, err)
	}
	if _, err = simplefin.Claim(context.Background(), s.Client(), []string{s.Host()}, s.SetupToken()); !errors.Is(err, simplefin.ErrTokenUsed) {
		t.Fatalf("a token is claimed once: %v", err)
	}
	if _, err = simplefin.Claim(context.Background(), s.Client(), []string{"simplefin.org"}, s.SetupToken()); !errors.Is(err, simplefin.ErrHost) {
		t.Fatalf("only an allowed bridge: %v", err)
	}
	if _, err = simplefin.Claim(context.Background(), s.Client(), nil, "not a token!!"); !errors.Is(err, simplefin.ErrBadToken) {
		t.Fatalf("%v", err)
	}
	if _, err = simplefin.New(s.AccessURL(), []string{"simplefin.org"}, nil); !errors.Is(err, simplefin.ErrHost) {
		t.Fatalf("an access URL on another host is refused: %v", err)
	}
	if _, err = simplefin.New("http://u:p@simplefin.org/x", simplefin.DefaultAllowedHosts, nil); err == nil {
		t.Fatal("https only")
	}
	if _, err = simplefin.New("https://simplefin.org/x", simplefin.DefaultAllowedHosts, nil); err == nil {
		t.Fatal("the access URL carries credentials")
	}
	if _, err = simplefin.New("https://u:p@beta-bridge.simplefin.org/simplefin", simplefin.DefaultAllowedHosts, nil); err != nil {
		t.Fatalf("subdomains of the public bridge are allowed: %v", err)
	}
}

func TestS15_WindowSelectsTransactions(t *testing.T) {
	s := fakesimplefin.New(t)
	s.Accounts = fixtureAccounts()
	narrow := provider.Window{Start: base.Add(-30 * time.Hour), End: base.Add(24 * time.Hour)}
	b, _ := client(t, s, nil).Transactions(context.Background(), narrow, nil)
	n := 0
	for _, tx := range b.Accounts[0].Txns {
		if !tx.Pending {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("only the transaction inside the window: %d", n)
	}
}
