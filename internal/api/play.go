package api

import (
	"errors"
	"net/http"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/play"
)

func (s *server) playFail(w http.ResponseWriter, err error) {
	if errors.Is(err, play.ErrInvalid) {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
		return
	}
	s.fail(w, err)
}

func (s *server) getPlay(w http.ResponseWriter, r *http.Request) {
	o, err := s.Play.Get(r.Context())
	if err != nil {
		s.playFail(w, err)
		return
	}
	httpx.Respond(w, o)
}

func (s *server) putPlaySettings(w http.ResponseWriter, r *http.Request) {
	var in play.Settings
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid settings.")
		return
	}
	if _, err := s.Play.SetSettings(r.Context(), in); err != nil {
		s.playFail(w, err)
		return
	}
	s.getPlay(w, r)
}

func (s *server) resetPlay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if httpx.Decode(r, &in) != nil || !in.Confirm {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Resetting the grove deletes everything it has grown. Send confirm: true.")
		return
	}
	if err := s.Play.Reset(r.Context()); err != nil {
		s.playFail(w, err)
		return
	}
	s.getPlay(w, r)
}

// backfillPlay gives badges for what was done before the grove was turned on. It is asked for, once, and never grants growth.
func (s *server) backfillPlay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if httpx.Decode(r, &in) != nil || !in.Confirm {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send confirm: true to add the badges for earlier achievements.")
		return
	}
	got, err := s.Play.Backfill(r.Context())
	if errors.Is(err, play.ErrBackfilled) {
		httpx.Fail(w, http.StatusConflict, "already_done", "The badges for earlier achievements were already added, or the grove is off.")
		return
	}
	if err != nil {
		s.playFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"granted": append([]string{}, got...)})
}

func (s *server) settlePlay(w http.ResponseWriter, r *http.Request) {
	res, err := s.Play.Settle(r.Context())
	if err != nil {
		s.playFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"days": res.Days, "growth": res.Growth, "awards": append([]string{}, res.Awards...)})
}

func (s *server) playChallenge(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title string `json:"title"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid challenge.")
		return
	}
	q, err := s.Play.AddChallenge(r.Context(), in.Title)
	if err != nil {
		s.playFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, q)
}

func (s *server) playChallengeDone(w http.ResponseWriter, r *http.Request) {
	if err := s.Play.CompleteChallenge(r.Context(), r.PathValue("kind")); err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
		return
	}
	s.getPlay(w, r)
}

// playSeasonImage is the season recap as a picture to keep or share. It never has an amount in it.
func (s *server) playSeasonImage(w http.ResponseWriter, r *http.Request) {
	ym, err := civil.ParseYearMonth(r.PathValue("ym"))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Month must look like 2026-10.")
		return
	}
	if set, err := s.Play.GetSettings(r.Context()); err != nil || set.Level == play.LevelOff || !set.Components["recap"] {
		httpx.Fail(w, http.StatusNotFound, "not_found", "The season recap is off.")
		return
	}
	se, err := s.Play.Season(r.Context(), ym)
	if err != nil {
		s.playFail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	w.Write(se.SVG())
}

func (s *server) playSeason(w http.ResponseWriter, r *http.Request) {
	ym, err := civil.ParseYearMonth(r.PathValue("ym"))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Month must look like 2026-10.")
		return
	}
	if set, err := s.Play.GetSettings(r.Context()); err != nil || set.Level == play.LevelOff || !set.Components["recap"] {
		httpx.Fail(w, http.StatusNotFound, "not_found", "The season recap is off.")
		return
	}
	se, err := s.Play.Season(r.Context(), ym)
	if err != nil {
		s.playFail(w, err)
		return
	}
	httpx.Respond(w, se)
}
