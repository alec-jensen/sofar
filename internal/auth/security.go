package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/alec-jensen/sofar/internal/crypt"
)

// StepUpWindow is how long after a fresh password (and second factor) the dangerous actions stay open.
const StepUpWindow = 5 * time.Minute

// ErrStepUp means the action needs the password again.
var ErrStepUp = &Error{Code: "step_up_required", Message: "Please confirm your password to continue."}

// StepUp re-checks the password (and the second factor when it is on) and marks this session as freshly
// confirmed. Exporting, creating a token and deleting data require it.
func (s *Service) StepUp(ctx context.Context, token, password, code string) error {
	if err := s.checkPassword(ctx, password); err != nil {
		return err
	}
	var secret sql.NullString
	var last int64
	if err := s.DB.QueryRowContext(ctx, `SELECT totp_secret, totp_last_step FROM users WHERE id=1`).Scan(&secret, &last); err != nil {
		return err
	}
	if secret.Valid && secret.String != "" {
		if err := s.secondFactor(ctx, secret.String, last, code); err != nil {
			return err
		}
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET stepped_up_at=$2 WHERE token_hash=$1`, crypt.HashToken(token), s.Now())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrUnauthenticated
	}
	return nil
}

// SteppedUp says whether the session confirmed itself recently enough.
func (s *Service) SteppedUp(ctx context.Context, token string) bool {
	var at sql.NullTime
	if s.DB.QueryRowContext(ctx, `SELECT stepped_up_at FROM sessions WHERE token_hash=$1 AND expires_at>$2`, crypt.HashToken(token), s.Now()).Scan(&at) != nil {
		return false
	}
	return at.Valid && s.Now().Sub(at.Time) <= StepUpWindow
}

// Session is a signed-in browser or device.
type Session struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen_at"`
	UserAgent string    `json:"user_agent"`
	IP        string    `json:"ip_hint"`
	Current   bool      `json:"current"`
}

func sessionID(tokenHash string) string { return tokenHash[:16] }

// Sessions lists live sessions; the caller's own is marked.
func (s *Service) Sessions(ctx context.Context, current string) ([]Session, error) {
	cur := crypt.HashToken(current)
	rows, err := s.DB.QueryContext(ctx, `SELECT token_hash, created_at, last_seen_at, user_agent, ip_hint FROM sessions WHERE expires_at > $1 ORDER BY last_seen_at DESC`, s.Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var h string
		var x Session
		if err = rows.Scan(&h, &x.CreatedAt, &x.LastSeen, &x.UserAgent, &x.IP); err != nil {
			return nil, err
		}
		x.ID, x.Current = sessionID(h), h == cur
		out = append(out, x)
	}
	return out, rows.Err()
}

// RevokeSession signs one session out by the id Sessions returned.
func (s *Service) RevokeSession(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE left(token_hash,16) = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFoundSession
	}
	return nil
}

// ErrNotFoundSession means no such session.
var ErrNotFoundSession = &Error{Code: "not_found", Message: "Not found."}

// PanicLock revokes every session at once, the caller's included. Signing in again needs the password.
func (s *Service) PanicLock(ctx context.Context) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	s.RecordLogin(ctx, "panic", Meta{})
	return s.Audit(ctx, "owner", "panic_lock", nil)
}

// Audit appends to the append-only audit log.
func (s *Service) Audit(ctx context.Context, actor, action string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	raw, _ := json.Marshal(detail)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO audit_log (actor, action, detail) VALUES ($1,$2,$3)`, actor, action, raw)
	return err
}

// AuditEntry is one audit row.
type AuditEntry struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	Detail json.RawMessage `json:"detail"`
}

// AuditLog reads the most recent entries.
func (s *Service) AuditLog(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, at, actor, action, detail FROM audit_log ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err = rows.Scan(&e.ID, &e.At, &e.Actor, &e.Action, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func fingerprint(ua string) string {
	h := sha256.Sum256([]byte(ua))
	return hex.EncodeToString(h[:8])
}

// RecordLogin keeps the login history and flags a device not seen before, so the owner can be told.
func (s *Service) RecordLogin(ctx context.Context, kind string, m Meta) (newDevice bool) {
	fp := fingerprint(m.UserAgent)
	if kind == "login" || kind == "passkey" || kind == "oidc" {
		_, err := s.DB.ExecContext(ctx, `INSERT INTO trusted_devices (fingerprint, label) VALUES ($1,$2) ON CONFLICT (fingerprint) DO UPDATE SET last_seen_at=now()`, fp, trunc(m.UserAgent, 80))
		if err == nil {
			var first, last time.Time
			s.DB.QueryRowContext(ctx, `SELECT first_seen_at, last_seen_at FROM trusted_devices WHERE fingerprint=$1`, fp).Scan(&first, &last)
			newDevice = last.Sub(first) < time.Second
		}
	}
	s.DB.ExecContext(ctx, `INSERT INTO login_history (kind, ip_hint, user_agent, new_device) VALUES ($1,$2,$3,$4)`, kind, trunc(m.IP, 64), trunc(m.UserAgent, 200), newDevice)
	if newDevice && s.OnNewDevice != nil {
		s.OnNewDevice(ctx, m)
	}
	return newDevice
}

// LoginEntry is one row of the login history.
type LoginEntry struct {
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	IP        string    `json:"ip_hint"`
	UserAgent string    `json:"user_agent"`
	NewDevice bool      `json:"new_device"`
}

// LoginHistory lists recent sign-ins and failures.
func (s *Service) LoginHistory(ctx context.Context, limit int) ([]LoginEntry, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT at, kind, ip_hint, user_agent, new_device FROM login_history ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LoginEntry{}
	for rows.Next() {
		var e LoginEntry
		if err = rows.Scan(&e.At, &e.Kind, &e.IP, &e.UserAgent, &e.NewDevice); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// StartSession opens a session for the owner after another trusted method (a passkey, a linked identity)
// has proved who they are, and records the sign-in.
func (s *Service) StartSession(ctx context.Context, kind string, m Meta) (string, error) {
	s.RecordLogin(ctx, kind, m)
	return s.newSession(ctx, m)
}
