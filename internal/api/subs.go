package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/subs"
)

func (s *server) subsFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, subs.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, subs.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	default:
		s.fail(w, err)
	}
}

func (s *server) subsOverview(w http.ResponseWriter, r *http.Request) {
	days := 60
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 400 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Days is 1 to 400.")
			return
		}
		days = n
	}
	ov, err := s.Subs.Overview(r.Context(), days)
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.Respond(w, ov)
}

func (s *server) listTrials(w http.ResponseWriter, r *http.Request) {
	ts, err := s.Subs.Trials(r.Context(), r.URL.Query().Get("all") == "true")
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": ts})
}

func (s *server) detectTrials(w http.ResponseWriter, r *http.Request) {
	cs, err := s.Subs.DetectTrials(r.Context())
	if err != nil {
		s.subsFail(w, err)
		return
	}
	if cs == nil {
		cs = []subs.TrialCandidate{}
	}
	httpx.Respond(w, map[string]any{"candidates": cs})
}

func (s *server) createTrial(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string `json:"name"`
		StartedOn  string `json:"started_on"`
		ConvertsOn string `json:"converts_on"`
		Amount     int64  `json:"amount"`
		Detected   bool   `json:"detected"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid trial.")
		return
	}
	st, e1 := civil.ParseDate(in.StartedOn)
	cv, e2 := civil.ParseDate(in.ConvertsOn)
	if e1 != nil || e2 != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Dates look like 2026-10-05.")
		return
	}
	t, err := s.Subs.CreateTrial(r.Context(), subs.TrialInput{Name: in.Name, StartedOn: st, ConvertsOn: cv, Amount: money.Cents(in.Amount), Detected: in.Detected})
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, t)
}

func (s *server) setTrialState(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		State string `json:"state"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid state.")
		return
	}
	if err := s.Subs.SetTrialState(r.Context(), id, in.State); err != nil {
		s.subsFail(w, err)
		return
	}
	s.listTrials(w, r)
}

func (s *server) listCancellations(w http.ResponseWriter, r *http.Request) {
	cs, err := s.Subs.Cancellations(r.Context())
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": cs})
}

func (s *server) createCancellation(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string `json:"name"`
		ItemID      string `json:"item_id"`
		CancelledOn string `json:"cancelled_on"`
		Note        string `json:"note"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid cancellation.")
		return
	}
	on, err := civil.ParseDate(in.CancelledOn)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The date looks like 2026-10-05.")
		return
	}
	c, err := s.Subs.Cancel(r.Context(), in.Name, in.ItemID, in.Note, on)
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, c)
}

func (s *server) closeCancellation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Subs.CloseCancellation(r.Context(), id); err != nil {
		s.subsFail(w, err)
		return
	}
	s.listCancellations(w, r)
}

func (s *server) checkCancellations(w http.ResponseWriter, r *http.Request) {
	if err := s.Subs.Check(r.Context()); err != nil {
		s.subsFail(w, err)
		return
	}
	s.listCancellations(w, r)
}

func (s *server) listGuides(w http.ResponseWriter, r *http.Request) {
	g, err := s.Subs.Guides(r.Context())
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": g})
}

func (s *server) putGuide(w http.ResponseWriter, r *http.Request) {
	var in subs.Guide
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid guide.")
		return
	}
	in.Name = r.PathValue("name")
	if err := s.Subs.SaveGuide(r.Context(), in); err != nil {
		s.subsFail(w, err)
		return
	}
	s.listGuides(w, r)
}

func (s *server) deleteGuide(w http.ResponseWriter, r *http.Request) {
	if err := s.Subs.DeleteGuide(r.Context(), r.PathValue("name")); err != nil {
		s.subsFail(w, err)
		return
	}
	s.listGuides(w, r)
}

func (s *server) negotiationToolkit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string `json:"name"`
		Old     int64  `json:"old_amount"`
		Current int64  `json:"current_amount"`
		Ask     int64  `json:"ask_amount"`
		Since   string `json:"customer_since"`
	}
	if httpx.Decode(r, &in) != nil || in.Name == "" || len(in.Name) > 80 || in.Old < 0 || in.Current <= 0 || in.Ask < 0 || len(in.Since) > 20 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the bill's name, what it was and what it is now.")
		return
	}
	httpx.Respond(w, subs.BuildToolkit(in.Name, money.Cents(in.Old), money.Cents(in.Current), money.Cents(in.Ask), in.Since))
}

func (s *server) listNegotiations(w http.ResponseWriter, r *http.Request) {
	n, err := s.Subs.Negotiations(r.Context())
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.Respond(w, n)
}

func (s *server) startNegotiation(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string `json:"name"`
		ItemID string `json:"item_id"`
		Old    int64  `json:"old_amount"`
		Asked  int64  `json:"asked_amount"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid negotiation.")
		return
	}
	n, err := s.Subs.StartNegotiation(r.Context(), in.Name, in.ItemID, money.Cents(in.Old), money.Cents(in.Asked))
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, n)
}

func (s *server) closeNegotiation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Outcome string `json:"outcome"`
		New     int64  `json:"new_amount"`
		Note    string `json:"note"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid outcome.")
		return
	}
	n, err := s.Subs.CloseNegotiation(r.Context(), id, in.Outcome, money.Cents(in.New), in.Note)
	if err != nil {
		s.subsFail(w, err)
		return
	}
	httpx.Respond(w, n)
}

// goalProjection shows when a goal finishes, and with a what-if extra amount or lump sum. It changes nothing.
func (s *server) goalProjection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	extra, e1 := strconv.ParseInt(orZero(r.URL.Query().Get("extra")), 10, 64)
	lump, e2 := strconv.ParseInt(orZero(r.URL.Query().Get("lump")), 10, 64)
	if !validID(w, id) || e1 != nil || e2 != nil || extra < 0 || lump < 0 || extra > 1e9 || lump > 1e11 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Extra and lump are amounts in cents, not negative.")
		return
	}
	ym := s.currentMonth()
	st, have, err := s.freshState(r.Context(), ym)
	if err != nil {
		s.fail(w, err)
		return
	}
	g, err := s.Budget.GetGoal(r.Context(), s.DB, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var bal money.Cents
	if have {
		bal = st.Envelopes[budget.Goal(g.ID)]
	}
	p, ok := g.Project(ym, bal, money.Cents(extra), money.Cents(lump))
	if !ok {
		httpx.Fail(w, http.StatusUnprocessableEntity, "no_projection", "That goal has no target in force.")
		return
	}
	httpx.Respond(w, p)
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}
