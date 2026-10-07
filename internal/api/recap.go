package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/recap"
	"github.com/alec-jensen/sofar/internal/recompute"
)

func (s *server) monthParam(w http.ResponseWriter, r *http.Request) (civil.YearMonth, bool) {
	ym, err := civil.ParseYearMonth(r.PathValue("ym"))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Month must look like 2026-10.")
		return ym, false
	}
	return ym, true
}

// asOf shows a month as it was at a past time and how it differs from now.
func (s *server) asOf(w http.ResponseWriter, r *http.Request) {
	ym, ok := s.monthParam(w, r)
	if !ok {
		return
	}
	raw := r.URL.Query().Get("at")
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		d, derr := civil.ParseDate(raw)
		if derr != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Give a time like 2026-10-05T12:00:00Z or a date like 2026-10-05.")
			return
		}
		// a date means the end of that day at home
		at = time.Date(d.Y, d.M, d.D, 23, 59, 59, 0, s.Recompute.Home)
	}
	then, err := s.Recompute.AsOf(r.Context(), ym, at)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "no_such_time", cleanMessage(err))
		return
	}
	out := map[string]any{"at": at, "then": then}
	if now, err := s.Recompute.GetSnapshot(r.Context(), s.DB, ym); err == nil {
		out["now"] = now.State
		changes := recompute.Diff(then, now.State)
		if changes == nil {
			changes = []recompute.Change{}
		}
		out["changes"] = changes
	}
	httpx.Respond(w, out)
}

func (s *server) monthRecap(w http.ResponseWriter, r *http.Request) {
	ym, ok := s.monthParam(w, r)
	if !ok {
		return
	}
	rc, err := s.Recap.Month(r.Context(), ym)
	if errors.Is(err, recap.ErrNoData) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "There is nothing to recap for that month yet.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, rc)
}

func (s *server) monthRecapImage(w http.ResponseWriter, r *http.Request) {
	ym, ok := s.monthParam(w, r)
	if !ok {
		return
	}
	rc, err := s.Recap.Month(r.Context(), ym)
	if errors.Is(err, recap.ErrNoData) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "There is nothing to recap for that month yet.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	names := map[string]string{}
	if rows, err := s.DB.QueryContext(r.Context(), `SELECT id, name FROM categories`); err == nil {
		for rows.Next() {
			var id, n string
			rows.Scan(&id, &n)
			names[id] = n
		}
		rows.Close()
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	w.Write(rc.SVG(func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}))
}

func (s *server) yearReview(w http.ResponseWriter, r *http.Request) {
	y, err := strconv.Atoi(r.PathValue("year"))
	if err != nil || y < 2000 || y > 2200 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Give a year like 2026.")
		return
	}
	rv, err := s.Recap.Year(r.Context(), y)
	if errors.Is(err, recap.ErrNoData) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "There is no data for that year yet.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, rv)
}
