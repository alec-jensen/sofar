package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/webhooks"
)

func (s *server) hookFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, webhooks.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, webhooks.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	default:
		s.fail(w, err)
	}
}

func (s *server) listWebhooks(w http.ResponseWriter, r *http.Request) {
	l, err := s.Webhooks.List(r.Context())
	if err != nil {
		s.hookFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l, "events": webhooks.Events})
}

// createWebhook adds an endpoint. It needs a recent password confirmation because it sends data out; the signing
// secret is shown once.
func (s *server) createWebhook(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string   `json:"name"`
		URL          string   `json:"url"`
		Events       []string `json:"events"`
		AllowPrivate bool     `json:"allow_private"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid webhook.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	secret, h, err := s.Webhooks.Create(r.Context(), in.Name, in.URL, in.Events, in.AllowPrivate)
	if err != nil {
		s.hookFail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "webhook_created", map[string]any{"id": h.ID, "name": h.Name})
	httpx.RespondStatus(w, http.StatusCreated, map[string]any{"secret": secret, "item": h, "note": "this is the only time the signing secret is shown."})
}

func (s *server) enableWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid request.")
		return
	}
	if err := s.Webhooks.SetEnabled(r.Context(), id, in.Enabled); err != nil {
		s.hookFail(w, err)
		return
	}
	s.listWebhooks(w, r)
}

func (s *server) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Webhooks.Delete(r.Context(), id); err != nil {
		s.hookFail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "webhook_deleted", map[string]any{"id": id})
	s.listWebhooks(w, r)
}

func (s *server) testWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	st, err := s.Webhooks.Test(r.Context(), id)
	if errors.Is(err, webhooks.ErrNotFound) {
		s.hookFail(w, err)
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "endpoint_failed", "The endpoint did not accept the test.")
		return
	}
	httpx.Respond(w, map[string]any{"ok": true, "status": st})
}

func (s *server) webhookDeliveries(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	l, err := s.Webhooks.Deliveries(r.Context(), id, n)
	if err != nil {
		s.hookFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) replayWebhook(w http.ResponseWriter, r *http.Request) {
	did, err := strconv.ParseInt(r.PathValue("delivery"), 10, 64)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
		return
	}
	if err = s.Webhooks.Replay(r.Context(), did); err != nil {
		s.hookFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}
