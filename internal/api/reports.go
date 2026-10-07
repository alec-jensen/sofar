package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/reports"
)

func (s *server) repFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, reports.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, reports.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	default:
		s.fail(w, err)
	}
}

func specFromQuery(r *http.Request) reports.Spec {
	q := r.URL.Query()
	sp := reports.Spec{Metric: q.Get("metric"), GroupBy: q.Get("group_by"), From: q.Get("from"), To: q.Get("to"), Query: q.Get("q")}
	if v := q.Get("limit"); v != "" {
		sp.Limit, _ = strconv.Atoi(v)
	}
	return sp
}

func (s *server) runReport(w http.ResponseWriter, r *http.Request) {
	res, err := s.Reports.Run(r.Context(), specFromQuery(r))
	if err != nil {
		s.repFail(w, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="sofar-report.csv"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		res.CSV(w)
		return
	}
	httpx.Respond(w, res)
}

func (s *server) reportPresets(w http.ResponseWriter, r *http.Request) {
	httpx.Respond(w, map[string]any{"items": reports.Presets()})
}

func (s *server) rangeParams(w http.ResponseWriter, r *http.Request) (civil.YearMonth, civil.YearMonth, bool) {
	cur := s.currentMonth()
	from, to := cur.AddMonths(-5), cur
	var err error
	if v := r.URL.Query().Get("to"); v != "" {
		if to, err = civil.ParseYearMonth(v); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Months look like 2026-10.")
			return from, to, false
		}
		from = to.AddMonths(-5)
	}
	if v := r.URL.Query().Get("from"); v != "" {
		if from, err = civil.ParseYearMonth(v); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Months look like 2026-10.")
			return from, to, false
		}
	}
	return from, to, true
}

func (s *server) planHistory(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.rangeParams(w, r)
	if !ok {
		return
	}
	h, err := s.Reports.PlanHistory(r.Context(), from, to)
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"months": h})
}

func (s *server) reportFlow(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.rangeParams(w, r)
	if !ok {
		return
	}
	f, err := s.Reports.Flow(r.Context(), from, to)
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"months": f})
}

func (s *server) reportSankey(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.rangeParams(w, r)
	if !ok {
		return
	}
	sk, err := s.Reports.Sankey(r.Context(), from, to)
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, sk)
}

func (s *server) reportPace(w http.ResponseWriter, r *http.Request) {
	p, err := s.Reports.Pace(r.Context())
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"days": p})
}

func (s *server) listSavedReports(w http.ResponseWriter, r *http.Request) {
	l, err := s.Reports.SavedReports(r.Context())
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) createSavedReport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string       `json:"name"`
		Spec reports.Spec `json:"spec"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid report.")
		return
	}
	v, err := s.Reports.SaveReport(r.Context(), in.Name, in.Spec)
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, v)
}

func (s *server) runSavedReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	res, err := s.Reports.RunSaved(r.Context(), id)
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, res)
}

func (s *server) deleteSavedReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Reports.DeleteSaved(r.Context(), id); err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) getDashboard(w http.ResponseWriter, r *http.Request) {
	l, err := s.Reports.Layout(r.Context())
	if err != nil {
		s.repFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"cards": l, "kinds": reports.CardKinds})
}

func (s *server) putDashboard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Cards []reports.Card `json:"cards"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid dashboard.")
		return
	}
	if err := s.Reports.SetLayout(r.Context(), in.Cards); err != nil {
		s.repFail(w, err)
		return
	}
	s.getDashboard(w, r)
}

// glance is the read-only feed for dashboards and automation that cannot use PWA widgets: the hero number, the
// per-day figure and how many transactions wait for a look. It takes no input and changes nothing.
func (s *server) glance(w http.ResponseWriter, r *http.Request) {
	ym := s.currentMonth()
	st, ok, err := s.freshState(r.Context(), ym)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := map[string]any{"month": ym.String(), "has_data": ok, "spend_left": int64(0), "per_day": int64(0), "last_day_extra": int64(0), "review_count": 0, "learning": false}
	if ok {
		out["spend_left"], out["per_day"], out["last_day_extra"], out["learning"] = int64(st.SpendLeft), int64(st.PerDay), int64(st.LastDayExtra), st.Learning
	}
	page, err := s.Ledger.View(r.Context(), ledger.Filter{Month: &ym})
	if err != nil {
		s.fail(w, err)
		return
	}
	n := 0
	for _, t := range page.Items {
		if !t.Pending && t.ReviewedAt == nil {
			n++
		}
	}
	out["review_count"] = n
	httpx.Respond(w, out)
}
