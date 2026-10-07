// Package oidcauth is optional sign-in through the owner's own OpenID Connect provider (S19.19), for people who
// already run one. sofar has one owner, so one provider subject is linked to that owner, from a signed-in and freshly
// confirmed session; signing in through any other identity is refused. Authorization code flow with PKCE, a state and
// a nonce that answer once.
package oidcauth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/alec-jensen/sofar/internal/crypt"
)

// Errors.
var (
	ErrOff     = errors.New("oidc: single sign-on is not set up")
	ErrInvalid = errors.New("oidc: invalid request")
	ErrDenied  = errors.New("oidc: that identity is not linked to this account")
)

// Settings are the owner's provider details. The client secret is sealed and never returned.
type Settings struct {
	Enabled    bool   `json:"enabled"`
	Issuer     string `json:"issuer"`
	ClientID   string `json:"client_id"`
	SecretSet  bool   `json:"client_secret_set"`
	Linked     bool   `json:"linked"`
	LinkedName string `json:"linked_name"`
}

type stored struct {
	Settings
	SecretSealed string `json:"secret_sealed"`
	Subject      string `json:"subject"`
}

// Service runs the flow.
type Service struct {
	DB     *sql.DB
	Box    *crypt.Box
	Origin string
	Now    func() time.Time

	mu    sync.Mutex
	flows map[string]flow
}

type flow struct {
	verifier, nonce string
	link            bool
	session         string // the session that started a link, so the callback (which arrives without cookies) can check it
	at              time.Time
}

// New builds a Service for an origin like https://sofar.example.
func New(db *sql.DB, box *crypt.Box, origin string) *Service {
	return &Service{DB: db, Box: box, Origin: strings.TrimSuffix(origin, "/"), Now: time.Now, flows: map[string]flow{}}
}

func (s *Service) load(ctx context.Context) stored {
	var st stored
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='oidc'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &st)
	}
	st.SecretSet = st.SecretSealed != ""
	st.Linked = st.Subject != ""
	return st
}

// Get returns the settings without the secret or the subject.
func (s *Service) Get(ctx context.Context) Settings { return s.load(ctx).Settings }

// Set stores the provider details; an empty secret keeps the saved one. Changing the issuer or client unlinks.
func (s *Service) Set(ctx context.Context, enabled bool, issuer, clientID, secret string) (Settings, error) {
	issuer = strings.TrimSuffix(strings.TrimSpace(issuer), "/")
	if enabled && (issuer == "" || clientID == "") {
		return Settings{}, fmt.Errorf("%w: an issuer address and a client id", ErrInvalid)
	}
	if issuer != "" && !strings.HasPrefix(issuer, "https://") && !strings.HasPrefix(issuer, "http://localhost") && !strings.HasPrefix(issuer, "http://127.0.0.1") {
		return Settings{}, fmt.Errorf("%w: the issuer starts with https://", ErrInvalid)
	}
	cur := s.load(ctx)
	st := stored{Settings: Settings{Enabled: enabled, Issuer: issuer, ClientID: clientID}, SecretSealed: cur.SecretSealed, Subject: cur.Subject}
	if secret != "" {
		st.SecretSealed = s.Box.Seal(secret)
	}
	if issuer != cur.Issuer || clientID != cur.ClientID {
		st.Subject = ""
	}
	raw, _ := json.Marshal(st)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('oidc',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return s.Get(ctx), err
}

// Unlink removes the linked identity.
func (s *Service) Unlink(ctx context.Context) error {
	st := s.load(ctx)
	st.Subject = ""
	raw, _ := json.Marshal(st)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('oidc',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

func (s *Service) config(ctx context.Context, st stored) (*oauth2.Config, *oidc.Provider, error) {
	if !st.Enabled || st.Issuer == "" {
		return nil, nil, ErrOff
	}
	p, err := oidc.NewProvider(ctx, st.Issuer)
	if err != nil {
		return nil, nil, errors.New("oidc: the identity provider could not be reached")
	}
	secret := ""
	if st.SecretSealed != "" {
		if secret, err = s.Box.Unseal(st.SecretSealed); err != nil {
			return nil, nil, ErrOff
		}
	}
	return &oauth2.Config{ClientID: st.ClientID, ClientSecret: secret, Endpoint: p.Endpoint(), RedirectURL: s.Origin + "/api/v1/auth/oidc/callback", Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}, p, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Start returns the address to send the browser to. link is true when a signed-in owner is linking an identity.
func (s *Service) Start(ctx context.Context, link bool, session string) (string, error) {
	st := s.load(ctx)
	cfg, _, err := s.config(ctx, st)
	if err != nil {
		return "", err
	}
	state := randomString(18)
	f := flow{verifier: oauth2.GenerateVerifier(), nonce: randomString(18), link: link, session: session, at: s.Now()}
	s.mu.Lock()
	for k, v := range s.flows {
		if s.Now().Sub(v.at) > 10*time.Minute {
			delete(s.flows, k)
		}
	}
	s.flows[state] = f
	s.mu.Unlock()
	return cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(f.verifier), oidc.Nonce(f.nonce)), nil
}

// Result is what a finished callback proved.
type Result struct {
	Link    bool   // the flow was started to link an identity
	Session string // the session that started a link flow
	Subject string // who the provider says signed in
	Name    string
}

// Finish exchanges the code and verifies the ID token (signature, issuer, audience, expiry, nonce). The state answers once.
func (s *Service) Finish(ctx context.Context, state, code string) (Result, error) {
	s.mu.Lock()
	f, ok := s.flows[state]
	delete(s.flows, state)
	s.mu.Unlock()
	if !ok || s.Now().Sub(f.at) > 10*time.Minute || code == "" {
		return Result{}, ErrInvalid
	}
	st := s.load(ctx)
	cfg, prov, err := s.config(ctx, st)
	if err != nil {
		return Result{}, err
	}
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(f.verifier))
	if err != nil {
		return Result{}, ErrInvalid
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := prov.Verifier(&oidc.Config{ClientID: st.ClientID}).Verify(ctx, raw)
	if err != nil || idt.Nonce != f.nonce {
		return Result{}, ErrInvalid
	}
	var claims struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	idt.Claims(&claims)
	name := claims.Name
	if name == "" {
		name = claims.Email
	}
	return Result{Link: f.link, Session: f.session, Subject: idt.Subject, Name: name}, nil
}

// Link stores the subject a finished link flow proved. It never overwrites a different linked identity silently:
// unlink first.
func (s *Service) Link(ctx context.Context, r Result) error {
	st := s.load(ctx)
	if st.Subject != "" && st.Subject != r.Subject {
		return fmt.Errorf("%w: unlink the current identity first", ErrInvalid)
	}
	st.Subject = r.Subject
	st.LinkedName = r.Name
	raw, _ := json.Marshal(st)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('oidc',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// Allowed says whether a proven identity is the linked one.
func (s *Service) Allowed(ctx context.Context, r Result) bool {
	st := s.load(ctx)
	return st.Subject != "" && st.Subject == r.Subject
}
