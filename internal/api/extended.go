package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/debt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/networth"
	"github.com/alec-jensen/sofar/internal/softtargets"
	"github.com/alec-jensen/sofar/internal/tax"
	"github.com/alec-jensen/sofar/internal/trips"
)

func (s *server) extFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, networth.ErrNotFound), errors.Is(err, trips.ErrNotFound), errors.Is(err, tax.ErrNotFound), errors.Is(err, softtargets.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, networth.ErrInvalid), errors.Is(err, trips.ErrInvalid), errors.Is(err, tax.ErrInvalid), errors.Is(err, softtargets.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	default:
		s.fail(w, err)
	}
}

// ---- currency, net worth, assets, holdings ----

func (s *server) getCurrency(w http.ResponseWriter, r *http.Request) {
	httpx.Respond(w, map[string]any{"home_currency": s.FX.HomeCurrency(r.Context())})
}

func (s *server) putCurrency(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Home string `json:"home_currency"`
	}
	if httpx.Decode(r, &in) != nil || s.FX.SetHomeCurrency(r.Context(), in.Home) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "A currency is a three letter code like USD.")
		return
	}
	s.getCurrency(w, r)
}

func (s *server) netWorth(w http.ResponseWriter, r *http.Request) {
	ov, err := s.Networth.Overview(r.Context())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, ov)
}

func (s *server) netWorthHistory(w http.ResponseWriter, r *http.Request) {
	today := s.Networth.Now().In(s.Recompute.Home)
	to := civil.DateOf(today)
	from := to.AddDays(-89)
	var err error
	if v := r.URL.Query().Get("to"); v != "" {
		if to, err = civil.ParseDate(v); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Dates look like 2026-10-05.")
			return
		}
		from = to.AddDays(-89)
	}
	if v := r.URL.Query().Get("from"); v != "" {
		if from, err = civil.ParseDate(v); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Dates look like 2026-10-05.")
			return
		}
	}
	h, err := s.Networth.History(r.Context(), from, to)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"points": h})
}

func (s *server) listAssets(w http.ResponseWriter, r *http.Request) {
	a, err := s.Networth.Assets(r.Context())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": a})
}

func (s *server) createAsset(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		Category string `json:"category"`
		Currency string `json:"currency"`
		Value    int64  `json:"value"`
		On       string `json:"on"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid asset.")
		return
	}
	on := civil.DateOf(s.Networth.Now().In(s.Recompute.Home))
	if in.On != "" {
		d, err := civil.ParseDate(in.On)
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The date looks like 2026-10-05.")
			return
		}
		on = d
	}
	a, err := s.Networth.CreateAsset(r.Context(), in.Name, in.Kind, in.Category, in.Currency, money.Cents(in.Value), on)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, a)
}

func (s *server) valueAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Value int64  `json:"value"`
		On    string `json:"on"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid valuation.")
		return
	}
	on := civil.DateOf(s.Networth.Now().In(s.Recompute.Home))
	if in.On != "" {
		d, err := civil.ParseDate(in.On)
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The date looks like 2026-10-05.")
			return
		}
		on = d
	}
	if err := s.Networth.Value(r.Context(), id, money.Cents(in.Value), on); err != nil {
		s.extFail(w, err)
		return
	}
	a, err := s.Networth.GetAsset(r.Context(), id)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, a)
}

func (s *server) archiveAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Networth.ArchiveAsset(r.Context(), id); err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) listHoldings(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	p, err := s.Networth.Performance(r.Context(), id)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, p)
}

