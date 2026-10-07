package api

import (
	"net/http"

	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/reminders"
)

func (s *server) getNotifPrefs(w http.ResponseWriter, r *http.Request) {
	httpx.Respond(w, s.Reminders.GetPrefs(r.Context()))
}

func (s *server) putNotifPrefs(w http.ResponseWriter, r *http.Request) {
	var in reminders.Prefs
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid settings.")
		return
	}
	if err := s.Reminders.SetPrefs(r.Context(), in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Hours are 0 to 23 and away days 1 to 60.")
		return
	}
	httpx.Respond(w, s.Reminders.GetPrefs(r.Context()))
}
