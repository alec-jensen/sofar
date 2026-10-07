package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/alec-jensen/sofar/internal/assistant"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/rules"
)

func (s *server) aiFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assistant.ErrOff):
		httpx.Fail(w, http.StatusForbidden, "assistant_off", "The assistant is off. Turn it on in settings and nothing is sent anywhere until you do.")
	case errors.Is(err, assistant.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	case errors.Is(err, assistant.ErrModel):
		httpx.Fail(w, http.StatusBadGateway, "model_failed", "The model did not give a usable answer.")
	default:
		s.fail(w, err)
	}
}

func (s *server) getAssistant(w http.ResponseWriter, r *http.Request) {
	var tools []map[string]any
	for _, t := range s.Assistant.Tools {
		tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "detail": t.Detail, "write": t.Write})
	}
	httpx.Respond(w, map[string]any{"settings": s.Assistant.Get(r.Context()), "tools": tools})
}

func (s *server) putAssistant(w http.ResponseWriter, r *http.Request) {
	var in assistant.SetInput
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid settings.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	if _, err := s.Assistant.Set(r.Context(), in); err != nil {
		s.aiFail(w, err)
		return
	}
	s.getAssistant(w, r)
}

func (s *server) assistantAudit(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	l, err := s.Assistant.Audit(r.Context(), n)
	if err != nil {
		s.aiFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) assistantAsk(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Question string `json:"question"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Ask a question.")
		return
	}
	a, err := s.Assistant.Ask(r.Context(), in.Question)
	if err != nil {
		s.aiFail(w, err)
		return
	}
	if a.Tools == nil {
		a.Tools = []string{}
	}
	httpx.Respond(w, a)
}

// assistantSearch turns a plain sentence into the search language and runs it here; the results never go to the model.
func (s *server) assistantSearch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if httpx.Decode(r, &in) != nil || strings.TrimSpace(in.Text) == "" || len(in.Text) > 500 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Say what to find.")
		return
	}
	reply, err := s.Assistant.Complete(r.Context(), "search", `turn the request into one search query using this language: free words, amount:>50, amount:10..50, date:2026-10, date:lastmonth, date:7d, category:groceries, tag:trip, merchant:kroger, is:unreviewed, is:income, is:expense, -term to exclude. reply with the query only, no explanation.`, in.Text)
	if err != nil {
		s.aiFail(w, err)
		return
	}
	q := strings.TrimSpace(strings.Trim(reply, "`\"\n "))
	if len(q) > 500 {
		q = q[:500]
	}
	res, err := s.Search.Find(r.Context(), q, "", 30)
	if err != nil {
		s.searchFail(w, err)
		return
	}
	items := make([]txnDTO, 0, len(res.Items))
	for _, t := range res.Items {
		items = append(items, toTxnDTO(t))
	}
	httpx.Respond(w, map[string]any{"query": q, "items": items, "count": res.Count, "warnings": append([]string{}, res.Warnings...)})
}

// assistantRuleDraft asks the model for a rule and returns it as a preview with what it would match. It never saves.
func (s *server) assistantRuleDraft(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if httpx.Decode(r, &in) != nil || strings.TrimSpace(in.Text) == "" || len(in.Text) > 500 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Describe the rule.")
		return
	}
	reply, err := s.Assistant.Complete(r.Context(), "rule_draft", `write one categorization rule as json: {"name":"...","conditions":{"field":"merchant|description|amount|account","op":"contains|equals|gt|lt","value":"..."},"actions":{"category":"<category id>","tags":["..."]}}. reply with the json only.`, in.Text)
	if err != nil {
		s.aiFail(w, err)
		return
	}
	var draft struct {
		Name       string          `json:"name"`
		Conditions rules.Condition `json:"conditions"`
		Actions    rules.Actions   `json:"actions"`
	}
	if m := jsonBlock.FindString(reply); m == "" || json.Unmarshal([]byte(m), &draft) != nil {
		httpx.Fail(w, http.StatusBadGateway, "model_failed", "The model did not give a usable rule.")
		return
	}
	rule := rules.Rule{Name: draft.Name, Layer: rules.LayerUser, Stage: rules.StageDefault, Conditions: draft.Conditions, Actions: draft.Actions, Enabled: true}
	if err := rule.Validate(); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_draft", "The draft is not a valid rule: "+err.Error())
		return
	}
	n, matches, err := s.Categorize.Preview(r.Context(), rule, 10)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"draft": draft, "preview": map[string]any{"matches": n, "examples": matches}, "applied": false,
		"note": "this is a draft. nothing was saved. create it from the rules screen if it looks right."})
}

func (s *server) assistantNarrative(w http.ResponseWriter, r *http.Request) {
	ym, err := civil.ParseYearMonth(r.PathValue("ym"))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Month must look like 2026-10.")
		return
	}
	rc, err := s.Recap.Month(r.Context(), ym)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "There is nothing to recap for that month yet.")
		return
	}
	// aggregates only: totals and category moves, never a description
	facts, _ := json.Marshal(map[string]any{"month": rc.Month, "plan": rc.Plan, "spent": rc.Spent, "income": rc.Income, "overspend": rc.OverspendGross, "savings_planned": rc.SavingsPlanned,
		"ef_percent": rc.EFPercent, "category_moves": rc.Categories})
	text, err := s.Assistant.Complete(r.Context(), "narrative", `write a calm, short paragraph in lowercase about this month from the numbers. amounts are in cents. no advice, no judgment, no exclamation points.`, string(facts))
	if err != nil {
		s.aiFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"month": ym.String(), "text": strings.TrimSpace(text)})
}

// suggestMerchant is the optional external suggester: only the normalized merchant string leaves.
func (s *server) suggestMerchant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Description string `json:"description"`
	}
	if httpx.Decode(r, &in) != nil || strings.TrimSpace(in.Description) == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the transaction description.")
		return
	}
	key := normalize.MerchantKey(in.Description)
	var cats []string
	if rows, err := s.DB.QueryContext(r.Context(), `SELECT id FROM categories ORDER BY id`); err == nil {
		for rows.Next() {
			var id string
			rows.Scan(&id)
			cats = append(cats, id)
		}
		rows.Close()
	}
	c, err := s.Assistant.SuggestMerchant(r.Context(), key, cats)
	if err != nil {
		s.aiFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"merchant": key, "category_id": c})
}

var jsonBlock = regexp.MustCompile(`(?s)\{.*\}`)