func (s *server) putHolding(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		SharesE6    int64  `json:"shares_e6"`
		MarketValue int64  `json:"market_value"`
		CostBasis   *int64 `json:"cost_basis"`
		PriceE4     *int64 `json:"price_e4"`
		AsOf        string `json:"as_of"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid holding.")
		return
	}
	asOf := civil.DateOf(s.Networth.Now().In(s.Recompute.Home))
	if in.AsOf != "" {
		d, err := civil.ParseDate(in.AsOf)
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The date looks like 2026-10-05.")
			return
		}
		asOf = d
	}
	h := networth.HoldingInput{AccountID: id, Symbol: r.PathValue("symbol"), SharesE6: in.SharesE6, MarketValue: money.Cents(in.MarketValue), PriceE4: in.PriceE4, AsOf: asOf, Source: "manual"}
	if in.CostBasis != nil {
		c := money.Cents(*in.CostBasis)
		h.CostBasis = &c
	}
	if err := s.Networth.SetHolding(r.Context(), h); err != nil {
		s.extFail(w, err)
		return
	}
	s.listHoldings(w, r)
}

func (s *server) deleteHolding(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Networth.DeleteHolding(r.Context(), id, r.PathValue("symbol")); err != nil {
		s.extFail(w, err)
		return
	}
	s.listHoldings(w, r)
}

// ---- debts and loans ----

type debtIn struct {
	Name       string `json:"name"`
	AccountID  string `json:"account_id"`
	APRBP      int    `json:"apr_bp"`
	Minimum    int64  `json:"minimum"`
	Balance    int64  `json:"balance"`
	Principal  int64  `json:"principal"`
	TermMonths int    `json:"term_months"`
	StartedOn  string `json:"started_on"`
	Priority   int    `json:"priority"`
}

func (in debtIn) input() networth.DebtInput {
	return networth.DebtInput{Name: in.Name, AccountID: in.AccountID, APRBP: in.APRBP, Minimum: money.Cents(in.Minimum), Balance: money.Cents(in.Balance), Principal: money.Cents(in.Principal),
		TermMonths: in.TermMonths, StartedOn: in.StartedOn, Priority: in.Priority}
}

func (s *server) listDebts(w http.ResponseWriter, r *http.Request) {
	d, err := s.Networth.Debts(r.Context(), r.URL.Query().Get("all") == "true")
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": d})
}

func (s *server) createDebt(w http.ResponseWriter, r *http.Request) {
	var in debtIn
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid debt.")
		return
	}
	d, err := s.Networth.CreateDebt(r.Context(), in.input())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, d)
}

func (s *server) updateDebt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in debtIn
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid debt.")
		return
	}
	d, err := s.Networth.UpdateDebt(r.Context(), id, in.input())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, d)
}

func (s *server) paidOffDebt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Networth.MarkPaidOff(r.Context(), id); err != nil {
		s.extFail(w, err)
		return
	}
	s.listDebts(w, r)
}

func (s *server) debtPlan(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	extra := int64(-1) // -1 means the debt payoff goal's monthly amount
	if v := q.Get("extra"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > 1e11 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Extra is an amount in cents, not negative.")
			return
		}
		extra = n
	}
	var order []string
	if v := q.Get("order"); v != "" {
		order = strings.Split(v, ",")
	}
	strategies := []string{"avalanche", "snowball"}
	if v := q.Get("strategy"); v != "" {
		strategies = []string{v}
	}
	var plans []debt.Plan
	for _, st := range strategies {
		p, err := s.Networth.Plan(r.Context(), debt.Strategy(st), money.Cents(extra), order)
		if err != nil {
			s.extFail(w, err)
			return
		}
		plans = append(plans, p)
	}
	httpx.Respond(w, map[string]any{"plans": plans, "goal_extra": s.Networth.GoalExtra(r.Context())})
}

func (s *server) loanSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	extra, err := strconv.ParseInt(orZero(r.URL.Query().Get("extra")), 10, 64)
	if !validID(w, id) || err != nil || extra < 0 || extra > 1e11 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Extra principal is an amount in cents, not negative.")
		return
	}
	l, err := s.Networth.LoanSchedule(r.Context(), id, money.Cents(extra))
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, l)
}

// ---- trips and travel ----

type tripIn struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
	StartsOn    string `json:"starts_on"`
	EndsOn      string `json:"ends_on"`
	Tag         string `json:"tag"`
	GoalID      string `json:"goal_id"`
	SoftTarget  int64  `json:"soft_target"`
	Currency    string `json:"currency"`
}

func (in tripIn) input() trips.Input {
	return trips.Input{Name: in.Name, Destination: in.Destination, StartsOn: in.StartsOn, EndsOn: in.EndsOn, Tag: in.Tag, GoalID: in.GoalID, SoftTarget: money.Cents(in.SoftTarget), Currency: in.Currency}
}

func (s *server) listTrips(w http.ResponseWriter, r *http.Request) {
	l, err := s.Trips.List(r.Context())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) createTrip(w http.ResponseWriter, r *http.Request) {
	var in tripIn
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid trip.")
		return
	}
	t, err := s.Trips.Create(r.Context(), in.input())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, t)
}

func (s *server) updateTrip(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in tripIn
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid trip.")
		return
	}
	t, err := s.Trips.Update(r.Context(), id, in.input())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, t)
}

func (s *server) archiveTrip(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Trips.Archive(r.Context(), id); err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) tripCandidates(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	c, err := s.Trips.Candidates(r.Context(), id)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"candidates": c})
}

func (s *server) tripApplyTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		IDs []string `json:"ids"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil || len(in.IDs) > 2000 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid request.")
		return
	}
	var res struct {
		changed, skipped int
		event            int64
	}
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) error {
		b, err := s.Trips.ApplyTag(ctx, tx, events.ActorUser, id, in.IDs)
		res.changed, res.skipped, res.event = b.Count, b.Skipped, b.EventID
		return err
	}) {
		return
	}
	out := map[string]any{"changed": res.changed, "skipped": res.skipped}
	if res.event != 0 {
		out["event_id"] = res.event
	}
	httpx.Respond(w, out)
}

