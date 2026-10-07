// Package tokens is scoped API tokens (S19.18): random, hashed at rest, shown once, scoped to read or write per
// resource, optionally expiring, rate limited per token. A token can never reach the routes that manage access
// itself (sign-in, tokens, sessions, security, export and backup, wipe): those need a session and a recent
// password, so a leaked token cannot widen itself or take the data out in bulk.
package tokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/alec-jensen/sofar/internal/store"
)

// Errors.
var (
	ErrInvalid  = errors.New("tokens: invalid request")
	ErrNotFound = errors.New("tokens: not found")
	ErrDenied   = errors.New("tokens: that token is not allowed to do that")
	ErrRate     = errors.New("tokens: rate limit reached")
)

// Prefix marks a sofar token, so secret scanners can find a leaked one.
const Prefix = "sofar_"

// SessionOnly are the first path segments (after /api/v1/) a token can never reach. Any segment that is not a named
// resource below is unreachable too; this list names the ones that matter most and documents why they are closed.
var SessionOnly = map[string]bool{
	"auth": true, "tokens": true, "sessions": true, "security": true, "export": true, "backup": true, "wipe": true,
	"webhooks": true, "passkeys": true, "oidc": true, "assistant-settings": true, "audit": true, "diagnostics": true,
}

// Service issues and checks tokens.
type Service struct {
	DB  *sql.DB
	Now func() time.Time

	mu      sync.Mutex
	windows map[string][]time.Time
}

// New builds a Service.
func New(db *sql.DB) *Service {
	return &Service{DB: db, Now: time.Now, windows: map[string][]time.Time{}}
}

func hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Token is a token as listed: never the secret.
type Token struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	RatePerMin int        `json:"rate_per_min"`
	ExpiresAt  *time.Time `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

// resources are what a scope can name.
var resources = map[string]bool{
	"home": true, "transactions": true, "accounts": true, "categories": true, "months": true, "goals": true, "recurring": true, "rules": true,
	"owed": true, "receivables": true, "reports": true, "search": true, "insights": true, "glance": true, "net-worth": true, "debts": true, "trips": true,
	"mcp": true, "assistant": true, "timeline": true, "forecast": true, "review": true, "pending": true, "subscriptions": true, "play": true, "tax": true, "soft-targets": true, "years": true,
	"overspends": true, "uncovered": true, "cash": true, "rollover": true, "scenarios": true, "tags": true, "saved-searches": true, "counterparties": true,
	"links": true, "transfers": true, "payments": true, "health": true, "preview": true, "categorization": true, "category-groups": true, "assets": true,
	"orders": true, "trials": true, "cancellations": true, "negotiations": true, "cancel-guide": true, "dashboard": true, "inbox": true, "events": true,
}

// ValidScope says whether a scope is "read", "write", or either with ":resource".
func ValidScope(s string) bool {
	kind, res, hasRes := strings.Cut(s, ":")
	if kind != "read" && kind != "write" {
		return false
	}
	return !hasRes || resources[res]
}

// Create makes a token and returns its secret once. A write scope also allows reading that resource.
func (s *Service) Create(ctx context.Context, name string, scopes []string, expires *time.Time, ratePerMin int) (string, Token, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 60 || len(scopes) == 0 || len(scopes) > 20 {
		return "", Token{}, fmt.Errorf("%w: a name and at least one scope", ErrInvalid)
	}
	for _, sc := range scopes {
		if !ValidScope(sc) {
			return "", Token{}, fmt.Errorf("%w: %q is not a scope (read or write, optionally :resource)", ErrInvalid, sc)
		}
	}
	if ratePerMin == 0 {
		ratePerMin = 120
	}
	if ratePerMin < 1 || ratePerMin > 6000 {
		return "", Token{}, fmt.Errorf("%w: a rate of 1 to 6000 requests a minute", ErrInvalid)
	}
	if expires != nil && !expires.After(s.Now()) {
		return "", Token{}, fmt.Errorf("%w: an expiry in the future", ErrInvalid)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", Token{}, err
	}
	secret := Prefix + base64.RawURLEncoding.EncodeToString(raw)
	var t Token
	err := s.DB.QueryRowContext(ctx, `INSERT INTO api_tokens (name, token_hash, prefix, scopes, rate_per_min, expires_at) VALUES ($1,$2,$3,$4::text[],$5,$6)
		RETURNING id::text, name, prefix, rate_per_min, expires_at, created_at`, name, hash(secret), secret[:len(Prefix)+4], store.TextArray(scopes), ratePerMin, expires).
		Scan(&t.ID, &t.Name, &t.Prefix, &t.RatePerMin, &t.ExpiresAt, &t.CreatedAt)
	t.Scopes = scopes
	return secret, t, err
}

// List returns live tokens.
func (s *Service) List(ctx context.Context) ([]Token, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id::text, name, prefix, to_json(scopes), rate_per_min, expires_at, last_used_at, created_at FROM api_tokens WHERE revoked_at IS NULL ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		var sc []byte
		if err = rows.Scan(&t.ID, &t.Name, &t.Prefix, &sc, &t.RatePerMin, &t.ExpiresAt, &t.LastUsedAt, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.Scopes = parseArr(sc)
		out = append(out, t)
	}
	return out, rows.Err()
}

func parseArr(b []byte) []string {
	s := strings.Trim(string(b), "[]")
	if s == "" {
		return []string{}
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		out = append(out, strings.Trim(p, `"`))
	}
	return out
}

