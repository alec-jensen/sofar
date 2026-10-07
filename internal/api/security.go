package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/auth"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/tokens"
)

func isBearer(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// stepUp checks that the caller's session was confirmed with the password recently. Tokens never pass.
func (s *server) stepUp(w http.ResponseWriter, r *http.Request) bool {
	if isBearer(r) || !s.Auth.SteppedUp(r.Context(), s.token(r)) {
		httpx.Fail(w, http.StatusForbidden, "step_up_required", "Please confirm your password to continue.")
		return false
	}
	return true
}

func (s *server) doStepUp(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if httpx.Decode(r, &in) != nil || in.Password == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send your password.")
		return
	}
	if s.limited(w, r) {
		return
	}
	if err := s.Auth.StepUp(r.Context(), s.token(r), in.Password, in.Code); err != nil {
		s.failure(w, err)
		return
	}
	s.Throttle.Succeeded(s.clientIP(r))
	httpx.Respond(w, map[string]any{"ok": true, "valid_for_seconds": int(auth.StepUpWindow / time.Second)})
}

func (s *server) listTokens(w http.ResponseWriter, r *http.Request) {
	l, err := s.Tokens.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

// createToken makes a token. It needs a session that confirmed itself recently, and it shows the secret once.
func (s *server) createToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays int      `json:"expires_in_days"`
		RatePerMin    int      `json:"rate_per_min"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid token.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	var exp *time.Time
	if in.ExpiresInDays != 0 {
		if in.ExpiresInDays < 1 || in.ExpiresInDays > 3650 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Expiry is 1 to 3650 days.")
			return
		}
		t := s.Tokens.Now().AddDate(0, 0, in.ExpiresInDays)
		exp = &t
	}
	secret, t, err := s.Tokens.Create(r.Context(), in.Name, in.Scopes, exp, in.RatePerMin)
	if err != nil {
		if errors.Is(err, tokens.ErrInvalid) {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
			return
		}
		s.fail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "token_created", map[string]any{"id": t.ID, "name": t.Name, "scopes": t.Scopes})
	httpx.RespondStatus(w, http.StatusCreated, map[string]any{"token": secret, "item": t, "note": "this is the only time the token is shown."})
}

func (s *server) revokeToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Tokens.Revoke(r.Context(), id); err != nil {
		if errors.Is(err, tokens.ErrNotFound) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
			return
		}
		s.fail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "token_revoked", map[string]any{"id": id})
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) listSessions(w http.ResponseWriter, r *http.Request) {
	l, err := s.Auth.Sessions(r.Context(), s.token(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) revokeSession(w http.ResponseWriter, r *http.Request) {
	if err := s.Auth.RevokeSession(r.Context(), r.PathValue("id")); err != nil {
		s.failure(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "session_revoked", nil)
	s.listSessions(w, r)
}

// panicLock revokes every session and every token at once. The owner signs in again with the password.
func (s *server) panicLock(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if httpx.Decode(r, &in) != nil || !in.Confirm {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send confirm: true. Every session and token will be signed out.")
		return
	}
	if err := s.Auth.PanicLock(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	s.DB.ExecContext(r.Context(), `UPDATE api_tokens SET revoked_at=now() WHERE revoked_at IS NULL`)
	s.setCookie(w, "", -1)
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) loginHistory(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	l, err := s.Auth.LoginHistory(r.Context(), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) auditLog(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	l, err := s.Auth.AuditLog(r.Context(), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}
