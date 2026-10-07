package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
	"github.com/alec-jensen/sofar/internal/syncer"
)

type connectionDTO struct {
	ID             string  `json:"id"`
	Provider       string  `json:"provider"`
	Status         string  `json:"status"`
	LastOK         *string `json:"last_ok_at"`
	LastError      string  `json:"last_error"`
	WindowDays     int     `json:"window_days"`
	BackfillActive bool    `json:"backfill_in_progress"`
	Stale          bool    `json:"stale"`
	NeedsReclaim   bool    `json:"needs_reclaim"`
	CreatedAt      string  `json:"created_at"`
	RequestsToday  int     `json:"requests_remaining"`
	NextManualSync *string `json:"next_manual_sync"`
	ManualUsed     int     `json:"manual_used_today"`
	ManualCap      int     `json:"manual_cap"`
}

func (s *server) syncOff(w http.ResponseWriter) bool {
	if s.Syncer == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "sync_unavailable", "Bank sync is not set up on this server.")
		return true
	}
	return false
}

func (s *server) connectionDTO(ctx context.Context, c syncer.Connection, st syncer.ManualStatus, stale bool) connectionDTO {
	d := connectionDTO{ID: c.ID, Provider: "simplefin", Status: c.Status, LastError: c.LastError, WindowDays: c.WindowDays, BackfillActive: !c.BackfillDone,
		Stale: stale, NeedsReclaim: c.Status == "auth_failed", CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339), ManualUsed: st.UsedToday, ManualCap: st.Cap}
	if c.LastOK != nil {
		t := c.LastOK.UTC().Format(time.RFC3339)
		d.LastOK = &t
	}
	if !st.Allowed && !st.NextAllowed.IsZero() {
		t := st.NextAllowed.UTC().Format(time.RFC3339)
		d.NextManualSync = &t
	}
	if rem, err := s.Syncer.Budget.Remaining(ctx, c.BudgetKey); err == nil {
		d.RequestsToday = rem
	}
	return d
}

// listConnections never includes the access URL: it cannot, because the
// service never hands it out.
func (s *server) listConnections(w http.ResponseWriter, r *http.Request) {
	if s.syncOff(w) {
		return
	}
	cs, err := s.Syncer.List(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	st, err := s.Syncer.ManualStatus(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	stale, _ := s.Syncer.Stale(r.Context())
	items := []connectionDTO{}
	for _, c := range cs {
		items = append(items, s.connectionDTO(r.Context(), c, st, stale))
	}
	httpx.Respond(w, map[string]any{"items": items})
}

func (s *server) claimSimplefin(w http.ResponseWriter, r *http.Request) {
	if s.syncOff(w) {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if httpx.Decode(r, &in) != nil || in.Token == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Paste the setup token from SimpleFIN Bridge.")
		return
	}
	c, err := s.Syncer.Connect(r.Context(), in.Token)
	switch {
	case errors.Is(err, simplefin.ErrBadToken):
		httpx.Fail(w, http.StatusBadRequest, "bad_token", "That does not look like a setup token. Copy the whole token from SimpleFIN Bridge.")
		return
	case errors.Is(err, simplefin.ErrTokenUsed):
		httpx.Fail(w, http.StatusBadRequest, "token_used", "This setup token was already used or has expired. Create a new one in SimpleFIN Bridge.")
		return
	case errors.Is(err, simplefin.ErrHost):
		httpx.Fail(w, http.StatusBadRequest, "host_not_allowed", "sofar only connects to SimpleFIN Bridge. For a self-hosted bridge, add its host to SIMPLEFIN_ALLOWED_HOSTS.")
		return
	case err != nil:
		s.Log.Error().Msg("claiming a setup token failed")
		httpx.Fail(w, http.StatusBadGateway, "bridge_unreachable", "The bank bridge could not be reached. Try again shortly.")
		return
	}
	st, _ := s.Syncer.ManualStatus(r.Context())
	httpx.RespondStatus(w, http.StatusCreated, s.connectionDTO(r.Context(), c, st, false))
}

func (s *server) deleteConnection(w http.ResponseWriter, r *http.Request) {
	if s.syncOff(w) {
		return
	}
	if err := s.Syncer.Disconnect(r.Context(), r.PathValue("id")); err != nil {
		if errors.Is(err, syncer.ErrNotConnected) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
			return
		}
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

// syncNow is a manual sync, within the cooldown and the daily cap. The answer
// says when the next one is allowed (the bank updates about once a day).
func (s *server) syncNow(w http.ResponseWriter, r *http.Request) {
	if s.syncOff(w) {
		return
	}
	var empty struct{}
	if httpx.Decode(r, &empty) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid request.")
		return
	}
	res, st, err := s.Syncer.Manual(r.Context())
	next := func() *string {
		if st.NextAllowed.IsZero() {
			return nil
		}
		t := st.NextAllowed.UTC().Format(time.RFC3339)
		return &t
	}
	switch {
	case errors.Is(err, syncer.ErrNotConnected):
		httpx.Fail(w, http.StatusConflict, "not_connected", "Connect SimpleFIN first.")
		return
	case errors.Is(err, syncer.ErrCooldown), errors.Is(err, syncer.ErrDailyCap):
		code, msg := "cooldown", "A sync ran a moment ago. Bank data updates about once a day."
		if errors.Is(err, syncer.ErrDailyCap) {
			code, msg = "daily_cap", "The manual syncs for today are used. Scheduled syncs continue."
		}
		w.Header().Set("Retry-After", "3600")
		httpx.Fail(w, http.StatusTooManyRequests, code, msg)
		return
	case errors.Is(err, provider.ErrPaused), errors.Is(err, provider.ErrBudget):
		httpx.Fail(w, http.StatusTooManyRequests, "paused", "Syncing is paused to stay within the bridge's limits. It resumes on its own.")
		return
	case err != nil:
		var pe provider.ProviderError
		if errors.As(err, &pe) && pe.Kind == provider.KindAuth {
			httpx.Fail(w, http.StatusConflict, "needs_reclaim", "The bank bridge no longer accepts this connection. Create a new setup token and connect again.")
			return
		}
		s.Log.Error().Msg("manual sync failed")
		httpx.Fail(w, http.StatusBadGateway, "sync_failed", "The sync could not finish. Try again shortly.")
		return
	}
	httpx.Respond(w, map[string]any{"inserted": res.Inserted, "updated": res.Updated, "next_manual_sync": next()})
}

var _ = sql.ErrNoRows
