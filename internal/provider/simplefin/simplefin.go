// Package simplefin is the SimpleFIN v2 client. Every request sets version=2
// and pending=1 (the protocol leaves pending items out unless asked, S15), is
// paid for from a persisted token bucket, only talks to an allowed bridge host,
// and treats everything it receives as untrusted. The access URL is a
// credential: it is never logged and never returned to a caller.
package simplefin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/netguard"
	"github.com/alec-jensen/sofar/internal/provider"
)

// DefaultAllowedHosts covers the public bridge and its subdomains (for example
// beta-bridge.simplefin.org). A self-hosted bridge is added by configuration.
var DefaultAllowedHosts = []string{"simplefin.org"}

var (
	// ErrBadToken means the setup token could not be read.
	ErrBadToken = errors.New("simplefin: that does not look like a setup token")
	// ErrTokenUsed means the token was already claimed or expired.
	ErrTokenUsed = errors.New("simplefin: this setup token was already used or has expired")
	// ErrHost means a host is outside the allowlist.
	ErrHost = errors.New("simplefin: that host is not an allowed bridge")
)

// Limiter pays for each request. It is backed by the database so a restart
// cannot exceed the provider's cap (ADR-0020).
type Limiter interface {
	Take(ctx context.Context, key string) error
	// Pause stops all requests for the key until the time (a quota warning).
	Pause(ctx context.Context, key string, until time.Time) error
}

// Client talks to one access URL.
type Client struct {
	HTTP    *http.Client
	Allowed []string
	Limiter Limiter // nil means unlimited (tests, the demo URL)
	// Key identifies the access URL to the limiter without revealing it.
	Key    string
	access *url.URL
	// Requests counts requests made, for the sync run record.
	Requests int
	// Tap, when set, receives every raw response body (the probe keeps them
	// outside the repo). The body is untrusted and may hold personal data.
	Tap func(query url.Values, body []byte)
}

// ParseAccessURL checks the shape of an access URL.
func ParseAccessURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User == nil {
		return nil, errors.New("simplefin: the access URL is not valid")
	}
	if _, ok := u.User.Password(); !ok {
		return nil, errors.New("simplefin: the access URL is not valid")
	}
	return u, nil
}

// New builds a client for an access URL, checking its host against the allowlist.
func New(access string, allowed []string, httpc *http.Client) (*Client, error) {
	u, err := ParseAccessURL(access)
	if err != nil {
		return nil, err
	}
	if !netguard.HostAllowed(allowed, u.Hostname()) {
		return nil, ErrHost
	}
	if httpc == nil {
		httpc = netguard.NewOutboundClient()
	}
	return &Client{HTTP: httpc, Allowed: allowed, access: u}, nil
}

// Claim exchanges a setup token for an access URL. The token is a base64 claim
// URL; claiming works once. The returned URL is the credential: store it
// encrypted, never log it.
func Claim(ctx context.Context, httpc *http.Client, allowed []string, token string) (string, error) {
	token = strings.Join(strings.Fields(token), "")
	if len(token) < 8 || len(token) > 4096 {
		return "", ErrBadToken
	}
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		if raw, err = base64.URLEncoding.DecodeString(token); err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(token)
		}
	}
	claim, perr := url.Parse(string(raw))
	if err != nil || perr != nil || claim.Scheme != "https" || claim.Host == "" || claim.User != nil {
		return "", ErrBadToken
	}
	if !netguard.HostAllowed(allowed, claim.Hostname()) {
		return "", ErrHost
	}
	if httpc == nil {
		httpc = netguard.NewOutboundClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, claim.String(), nil)
	if err != nil {
		return "", ErrBadToken
	}
	req.Header.Set("Content-Length", "0")
	resp, err := httpc.Do(req)
	if err != nil {
		return "", errors.New("simplefin: the bridge could not be reached")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return "", ErrTokenUsed
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("simplefin: the bridge answered HTTP %d while claiming", resp.StatusCode)
	}
	access, err := ParseAccessURL(string(body))
	if err != nil {
		return "", err
	}
	if !netguard.HostAllowed(allowed, access.Hostname()) {
		return "", ErrHost
	}
	return access.String(), nil
}

type wireError struct {
	Code      string `json:"code"`
	Message   string `json:"msg"`
	ConnID    string `json:"conn_id"`
	AccountID string `json:"account_id"`
}

