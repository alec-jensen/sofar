package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/rules"
)

type ruleDTO struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Layer      string          `json:"layer"`
	Stage      string          `json:"stage"`
	Conditions rules.Condition `json:"conditions"`
	Actions    rules.Actions   `json:"actions"`
	Priority   int             `json:"priority"`
	Enabled    bool            `json:"enabled"`
	Provenance string          `json:"provenance"`
}

func toRuleDTO(r rules.Rule) ruleDTO {
	return ruleDTO{r.ID, r.Name, string(r.Layer), string(r.Stage), r.Conditions, r.Actions, r.Priority, r.Enabled, r.Provenance}
}

func (d ruleDTO) rule() rules.Rule {
	layer := rules.Layer(d.Layer)
	if layer == "" {
		layer = rules.LayerUser
	}
	return rules.Rule{ID: d.ID, Name: d.Name, Layer: layer, Stage: rules.Stage(d.Stage), Conditions: d.Conditions, Actions: d.Actions, Priority: d.Priority, Enabled: d.Enabled, Provenance: d.Provenance}
}

func (s *server) listRules(w http.ResponseWriter, r *http.Request) {
	all, err := s.Categorize.Rules.List(r.Context(), s.DB)
	if err != nil {
		s.fail(w, err)
		return
	}
	layer := r.URL.Query().Get("layer")
	out := []ruleDTO{}
	for _, x := range all {
		if layer == "" || string(x.Layer) == layer {
			out = append(out, toRuleDTO(x))
		}
	}
	httpx.Respond(w, map[string]any{"items": out})
}

func (s *server) createRule(w http.ResponseWriter, r *http.Request) {
	var in ruleDTO
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid rule.")
		return
	}
	in.Layer = "user" // rules made here are the user's own
	in.Enabled = true
	if in.Provenance == "" {
		in.Provenance = "user"
	}
	var made rules.Rule
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) (err error) {
		made, err = s.Categorize.Rules.Create(ctx, tx, in.rule(), "")
		return
	}) {
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, toRuleDTO(made))
}

func (s *server) patchRule(w http.ResponseWriter, r *http.Request) {
	var in ruleDTO
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid rule.")
		return
	}
	var out rules.Rule
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) (err error) {
		out, err = s.Categorize.Rules.Update(ctx, tx, r.PathValue("id"), in.rule())
		return
	}) {
		return
	}
	httpx.Respond(w, toRuleDTO(out))
}

func (s *server) setRuleEnabled(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid request.")
		return
	}
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) error {
		return s.Categorize.Rules.SetEnabled(ctx, tx, r.PathValue("id"), in.Enabled)
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) archiveRule(w http.ResponseWriter, r *http.Request) {
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) error {
		return s.Categorize.Rules.Archive(ctx, tx, r.PathValue("id"))
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

// previewRule says how many existing transactions a candidate rule would match,
// with a sample, and what it would change (backtest). It writes nothing.
func (s *server) previewRule(w http.ResponseWriter, r *http.Request) {
	var in ruleDTO
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid rule.")
		return
	}
	in.Enabled = true
	total, sample, err := s.Categorize.Preview(r.Context(), in.rule(), 8)
	if err != nil {
		s.fail(w, err)
		return
	}
	changes, err := s.Categorize.Backtest(r.Context(), in.rule(), "")
	if err != nil {
		s.fail(w, err)
		return
	}
	matches := []map[string]any{}
	for _, m := range sample {
		matches = append(matches, map[string]any{"txn_id": m.TxnID, "date": m.Date.String(), "description": m.Description, "amount": m.Amount, "category": ptr(m.Category), "reviewed": m.Reviewed})
	}
	chs := []map[string]any{}
	reviewed := 0
	for i, c := range changes {
		if c.Reviewed {
			reviewed++
		}
		if i < 8 {
			chs = append(chs, map[string]any{"txn_id": c.TxnID, "date": c.Date.String(), "description": c.Description, "from": ptr(c.From), "to": ptr(c.To), "reviewed": c.Reviewed})
		}
	}
	httpx.Respond(w, map[string]any{"matches": total, "sample": matches, "changes": len(changes), "changes_reviewed": reviewed, "changes_sample": chs})
}

// applyRuleToPast sets the category on every existing match, as one undoable event.
func (s *server) applyRuleToPast(w http.ResponseWriter, r *http.Request) {
	var in ruleDTO
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid rule.")
		return
	}
	in.Enabled = true
	var id int64
	var n int
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) error {
		e, c, err := s.Categorize.ApplyToPast(ctx, tx, "user", in.rule())
		id, n = e.ID, c
		return err
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"event_id": id, "changed": n})
}

// explainTransaction is the rules debugger: every rule, why it matched or not.
func (s *server) explainTransaction(w http.ResponseWriter, r *http.Request) {
	d, err := s.Categorize.Explain(r.Context(), r.PathValue("txn"))
	if err != nil {
		s.fail(w, err)
		return
	}
	steps := []map[string]any{}
	for _, st := range d.Trace.Steps {
		won := st.Won
		if won == nil {
			won = []string{}
		}
		steps = append(steps, map[string]any{"rule_id": st.RuleID, "name": st.Name, "layer": string(st.Layer), "stage": string(st.Stage), "matched": st.Matched, "reason": st.Reason, "skipped": st.Skipped, "won": won})
	}
	httpx.Respond(w, map[string]any{"category": ptr(d.Result.Category), "winners": d.Result.Winners, "steps": steps})
}

// rulesHealth lists rules with their issues (shadowed, conflicting, stale, low precision).
func (s *server) rulesHealth(w http.ResponseWriter, r *http.Request) {
	hs, err := s.Categorize.Health(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	out := []map[string]any{}
	for _, h := range hs {
		is := h.Issues
		if is == nil {
			is = []string{}
		}
		out = append(out, map[string]any{"rule_id": h.RuleID, "name": h.Name, "layer": string(h.Layer), "matches": h.Matches, "wins": h.Wins, "hits": h.Hits, "accepted": h.Accepted, "corrected": h.Corrected, "issues": is})
	}
	httpx.Respond(w, map[string]any{"items": out})
}

// categorizationAccuracy is the first-pass report: how often the suggestion was accepted.
func (s *server) categorizationAccuracy(w http.ResponseWriter, r *http.Request) {
	ev, err := s.Categorize.Evaluate(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	by := map[string]any{}
	for k, v := range ev.BySource {
		by[k] = map[string]int{"n": v.N, "accepted": v.Accepted}
	}
	trend := []map[string]any{}
	for _, t := range ev.Trend {
		trend = append(trend, map[string]any{"week": t.Week, "n": t.N, "accepted": t.Accepted})
	}
	worst := []map[string]any{}
	for _, m := range ev.WorstMerchants {
		worst = append(worst, map[string]any{"merchant": strings.TrimSpace(m.Key), "n": m.N, "wrong": m.Wrong})
	}
	httpx.Respond(w, map[string]any{"total": ev.Total, "accepted": ev.Accepted, "first_pass": ev.FirstPassAccuracy(), "by_source": by, "trend": trend, "worst_merchants": worst})
}

var _ = categorize.ErrInvalid