func (s *server) tripReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	rep, err := s.Trips.Report(r.Context(), id)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, rep)
}

func (s *server) getTravel(w http.ResponseWriter, r *http.Request) {
	httpx.Respond(w, s.Trips.GetTravel(r.Context()))
}

func (s *server) putTravel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On       bool   `json:"on"`
		Zone     string `json:"zone"`
		Currency string `json:"currency"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid travel mode.")
		return
	}
	t, err := s.Trips.SetTravel(r.Context(), in.On, in.Zone, in.Currency)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, t)
}

// ---- tax ----

func (s *server) getTax(w http.ResponseWriter, r *http.Request) {
	st, err := s.Tax.Get(r.Context())
	if err != nil {
		s.extFail(w, err)
		return
	}
	up, _ := s.Tax.Upcoming(r.Context(), 30)
	httpx.Respond(w, map[string]any{"settings": st, "upcoming": up})
}

func (s *server) putTax(w http.ResponseWriter, r *http.Request) {
	var in tax.Settings
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid tax settings.")
		return
	}
	if _, err := s.Tax.Set(r.Context(), in); err != nil {
		s.extFail(w, err)
		return
	}
	s.getTax(w, r)
}

func (s *server) listMileage(w http.ResponseWriter, r *http.Request) {
	y, err := strconv.Atoi(orDefault(r.URL.Query().Get("year"), strconv.Itoa(s.Networth.Now().Year())))
	if err != nil || y < 2000 || y > 2200 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Give a year like 2026.")
		return
	}
	l, total, err := s.Tax.Mileage(r.Context(), y)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l, "total_tenths": total})
}

func (s *server) addMileage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Date        string `json:"date"`
		MilesTenths int    `json:"miles_tenths"`
		Purpose     string `json:"purpose"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid drive.")
		return
	}
	t, err := s.Tax.AddMileage(r.Context(), in.Date, in.MilesTenths, in.Purpose)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, t)
}

func (s *server) deleteMileage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Tax.DeleteMileage(r.Context(), id); err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) taxExport(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	y, err := strconv.Atoi(r.PathValue("year"))
	if err != nil || y < 2000 || y > 2200 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Give a year like 2026.")
		return
	}
	ex, err := s.Tax.YearEnd(r.Context(), y)
	if err != nil {
		s.extFail(w, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="sofar-tax-`+strconv.Itoa(y)+`.csv"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		ex.CSV(w)
		return
	}
	httpx.Respond(w, ex)
}

// ---- soft targets and pending ----

func (s *server) listSoftTargets(w http.ResponseWriter, r *http.Request) {
	l, err := s.SoftTargets.List(r.Context())
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) createSoftTarget(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Scope    string `json:"scope"`
		Ref      string `json:"ref"`
		Period   string `json:"period"`
		Amount   int64  `json:"amount"`
		AlertPct int    `json:"alert_pct"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid target.")
		return
	}
	t, err := s.SoftTargets.Create(r.Context(), in.Scope, in.Ref, in.Period, money.Cents(in.Amount), in.AlertPct)
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, t)
}

func (s *server) deleteSoftTarget(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.SoftTargets.Delete(r.Context(), id); err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) suggestSoftTarget(w http.ResponseWriter, r *http.Request) {
	v, err := s.SoftTargets.Suggest(r.Context(), r.URL.Query().Get("scope"), r.URL.Query().Get("ref"))
	if err != nil {
		s.extFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"suggested": v})
}

func (s *server) pendingStrip(w http.ResponseWriter, r *http.Request) {
	st, err := s.Pending.Strip(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, st)
}

func (s *server) putPendingSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DropDays int `json:"drop_days"`
	}
	if httpx.Decode(r, &in) != nil || s.Pending.SetDropDays(r.Context(), in.DropDays) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Keep a pending item for 1 to 60 days.")
		return
	}
	s.pendingStrip(w, r)
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