type wireTxn struct {
	ID           string          `json:"id"`
	Posted       json.RawMessage `json:"posted"`
	Amount       json.RawMessage `json:"amount"`
	Description  string          `json:"description"`
	Payee        string          `json:"payee"`
	Memo         string          `json:"memo"`
	TransactedAt json.RawMessage `json:"transacted_at"`
	Pending      bool            `json:"pending"`
	Extra        struct {
		MCC string `json:"category"`
	} `json:"extra"`
}

type wireAccount struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	ConnID       string          `json:"conn_id"`
	Currency     string          `json:"currency"`
	Balance      json.RawMessage `json:"balance"`
	Available    json.RawMessage `json:"available-balance"`
	BalanceDate  json.RawMessage `json:"balance-date"`
	Transactions []wireTxn       `json:"transactions"`
	Org          *struct {
		Name   string `json:"name"`
		Domain string `json:"domain"`
		URL    string `json:"sfin-url"`
	} `json:"org"`
}

type wireConnection struct {
	ID   string `json:"conn_id"`
	Name string `json:"name"`
	Org  string `json:"org_id"`
	URL  string `json:"org_url"`
}

type wireSet struct {
	Errlist     []wireError      `json:"errlist"`
	Errors      []string         `json:"errors"` // deprecated v1 form
	Connections []wireConnection `json:"connections"`
	Accounts    []wireAccount    `json:"accounts"`
}

var rangeDays = regexp.MustCompile(`(\d+)\s*days?`)

// classify maps a provider error to a kind. Unknown codes are generic; a
// message about the recommended range is a non-fatal window warning.
func classify(code, msg string) (provider.ErrKind, int) {
	lc, lm := strings.ToLower(code), strings.ToLower(msg)
	switch {
	case strings.Contains(lm, "recommended range") || strings.Contains(lm, "date range exceeds") || strings.Contains(lc, "date"):
		days := 0
		if m := rangeDays.FindStringSubmatch(lm); m != nil {
			days, _ = strconv.Atoi(m[1])
		}
		return provider.KindWindowWarning, days
	case strings.Contains(lc, "quota") || strings.Contains(lm, "quota") || strings.Contains(lm, "rate limit") || strings.Contains(lm, "too many requests"):
		return provider.KindQuota, 0
	case strings.HasPrefix(lc, "con.auth") || strings.Contains(lc, "auth"):
		return provider.KindAuth, 0
	case strings.HasPrefix(lc, "act."):
		return provider.KindAccount, 0
	}
	return provider.KindGeneric, 0
}

// query builds the parameters of a request. pending=1 and version=2 are set
// here, once, for every kind of request.
func query(w *provider.Window, accountIDs []string, balancesOnly bool) url.Values {
	q := url.Values{"version": {"2"}, "pending": {"1"}}
	if w != nil {
		q.Set("start-date", strconv.FormatInt(w.Start.Unix(), 10))
		q.Set("end-date", strconv.FormatInt(w.End.Unix(), 10))
	}
	for _, a := range accountIDs {
		q.Add("account", a)
	}
	if balancesOnly {
		q.Set("balances-only", "1")
	}
	return q
}

func (c *Client) get(ctx context.Context, q url.Values) (wireSet, []provider.ProviderError, error) {
	var set wireSet
	if c.Limiter != nil {
		if err := c.Limiter.Take(ctx, c.Key); err != nil {
			return set, nil, err
		}
	}
	u := *c.access
	u.User = nil
	u.Path = strings.TrimSuffix(u.Path, "/") + "/accounts"
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return set, nil, err
	}
	pw, _ := c.access.User.Password()
	req.SetBasicAuth(c.access.User.Username(), pw)
	c.Requests++
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return set, nil, errors.New("simplefin: the bridge could not be reached")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return set, nil, provider.ProviderError{Code: "http.403", Kind: provider.KindAuth, Message: "the bridge no longer accepts this access"}
	case http.StatusPaymentRequired:
		return set, nil, provider.ProviderError{Code: "http.402", Kind: provider.KindSubscription, Message: "the bridge subscription needs attention"}
	case http.StatusTooManyRequests:
		if c.Limiter != nil {
			c.Limiter.Pause(ctx, c.Key, time.Now().Add(24*time.Hour))
		}
		return set, nil, provider.ProviderError{Code: "http.429", Kind: provider.KindQuota, Message: "too many requests"}
	default:
		return set, nil, fmt.Errorf("simplefin: the bridge answered HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return set, nil, errors.New("simplefin: the response could not be read")
	}
	if c.Tap != nil {
		c.Tap(q, raw)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err = d.Decode(&set); err != nil {
		return set, nil, errors.New("simplefin: the response could not be read")
	}
	var perrs []provider.ProviderError
	for _, e := range set.Errlist {
		kind, days := classify(e.Code, e.Message)
		perrs = append(perrs, provider.ProviderError{Code: e.Code, Message: e.Message, ConnID: e.ConnID, AccountID: e.AccountID, Kind: kind, RecommendedDays: days})
	}
	for _, m := range set.Errors { // the deprecated list is still read
		kind, days := classify("gen.", m)
		perrs = append(perrs, provider.ProviderError{Code: "gen.", Message: m, Kind: kind, RecommendedDays: days})
	}
	for _, e := range perrs {
		if e.Kind == provider.KindQuota && c.Limiter != nil {
			c.Limiter.Pause(ctx, c.Key, time.Now().Add(24*time.Hour)) // a quota warning pauses sync for a day (S15)
		}
	}
	return set, perrs, nil
}

