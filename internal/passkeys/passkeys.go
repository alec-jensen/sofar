// Package passkeys is sign-in with passkeys (WebAuthn, S19.19) through go-webauthn: registering a device needs a
// signed-in, freshly confirmed session; signing in with one needs nothing else. The credential's public key and
// counter are stored; no secret ever is.
package passkeys

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Errors.
var (
	ErrFailed   = errors.New("passkeys: that passkey could not be verified")
	ErrNotFound = errors.New("passkeys: not found")
)

type owner struct {
	creds []webauthn.Credential
}

func (o owner) WebAuthnID() []byte                         { return []byte("sofar-owner") }
func (o owner) WebAuthnName() string                       { return "owner" }
func (o owner) WebAuthnDisplayName() string                { return "sofar owner" }
func (o owner) WebAuthnCredentials() []webauthn.Credential { return o.creds }

// Service registers and checks passkeys.
type Service struct {
	DB  *sql.DB
	WA  *webauthn.WebAuthn
	Now func() time.Time

	mu       sync.Mutex
	sessions map[string]held
}

type held struct {
	data webauthn.SessionData
	at   time.Time
}

// New builds a Service for an origin like https://sofar.example.
func New(db *sql.DB, origin string) (*Service, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("passkeys: the origin is not a valid address")
	}
	wa, err := webauthn.New(&webauthn.Config{RPDisplayName: "sofar", RPID: u.Hostname(), RPOrigins: []string{origin}})
	if err != nil {
		return nil, err
	}
	return &Service{DB: db, WA: wa, Now: time.Now, sessions: map[string]held{}}, nil
}

func (s *Service) stash(d *webauthn.SessionData) string {
	b := make([]byte, 18)
	rand.Read(b)
	key := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, h := range s.sessions {
		if s.Now().Sub(h.at) > 5*time.Minute {
			delete(s.sessions, k)
		}
	}
	s.sessions[key] = held{*d, s.Now()}
	return key
}

func (s *Service) take(key string) (webauthn.SessionData, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.sessions[key]
	delete(s.sessions, key) // a challenge answers once
	if !ok || s.Now().Sub(h.at) > 5*time.Minute {
		return webauthn.SessionData{}, false
	}
	return h.data, true
}

func (s *Service) load(ctx context.Context) (owner, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT credential FROM passkeys`)
	if err != nil {
		return owner{}, err
	}
	defer rows.Close()
	var o owner
	for rows.Next() {
		var raw []byte
		var c webauthn.Credential
		if err = rows.Scan(&raw); err != nil {
			return o, err
		}
		if json.Unmarshal(raw, &c) == nil {
			o.creds = append(o.creds, c)
		}
	}
	return o, rows.Err()
}

// BeginRegistration starts adding a passkey. It returns the options for the browser and a key to finish with.
func (s *Service) BeginRegistration(ctx context.Context) (*protocol.CredentialCreation, string, error) {
	o, err := s.load(ctx)
	if err != nil {
		return nil, "", err
	}
	creation, data, err := s.WA.BeginRegistration(o, webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementPreferred, UserVerification: protocol.VerificationRequired}),
		webauthn.WithExclusions(webauthn.Credentials(o.creds).CredentialDescriptors()))
	if err != nil {
		return nil, "", err
	}
	return creation, s.stash(data), nil
}

// FinishRegistration verifies the browser's answer and stores the new credential.
func (s *Service) FinishRegistration(ctx context.Context, key, label string, body []byte) error {
	data, ok := s.take(key)
	if !ok {
		return ErrFailed
	}
	o, err := s.load(ctx)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(body))
	if err != nil {
		return ErrFailed
	}
	cred, err := s.WA.CreateCredential(o, data, parsed)
	if err != nil {
		return ErrFailed
	}
	raw, _ := json.Marshal(cred)
	if len(label) > 60 {
		label = label[:60]
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO passkeys (id, label, credential) VALUES ($1,$2,$3)`, cred.ID, label, raw)
	return err
}

// BeginLogin starts a sign-in with a passkey. With none registered it says so rather than leaking nothing useful.
func (s *Service) BeginLogin(ctx context.Context) (*protocol.CredentialAssertion, string, error) {
	o, err := s.load(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(o.creds) == 0 {
		return nil, "", ErrNotFound
	}
	assertion, data, err := s.WA.BeginLogin(o, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	return assertion, s.stash(data), nil
}

// FinishLogin verifies the signature and counter. It returns nil when the owner proved they hold a registered passkey.
func (s *Service) FinishLogin(ctx context.Context, key string, body []byte) error {
	data, ok := s.take(key)
	if !ok {
		return ErrFailed
	}
	o, err := s.load(ctx)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(body))
	if err != nil {
		return ErrFailed
	}
	cred, err := s.WA.ValidateLogin(o, data, parsed)
	// a passkey signs in with no password and no second step, so it must have been unlocked on the device (PIN,
	// fingerprint or face) and its counter must not have gone backwards (a cloned key)
	if err != nil || cred.Authenticator.CloneWarning || !parsed.Response.AuthenticatorData.Flags.HasUserVerified() {
		return ErrFailed
	}
	raw, _ := json.Marshal(cred)
	s.DB.ExecContext(ctx, `UPDATE passkeys SET credential=$2, last_used_at=now() WHERE id=$1`, cred.ID, raw)
	return nil
}

// Passkey is a registered device as listed.
type Passkey struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// List returns registered passkeys.
func (s *Service) List(ctx context.Context) ([]Passkey, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, label, created_at, last_used_at FROM passkeys ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Passkey{}
	for rows.Next() {
		var p Passkey
		var id []byte
		if err = rows.Scan(&id, &p.Label, &p.CreatedAt, &p.LastUsedAt); err != nil {
			return nil, err
		}
		p.ID = base64.RawURLEncoding.EncodeToString(id)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Delete removes one.
func (s *Service) Delete(ctx context.Context, id string) error {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return ErrNotFound
	}
	res, err := s.DB.ExecContext(ctx, `DELETE FROM passkeys WHERE id=$1`, raw)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Count says how many are registered (the login screen offers the passkey button only when there is one).
func (s *Service) Count(ctx context.Context) int {
	var n int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM passkeys`).Scan(&n)
	return n
}
