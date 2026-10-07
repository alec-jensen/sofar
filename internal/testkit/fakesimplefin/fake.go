// Package fakesimplefin is a TLS test server that speaks enough SimpleFIN v2 to
// exercise the client and the sync pipeline: claim, accounts with windows,
// account filters, pending behaviour, errlist, quota and auth failures.
package fakesimplefin

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
)

// Txn is a transaction the fake serves.
type Txn struct {
	ID           string
	Posted       int64 // 0 while pending
	Amount       string
	Description  string
	Payee        string
	Memo         string
	TransactedAt int64
	Pending      bool
}

// Account is an account the fake serves.
type Account struct {
	ID          string
	Name        string
	ConnID      string
	Currency    string
	Balance     string
	Available   string
	BalanceDate int64
	Txns        []Txn
}

// Request records what the client asked.
type Request struct {
	Method string
	Path   string
	Query  url.Values
}

// Server is the fake bridge.
type Server struct {
	*httptest.Server
	mu sync.Mutex

	Accounts []Account
	// Errlist is served on every accounts response.
	Errlist []map[string]string
	// ErrorsV1 is the deprecated errors list.
	ErrorsV1 []string
	// Status, when set, is returned instead of data (403, 402, 429, 500).
	Status int
	// ServePending decides whether pending items are returned when asked (some banks never do).
	ServePending bool
	// MaxWindowDays, when set, adds a window warning to errlist for longer ranges.
	MaxWindowDays int

	requests []Request
	claimed  bool
	token    string
}

// New starts a fake bridge.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{ServePending: true, token: "setup-token-1"}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Host is the host name the client sees (127.0.0.1), for the allowlist.
func (s *Server) Host() string {
	u, _ := url.Parse(s.URL)
	return u.Hostname()
}

// SetupToken is a claimable setup token for this server.
func (s *Server) SetupToken() string {
	return base64.StdEncoding.EncodeToString([]byte(s.URL + "/claim/" + s.token))
}

// NewToken makes a fresh setup token claimable (the owner created another in the bridge).
func (s *Server) NewToken(token string) string {
	s.mu.Lock()
	s.token, s.claimed = token, false
	s.mu.Unlock()
	return s.SetupToken()
}

// AccessURL is the credential the claim hands out.
func (s *Server) AccessURL() string {
	u, _ := url.Parse(s.URL)
	return "https://demo-user:demo-pass@" + u.Host + "/simplefin"
}

// Requests returns a copy of what was requested.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Reset forgets recorded requests.
func (s *Server) Reset() {
	s.mu.Lock()
	s.requests = nil
	s.mu.Unlock()
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{r.Method, r.URL.Path, r.URL.Query()})
	status, errlist, errs1, pending := s.Status, s.Errlist, s.ErrorsV1, s.ServePending
	accounts := append([]Account(nil), s.Accounts...)
	s.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/claim/"+s.token:
		s.mu.Lock()
		already := s.claimed
		s.claimed = true
		s.mu.Unlock()
		if already {
			http.Error(w, "used", http.StatusForbidden)
			return
		}
		w.Write([]byte(s.AccessURL()))
	case r.Method == http.MethodGet && r.URL.Path == "/simplefin/accounts":
		if user, pass, ok := r.BasicAuth(); !ok || user != "demo-user" || pass != "demo-pass" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if status != 0 {
			http.Error(w, "x", status)
			return
		}
		q := r.URL.Query()
		start, _ := strconv.ParseInt(q.Get("start-date"), 10, 64)
		end, _ := strconv.ParseInt(q.Get("end-date"), 10, 64)
		only := map[string]bool{}
		for _, a := range q["account"] {
			only[a] = true
		}
		balancesOnly := q.Get("balances-only") == "1"
		list := errlist
		if s.MaxWindowDays > 0 && end-start > int64(s.MaxWindowDays)*86400 {
			list = append(append([]map[string]string(nil), list...), map[string]string{"code": "gen.date", "msg": "Requested date range exceeds recommended range of " + strconv.Itoa(s.MaxWindowDays) + " days. In the future, this may be capped."})
		}
		out := map[string]any{"errlist": nonNil(list), "connections": connections(accounts), "accounts": []any{}}
		if len(errs1) > 0 {
			out["errors"] = errs1
		}
		var accs []any
		for _, a := range accounts {
			if len(only) > 0 && !only[a.ID] {
				continue
			}
			m := map[string]any{"id": a.ID, "name": a.Name, "conn_id": a.ConnID, "currency": a.Currency, "balance": a.Balance, "balance-date": a.BalanceDate}
			if a.Available != "" {
				m["available-balance"] = a.Available
			}
			txs := []any{}
			if !balancesOnly {
				for _, t := range a.Txns {
					if t.Pending && !(pending && q.Get("pending") == "1") {
						continue
					}
					if !t.Pending && end > 0 && (t.Posted < start || t.Posted >= end) {
						continue
					}
					tm := map[string]any{"id": t.ID, "posted": t.Posted, "amount": t.Amount, "description": t.Description}
					if t.Payee != "" {
						tm["payee"] = t.Payee
					}
					if t.Memo != "" {
						tm["memo"] = t.Memo
					}
					if t.TransactedAt != 0 {
						tm["transacted_at"] = t.TransactedAt
					}
					if t.Pending {
						tm["pending"] = true
					}
					txs = append(txs, tm)
				}
			}
			m["transactions"] = txs
			accs = append(accs, m)
		}
		out["accounts"] = nonNilAny(accs)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	default:
		http.NotFound(w, r)
	}
}

func nonNil(l []map[string]string) []map[string]string {
	if l == nil {
		return []map[string]string{}
	}
	return l
}

func nonNilAny(l []any) []any {
	if l == nil {
		return []any{}
	}
	return l
}

func connections(as []Account) []map[string]string {
	seen := map[string]bool{}
	out := []map[string]string{}
	for _, a := range as {
		if a.ConnID != "" && !seen[a.ConnID] {
			seen[a.ConnID] = true
			out = append(out, map[string]string{"conn_id": a.ConnID, "name": "Demo Credit Union", "org_id": "demo.example", "org_url": "https://demo.example"})
		}
	}
	return out
}