func number(raw json.RawMessage) (float64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// maxInstant is the Unix time of the year 2200, the latest date a bank statement could carry.
const maxInstant = 7258118400

func instant(raw json.RawMessage) time.Time {
	f, ok := number(raw)
	// 0 means "not yet" to the protocol; NaN, infinities and anything past the year 2200 are not dates
	if !ok || !(f > 0) || f > maxInstant {
		return time.Time{}
	}
	return time.Unix(int64(f), 0).UTC()
}

func cents(raw json.RawMessage) (*money.Cents, error) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return nil, nil
	}
	c, err := money.FromDecimalString(s)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (a wireAccount) toAccount(conns map[string]wireConnection) provider.Account {
	out := provider.Account{ProviderID: a.ID, ConnID: a.ConnID, Name: a.Name, Currency: a.Currency}
	if out.Currency == "" {
		out.Currency = "USD"
	}
	if c, ok := conns[a.ConnID]; ok {
		out.Institution = c.Name
	}
	if a.Org != nil {
		if a.ConnID == "" { // protocol v1 describes the institution per account
			out.ConnID = a.Org.Domain + a.Org.Name
		}
		if out.Institution == "" {
			out.Institution = a.Org.Name
		}
	}
	if b, err := cents(a.Balance); err == nil {
		out.Balance = b
	}
	if b, err := cents(a.Available); err == nil {
		out.Available = b
	}
	if t := instant(a.BalanceDate); !t.IsZero() {
		out.BalanceDate = &t
	}
	return out
}

func connMap(set wireSet) map[string]wireConnection {
	m := map[string]wireConnection{}
	for _, c := range set.Connections {
		m[c.ID] = c
	}
	return m
}

// Accounts lists accounts with balances (a balances-only request).
func (c *Client) Accounts(ctx context.Context) ([]provider.Account, []provider.ProviderError, error) {
	set, perrs, err := c.get(ctx, query(nil, nil, true))
	if err != nil {
		return nil, nil, err
	}
	conns := connMap(set)
	var out []provider.Account
	for _, a := range set.Accounts {
		out = append(out, a.toAccount(conns))
	}
	return out, perrs, nil
}

// Balances is the cheap refresh.
func (c *Client) Balances(ctx context.Context, accountIDs []string) ([]provider.Account, error) {
	set, _, err := c.get(ctx, query(nil, accountIDs, true))
	if err != nil {
		return nil, err
	}
	conns := connMap(set)
	var out []provider.Account
	for _, a := range set.Accounts {
		out = append(out, a.toAccount(conns))
	}
	return out, nil
}

// Transactions fetches a window with pending items.
func (c *Client) Transactions(ctx context.Context, w provider.Window, accountIDs []string) (provider.Batch, error) {
	set, perrs, err := c.get(ctx, query(&w, accountIDs, false))
	if err != nil {
		return provider.Batch{}, err
	}
	batch := provider.Batch{Errors: perrs, RequestedPending: true}
	conns := connMap(set)
	for _, a := range set.Accounts {
		ab := provider.AccountBatch{Account: a.toAccount(conns)}
		for _, t := range a.Transactions {
			amt, err := cents(t.Amount)
			if err != nil || amt == nil || t.ID == "" {
				continue // a row without an id or a readable amount cannot be stored
			}
			posted := instant(t.Posted)
			ab.Txns = append(ab.Txns, provider.Txn{ProviderID: t.ID, Posted: posted, TransactedAt: instant(t.TransactedAt), Amount: *amt,
				Description: t.Description, Payee: t.Payee, Memo: t.Memo, MCC: t.Extra.MCC, Pending: t.Pending || posted.IsZero()})
		}
		batch.Accounts = append(batch.Accounts, ab)
	}
	return batch, nil
}

var _ provider.Provider = (*Client)(nil)
