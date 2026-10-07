package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/alec-jensen/sofar/internal/cashflow"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recompute"
)

type dayDTO struct {
	Date     string `json:"date"`
	Expected int64  `json:"expected"`
	Low      int64  `json:"low"`
	High     int64  `json:"high"`
}

type flowDTO struct {
	Date   string `json:"date"`
	Amount int64  `json:"amount"`
	Label  string `json:"label"`
	Kind   string `json:"kind"`
}

// timeline is the projected cash for the next 60 to 90 days (S19.1).
func (s *server) timeline(w http.ResponseWriter, r *http.Request) {
	days := 60
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 7 || n > 120 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "days is 7 to 120.")
			return
		}
		days = n
	}
	l, res, err := s.Cash.Timeline(r.Context(), s.DB, days)
	if err != nil {
		s.fail(w, err)
		return
	}
	ds := make([]dayDTO, 0, len(res.Days))
	for _, d := range res.Days {
		ds = append(ds, dayDTO{d.Date.String(), int64(d.Expected), int64(d.Low), int64(d.High)})
	}
	fs := []flowDTO{}
	for _, f := range l.Input.Flows {
		fs = append(fs, flowDTO{f.Date.String(), int64(f.Amount), f.Label, f.Kind})
	}
	missing := l.Missing
	if missing == nil {
		missing = []string{}
	}
	out := map[string]any{"start": int64(l.Input.Start), "from": l.Input.From.String(), "buffer": int64(l.Input.Buffer), "days": ds, "flows": fs, "missing_balances": missing, "shortfall": nil}
	if sf := res.Shortfall; sf != nil {
		out["shortfall"] = map[string]any{"date": sf.Date.String(), "short": int64(sf.Short), "cause": sf.Cause, "sure": sf.Sure}
	}
	httpx.Respond(w, out)
}

type cardDTO struct {
	AccountID        string  `json:"account_id"`
	Name             string  `json:"name"`
	StatementBalance int64   `json:"statement_balance"`
	CurrentBalance   int64   `json:"current_balance"`
	MinDue           int64   `json:"min_due"`
	DueDate          *string `json:"due_date"`
	Limit            *int64  `json:"credit_limit"`
	Utilization      *int    `json:"utilization_bp"`
}

func (s *server) listCards(w http.ResponseWriter, r *http.Request) {
	cs, err := s.Cash.Cards(r.Context(), s.DB)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := []cardDTO{}
	for _, c := range cs {
		d := cardDTO{AccountID: c.AccountID, Name: c.Name, StatementBalance: int64(c.StatementBalance), CurrentBalance: int64(c.CurrentBalance), MinDue: int64(c.MinDue)}
		if c.DueDate != nil {
			x := c.DueDate.String()
			d.DueDate = &x
		}
		if c.Limit != nil {
			x := int64(*c.Limit)
			d.Limit = &x
		}
		if bp, ok := c.Utilization(); ok {
			d.Utilization = &bp
		}
		out = append(out, d)
	}
	httpx.Respond(w, map[string]any{"items": out})
}

func (s *server) putCard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		StatementBalance int64   `json:"statement_balance"`
		CurrentBalance   int64   `json:"current_balance"`
		MinDue           int64   `json:"min_due"`
		DueDate          *string `json:"due_date"`
		Limit            *int64  `json:"credit_limit"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid card details.")
		return
	}
	c := cashflow.Card{AccountID: r.PathValue("id"), StatementBalance: money.Cents(in.StatementBalance), CurrentBalance: money.Cents(in.CurrentBalance), MinDue: money.Cents(in.MinDue)}
	if in.DueDate != nil {
		d, err := civil.ParseDate(*in.DueDate)
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "due_date must look like 2026-10-05.")
			return
		}
		c.DueDate = &d
	}
	if in.Limit != nil {
		if *in.Limit <= 0 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The limit is positive.")
			return
		}
		l := money.Cents(*in.Limit)
		c.Limit = &l
	}
	if err := s.Cash.SetCard(r.Context(), c); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "That is not a credit card account.")
			return
		}
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Balances cannot be negative.")
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) putBuffer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Buffer int64 `json:"buffer"`
	}
	if httpx.Decode(r, &in) != nil || s.Cash.SetBuffer(r.Context(), money.Cents(in.Buffer)) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The buffer is a non-negative amount in cents.")
		return
	}
	httpx.Respond(w, map[string]any{"buffer": in.Buffer})
}

type scenarioIn struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Amount int64  `json:"amount"`
	Offset int    `json:"offset"`
}

// runScenarios compares what-ifs side by side. It writes nothing.
func (s *server) runScenarios(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Months    int          `json:"months"`
		Scenarios []scenarioIn `json:"scenarios"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid scenarios.")
		return
	}
	if in.Months == 0 {
		in.Months = 12
	}
	var list []recompute.Scenario
	for _, x := range in.Scenarios {
		switch x.Kind {
		case recompute.ScenarioLoseIncome, recompute.ScenarioRaise, recompute.ScenarioNewBill, recompute.ScenarioBigPurchase, recompute.ScenarioExtraPaycheck:
		default:
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Unknown scenario kind.")
			return
		}
		name := x.Name
		if name == "" {
			name = x.Kind
		}
		list = append(list, recompute.Scenario{Name: name, Kind: x.Kind, Amount: money.Cents(x.Amount), Offset: x.Offset})
	}
	if _, err := s.Recompute.Recompute(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	res, err := s.Recompute.Scenarios(r.Context(), in.Months, list)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Check the number of months (1 to 24), the start month, and that there are at most six scenarios.")
		return
	}
	out := []map[string]any{}
	for _, sr := range res {
		ms := []map[string]any{}
		for _, m := range sr.Months {
			ms = append(ms, map[string]any{"month": m.Month.String(), "plan": int64(m.Plan), "spend_base": int64(m.SpendBase), "spend_left": int64(m.SpendLeft), "uncategorized": int64(m.Pot), "savings": int64(m.Savings), "ef": int64(m.EF), "overspend": int64(m.Overspend)})
		}
		out = append(out, map[string]any{"name": sr.Name, "months": ms})
	}
	httpx.Respond(w, map[string]any{"results": out})
}

var _ = context.Background