// Revoke ends a token at once.
func (s *Service) Revoke(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=now() WHERE id::text=$1 AND revoked_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Principal is who a valid token speaks for.
type Principal struct {
	ID     string
	Name   string
	Scopes []string
	Rate   int
}

// Authenticate looks a token up. An unknown, revoked or expired token is simply not valid.
func (s *Service) Authenticate(ctx context.Context, secret string) (*Principal, error) {
	if !strings.HasPrefix(secret, Prefix) || len(secret) > 100 {
		return nil, nil
	}
	var p Principal
	var sc []byte
	var last sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT id::text, name, to_json(scopes), rate_per_min, last_used_at FROM api_tokens
		WHERE token_hash=$1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $2)`, hash(secret), s.Now()).Scan(&p.ID, &p.Name, &sc, &p.Rate, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Scopes = parseArr(sc)
	if !last.Valid || s.Now().Sub(last.Time) > time.Minute {
		s.DB.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=$2 WHERE id::text=$1`, p.ID, s.Now())
	}
	return &p, nil
}

// Segment returns the resource a path names: the first segment after /api/v1/.
func Segment(path string) string {
	p := strings.TrimPrefix(path, "/api/v1/")
	if i := strings.IndexAny(p, "/?"); i >= 0 {
		p = p[:i]
	}
	return p
}

// Allows says whether a token may make a request. Reading needs read or write; changing needs write; both for
// the whole API or one resource. Routes that manage access are never reachable.
func (p *Principal) Allows(method, path string) error {
	seg := Segment(path)
	// an allowlist: a route whose first segment is not a named resource is out of reach, so a new route is closed to
	// tokens until someone decides it belongs here
	if seg == "" || SessionOnly[seg] || !resources[seg] {
		return ErrDenied
	}
	need := "read"
	if seg == "mcp" {
		need = "read" // JSON-RPC rides on POST; each tool checks write itself
	} else if method != "GET" && method != "HEAD" {
		need = "write"
	}
	for _, sc := range p.Scopes {
		kind, res, hasRes := strings.Cut(sc, ":")
		if hasRes && res != seg {
			continue
		}
		if kind == "write" || kind == need {
			return nil
		}
	}
	return ErrDenied
}

// Limit counts a request against the token's rate (requests in the last minute).
func (s *Service) Limit(p *Principal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	w := s.windows[p.ID][:0]
	for _, t := range s.windows[p.ID] {
		if now.Sub(t) < time.Minute {
			w = append(w, t)
		}
	}
	if len(w) >= p.Rate {
		s.windows[p.ID] = w
		return ErrRate
	}
	s.windows[p.ID] = append(w, now)
	return nil
}
