package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/oidcauth"
	"github.com/alec-jensen/sofar/internal/passkeys"
)

// havePasskeys answers plainly when passkeys cannot work here: a passkey is tied to a domain name, so a server reached
// by an IP address (a trial on this machine, a demo) has none.
func (s *server) havePasskeys(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Passkeys == nil {
			httpx.Fail(w, http.StatusNotFound, "passkeys_unavailable", "Passkeys need a domain name, and this server is reached by an address.")
			return
		}
		h(w, r)
	}
}

func (s *server) passkeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	opts, key, err := s.Passkeys.BeginRegistration(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"options": opts, "key": key})
}

func (s *server) passkeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	body, _ := io.ReadAll(r.Body)
	if err := s.Passkeys.FinishRegistration(r.Context(), r.URL.Query().Get("key"), r.URL.Query().Get("label"), body); err != nil {
		if errors.Is(err, passkeys.ErrFailed) {
			httpx.Fail(w, http.StatusBadRequest, "passkey_failed", "That passkey could not be verified.")
			return
		}
		s.fail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "passkey_added", nil)
	s.listPasskeys(w, r)
}

func (s *server) listPasskeys(w http.ResponseWriter, r *http.Request) {
	l, err := s.Passkeys.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) deletePasskey(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	if err := s.Passkeys.Delete(r.Context(), r.PathValue("id")); err != nil {
		if errors.Is(err, passkeys.ErrNotFound) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
			return
		}
		s.fail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "passkey_removed", nil)
	s.listPasskeys(w, r)
}

// passkeyLoginBegin and Finish are public: they are how the owner signs in without a password.
func (s *server) passkeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !s.Throttle.Allow(s.clientIP(r)) {
		httpx.Fail(w, http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again later.")
		return
	}
	opts, key, err := s.Passkeys.BeginLogin(r.Context())
	if errors.Is(err, passkeys.ErrNotFound) {
		httpx.Fail(w, http.StatusNotFound, "no_passkeys", "No passkey is registered.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"options": opts, "key": key})
}

func (s *server) passkeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !s.Throttle.Allow(s.clientIP(r)) {
		httpx.Fail(w, http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again later.")
		return
	}
	body, _ := io.ReadAll(r.Body)
	if err := s.Passkeys.FinishLogin(r.Context(), r.URL.Query().Get("key"), body); err != nil {
		s.Throttle.Failed()
		s.Auth.RecordLogin(r.Context(), "failed", s.meta(r))
		httpx.Fail(w, http.StatusUnauthorized, "bad_credentials", "That passkey could not be verified.")
		return
	}
	s.Throttle.Succeeded(s.clientIP(r))
	tok, err := s.Auth.StartSession(r.Context(), "passkey", s.meta(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setCookie(w, tok, 30*86400)
	httpx.Respond(w, map[string]any{"ok": true})
}

// ---- single sign-on ----

func (s *server) getOIDC(w http.ResponseWriter, r *http.Request) {
	httpx.Respond(w, s.OIDC.Get(r.Context()))
}

func (s *server) putOIDC(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled      bool   `json:"enabled"`
		Issuer       string `json:"issuer"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AllowPrivate bool   `json:"allow_private"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid settings.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	if _, err := s.OIDC.Set(r.Context(), in.Enabled, in.Issuer, in.ClientID, in.ClientSecret, in.AllowPrivate); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
		return
	}
	s.Auth.Audit(r.Context(), "owner", "oidc_configured", map[string]any{"enabled": in.Enabled})
	s.getOIDC(w, r)
}

// oidcLinkStart gives the address to send the signed-in owner to so the provider can prove who they are.
func (s *server) oidcLinkStart(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	u, err := s.OIDC.Start(r.Context(), true, s.token(r))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "oidc_unavailable", cleanMessage(err))
		return
	}
	httpx.Respond(w, map[string]any{"url": u})
}

func (s *server) oidcUnlink(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	if err := s.OIDC.Unlink(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "oidc_unlinked", nil)
	s.getOIDC(w, r)
}

func (s *server) oidcStart(w http.ResponseWriter, r *http.Request) {
	if s.limited(w, r) {
		return
	}
	u, err := s.OIDC.Start(r.Context(), false, "")
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "oidc_unavailable", "Single sign-on is not set up.")
		return
	}
	redirect(w, u)
}

func (s *server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if s.limited(w, r) {
		return
	}
	res, err := s.OIDC.Finish(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "oidc_failed", "That sign-in could not be completed.")
		return
	}
	if res.Link {
		if !s.Auth.SteppedUp(r.Context(), res.Session) {
			httpx.Fail(w, http.StatusForbidden, "step_up_required", "Please confirm your password and link again.")
			return
		}
		if err = s.OIDC.Link(r.Context(), res); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "oidc_failed", cleanMessage(err))
			return
		}
		s.Auth.Audit(r.Context(), "owner", "oidc_linked", nil)
		redirect(w, "/#/settings")
		return
	}
	if !s.OIDC.Allowed(r.Context(), res) {
		s.Auth.RecordLogin(r.Context(), "failed", s.meta(r))
		httpx.Fail(w, http.StatusForbidden, "not_linked", oidcauth.ErrDenied.Error())
		return
	}
	tok, err := s.Auth.StartSession(r.Context(), "oidc", s.meta(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setCookie(w, tok, 30*86400)
	redirect(w, "/")
}

// redirect answers with the address and no body, so a client that cannot read HTML is not confused.
func redirect(w http.ResponseWriter, to string) {
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusFound)
}
