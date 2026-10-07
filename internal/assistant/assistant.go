// Package assistant is the opt-in AI assistant (S19.17) and the tool set the MCP server shares. It is off by default
// and sends nothing anywhere until the owner turns it on and names their own model (a local endpoint or their own API
// key). By default it sees aggregates only; account numbers and names are redacted; every prompt and tool call is
// written to an append-only audit log; a rule draft is only ever a preview. There is no telemetry.
package assistant

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/netguard"
)

// Errors.
var (
	ErrOff     = errors.New("assistant: the assistant is off")
	ErrInvalid = errors.New("assistant: invalid request")
	ErrDenied  = errors.New("assistant: that tool is not allowed at this privacy setting")
	ErrModel   = errors.New("assistant: the model did not answer")
)

// Scope is how much the assistant may see.
const (
	ScopeAggregates   = "aggregates"   // totals and counts; never a description, merchant of a single purchase or account name
	ScopeTransactions = "transactions" // individual transactions, still with account numbers and names redacted
)

// Tool is something the model (or an MCP client) may call. Detail marks tools that return individual transactions;
// Write marks tools that change something (never offered to the model, only to a write-scoped MCP token with confirmation).
type Tool struct {
	Name        string
	Description string
	Params      string // a short JSON-schema-ish description, shown to the model
	Detail      bool
	Write       bool
	Run         func(ctx context.Context, args map[string]any) (any, error)
}

// Settings are the owner's choices. Everything defaults to off or the most private option.
type Settings struct {
	Enabled           bool            `json:"enabled"`
	Provider          string          `json:"provider"` // none, openai (any OpenAI-compatible endpoint, local or hosted), anthropic
	Endpoint          string          `json:"endpoint"`
	Model             string          `json:"model"`
	APIKeySet         bool            `json:"api_key_set"`
	Scope             string          `json:"scope"`
	Redact            bool            `json:"redact"`
	Tools             map[string]bool `json:"tools"` // per-tool permission; a tool not listed is allowed if its scope is
	ExternalSuggester bool            `json:"external_suggester"`
	AllowPrivate      bool            `json:"allow_private"` // the endpoint is on a private address (a local model)
}

type stored struct {
	Settings
	KeySealed string `json:"key_sealed"`
}

// Service runs the assistant.
type Service struct {
	DB     *sql.DB
	Box    *crypt.Box
	Now    func() time.Time
	Client func(allowPrivate bool) *http.Client
	Tools  []Tool
}

// New builds a Service.
func New(db *sql.DB, box *crypt.Box) *Service {
	return &Service{DB: db, Box: box, Now: time.Now, Client: func(allow bool) *http.Client {
		if allow {
			return &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		}
		return netguard.NewOutboundClient()
	}}
}

func (s *Service) load(ctx context.Context) stored {
	st := stored{Settings: Settings{Provider: "none", Scope: ScopeAggregates, Redact: true, Tools: map[string]bool{}}}
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='assistant'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &st)
	}
	if st.Tools == nil {
		st.Tools = map[string]bool{}
	}
	if st.Scope != ScopeTransactions {
		st.Scope = ScopeAggregates
	}
	st.APIKeySet = st.KeySealed != ""
	return st
}

// Get returns the settings without the key.
func (s *Service) Get(ctx context.Context) Settings { return s.load(ctx).Settings }

// SetInput changes settings; an empty APIKey keeps the saved one.
type SetInput struct {
	Settings
	APIKey string `json:"api_key"`
}

// Set stores settings. Turning the assistant on needs a provider and a model; nothing is sent until then.
func (s *Service) Set(ctx context.Context, in SetInput) (Settings, error) {
	cur := s.load(ctx)
	switch in.Provider {
	case "none", "openai", "anthropic":
	default:
		return in.Settings, fmt.Errorf("%w: the provider is none, openai or anthropic", ErrInvalid)
	}
	if in.Scope != ScopeAggregates && in.Scope != ScopeTransactions {
		return in.Settings, fmt.Errorf("%w: the scope is aggregates or transactions", ErrInvalid)
	}
	if in.Enabled && (in.Provider == "none" || in.Endpoint == "" || in.Model == "") {
		return in.Settings, fmt.Errorf("%w: choose a provider, an address and a model before turning it on", ErrInvalid)
	}
	if in.Endpoint != "" && !strings.HasPrefix(in.Endpoint, "https://") && !(in.AllowPrivate && strings.HasPrefix(in.Endpoint, "http://")) {
		return in.Settings, fmt.Errorf("%w: the address starts with https:// (http:// only for a private address you allowed)", ErrInvalid)
	}
	for name := range in.Tools {
		if !s.hasTool(name) {
			return in.Settings, fmt.Errorf("%w: %q is not a tool", ErrInvalid, name)
		}
	}
	st := stored{Settings: in.Settings, KeySealed: cur.KeySealed}
	if in.APIKey != "" {
		st.KeySealed = s.Box.Seal(in.APIKey)
	}
	raw, _ := json.Marshal(st)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('assistant',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw); err != nil {
		return in.Settings, err
	}
	s.audit(ctx, "settings", st.Scope, map[string]any{"enabled": st.Enabled, "provider": st.Provider, "scope": st.Scope, "redact": st.Redact})
	return s.Get(ctx), nil
}

func (s *Service) hasTool(name string) bool {
	for _, t := range s.Tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (s *Service) audit(ctx context.Context, kind, scope string, detail map[string]any) {
	raw, _ := json.Marshal(detail)
	s.DB.ExecContext(ctx, `INSERT INTO assistant_audit (kind, scope, detail) VALUES ($1,$2,$3)`, kind, scope, raw)
}

// AuditEntry is one row of the assistant's audit log.
type AuditEntry struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Kind   string          `json:"kind"`
	Scope  string          `json:"scope"`
	Detail json.RawMessage `json:"detail"`
}

// Audit lists the most recent entries.
func (s *Service) Audit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, at, kind, scope, detail FROM assistant_audit ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err = rows.Scan(&e.ID, &e.At, &e.Kind, &e.Scope, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// allowed says whether the model may call a tool under the current settings.
func (s *Service) allowed(st stored, t Tool) bool {
	if t.Write {
		return false // writes are never offered to the model; they need a write-scoped token and confirmation
	}
	if t.Detail && st.Scope != ScopeTransactions {
		return false
	}
	if v, ok := st.Tools[t.Name]; ok {
		return v
	}
	return true
}

var (
	digitRun  = regexp.MustCompile(`\d{6,}`)
	emailLike = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

// Redact masks what the model should not need: long digit runs (account and card numbers) keep only their last four,
// and email addresses go. Account names are replaced by the caller using names it knows.
func Redact(s string) string {
	s = emailLike.ReplaceAllString(s, "[email]")
	return digitRun.ReplaceAllStringFunc(s, func(m string) string { return "••••" + m[len(m)-4:] })
}

// redactValue walks a tool result and redacts every string in it, replacing account names.
func redactValue(v any, names map[string]string) any {
	switch x := v.(type) {
	case string:
		for n, r := range names {
			if n != "" {
				x = strings.ReplaceAll(x, n, r)
			}
		}
		return Redact(x)
	case []any:
		for i := range x {
			x[i] = redactValue(x[i], names)
		}
		return x
	case map[string]any:
		for k, e := range x {
			x[k] = redactValue(e, names)
		}
		return x
	}
	return v
}

// normalizeJSON turns any tool result into plain maps and slices so it can be redacted and sent.
func normalizeJSON(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(raw, &out)
	return out, err
}

func (s *Service) accountNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	rows, err := s.DB.QueryContext(ctx, `SELECT coalesce(display_name_override, name) FROM accounts ORDER BY created_at`)
	if err != nil {
		return out
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var n string
		rows.Scan(&n)
		i++
		if len(n) >= 3 {
			out[n] = fmt.Sprintf("account %d", i)
		}
	}
	return out
}

// ---- talking to the model ----

type chatMsg struct{ Role, Content string }

func (s *Service) chat(ctx context.Context, st stored, msgs []chatMsg) (string, error) {
	key := ""
	if st.KeySealed != "" {
		k, err := s.Box.Unseal(st.KeySealed)
		if err != nil {
			return "", ErrModel
		}
		key = k
	}
	var body []byte
	var url string
	hdr := map[string]string{"Content-Type": "application/json"}
	switch st.Provider {
	case "openai":
		url = strings.TrimSuffix(st.Endpoint, "/") + "/v1/chat/completions"
		var m []map[string]string
		for _, x := range msgs {
			m = append(m, map[string]string{"role": x.Role, "content": x.Content})
		}
		body, _ = json.Marshal(map[string]any{"model": st.Model, "messages": m, "temperature": 0})
		if key != "" {
			hdr["Authorization"] = "Bearer " + key
		}
	case "anthropic":
		url = strings.TrimSuffix(st.Endpoint, "/") + "/v1/messages"
		var m []map[string]string
		system := ""
		for _, x := range msgs {
			if x.Role == "system" {
				system += x.Content + "\n"
				continue
			}
			m = append(m, map[string]string{"role": x.Role, "content": x.Content})
		}
		body, _ = json.Marshal(map[string]any{"model": st.Model, "system": system, "messages": m, "max_tokens": 1500})
		hdr["x-api-key"] = key
		hdr["anthropic-version"] = "2023-06-01"
	default:
		return "", ErrOff
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := s.Client(st.AllowPrivate).Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: the model could not be reached", ErrModel)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: the model answered HTTP %d", ErrModel, resp.StatusCode)
	}
	if st.Provider == "anthropic" {
		var out struct {
			Content []struct{ Text string } `json:"content"`
		}
		if json.Unmarshal(raw, &out) != nil || len(out.Content) == 0 {
			return "", ErrModel
		}
		return out.Content[0].Text, nil
	}
	var out struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Choices) == 0 {
		return "", ErrModel
	}
	return out.Choices[0].Message.Content, nil
}

// Answer is a grounded answer with the references it cites.
type Answer struct {
	Text      string   `json:"text"`
	Citations []string `json:"citations"`
	Tools     []string `json:"tools_used"`
}

const systemPrompt = `you answer questions about the owner's personal budget using only the tools listed. reply with exactly one json object and nothing else.
to use a tool: {"tool":"<name>","args":{...}}
to answer: {"answer":"<plain lowercase text>","citations":["<ids that appeared in tool results>"]}
never invent numbers. if a tool result does not contain the answer, say you could not find it.`

func (s *Service) toolList(st stored) (string, map[string]Tool) {
	var b strings.Builder
	allowed := map[string]Tool{}
	for _, t := range s.Tools {
		if s.allowed(st, t) {
			allowed[t.Name] = t
			fmt.Fprintf(&b, "- %s: %s args: %s\n", t.Name, t.Description, t.Params)
		}
	}
	return b.String(), allowed
}

var jsonObj = regexp.MustCompile(`(?s)\{.*\}`)

// Ask answers a question by letting the model call the allowed read-only tools. Every prompt and tool call is audited,
// results are redacted before they leave, and a citation the tools never produced is dropped.
func (s *Service) Ask(ctx context.Context, question string) (Answer, error) {
	st := s.load(ctx)
	if !st.Enabled {
		return Answer{}, ErrOff
	}
	question = strings.TrimSpace(question)
	if question == "" || len(question) > 1000 {
		return Answer{}, fmt.Errorf("%w: ask a question of up to 1000 characters", ErrInvalid)
	}
	list, tools := s.toolList(st)
	names := s.accountNames(ctx)
	prompt := Redact(question)
	msgs := []chatMsg{{"system", systemPrompt + "\ntools:\n" + list}, {"user", prompt}}
	s.audit(ctx, "prompt", st.Scope, map[string]any{"question": prompt, "tools": len(tools)})
	seen := map[string]bool{}
	var used []string
	for step := 0; step < 5; step++ {
		reply, err := s.chat(ctx, st, msgs)
		if err != nil {
			s.audit(ctx, "error", st.Scope, map[string]any{"error": err.Error()})
			return Answer{}, err
		}
		var call struct {
			Tool      string         `json:"tool"`
			Args      map[string]any `json:"args"`
			Answer    string         `json:"answer"`
			Citations []string       `json:"citations"`
		}
		if m := jsonObj.FindString(reply); m == "" || json.Unmarshal([]byte(m), &call) != nil {
			s.audit(ctx, "error", st.Scope, map[string]any{"error": "the model did not reply with json"})
			return Answer{}, ErrModel
		}
		if call.Answer != "" {
			a := Answer{Text: call.Answer, Citations: []string{}, Tools: used}
			for _, c := range call.Citations {
				if seen[c] {
					a.Citations = append(a.Citations, c)
				}
			}
			s.audit(ctx, "answer", st.Scope, map[string]any{"citations": a.Citations})
			return a, nil
		}
		t, ok := tools[call.Tool]
		if !ok {
			s.audit(ctx, "tool", st.Scope, map[string]any{"tool": call.Tool, "denied": true})
			msgs = append(msgs, chatMsg{"assistant", reply}, chatMsg{"user", `{"error":"that tool is not available"}`})
			continue
		}
		res, err := t.Run(ctx, call.Args)
		s.audit(ctx, "tool", st.Scope, map[string]any{"tool": call.Tool, "args": call.Args, "failed": err != nil})
		used = append(used, call.Tool)
		var out string
		if err != nil {
			out = `{"error":"the tool could not answer"}`
		} else {
			norm, nerr := normalizeJSON(res)
			if nerr != nil {
				out = `{"error":"the tool could not answer"}`
			} else {
				collectIDs(norm, seen)
				if st.Redact {
					norm = redactValue(norm, names)
				}
				b, _ := json.Marshal(norm)
				out = string(b)
				if len(out) > 20000 {
					out = out[:20000]
				}
			}
		}
		msgs = append(msgs, chatMsg{"assistant", reply}, chatMsg{"user", out})
	}
	return Answer{}, fmt.Errorf("%w: it did not reach an answer", ErrModel)
}

// collectIDs notes every id-like string in a tool result, so a citation can be checked against what was really returned.
func collectIDs(v any, into map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if (k == "id" || k == "txn_id" || k == "ref") && fmt.Sprint(e) != "" {
				into[fmt.Sprint(e)] = true
			}
			collectIDs(e, into)
		}
	case []any:
		for _, e := range x {
			collectIDs(e, into)
		}
	}
}

// Complete asks the model for one plain reply to a prompt that has already been built from allowed data. It is
// audited, and the prompt is redacted. Used by the narrative, search and rule-draft helpers.
func (s *Service) Complete(ctx context.Context, purpose, system, user string) (string, error) {
	st := s.load(ctx)
	if !st.Enabled {
		return "", ErrOff
	}
	user = Redact(user)
	s.audit(ctx, "prompt", st.Scope, map[string]any{"purpose": purpose, "chars": len(user)})
	reply, err := s.chat(ctx, st, []chatMsg{{"system", system}, {"user", user}})
	if err != nil {
		s.audit(ctx, "error", st.Scope, map[string]any{"purpose": purpose, "error": err.Error()})
		return "", err
	}
	s.audit(ctx, "answer", st.Scope, map[string]any{"purpose": purpose})
	return reply, nil
}

// SuggestMerchant is the optional external suggester (S18a): it sends only a normalized merchant string, never an
// amount, a date, an account or a description, and only if the owner turned it on.
func (s *Service) SuggestMerchant(ctx context.Context, merchantKey string, categories []string) (string, error) {
	st := s.load(ctx)
	if !st.Enabled || !st.ExternalSuggester {
		return "", ErrOff
	}
	merchantKey = strings.TrimSpace(merchantKey)
	if merchantKey == "" || len(merchantKey) > 80 {
		return "", fmt.Errorf("%w: a merchant name", ErrInvalid)
	}
	s.audit(ctx, "suggest", st.Scope, map[string]any{"merchant": merchantKey})
	reply, err := s.chat(ctx, st, []chatMsg{{"system", "pick the single best category id for this merchant from the list. reply with the id only.\n" + strings.Join(categories, "\n")}, {"user", merchantKey}})
	if err != nil {
		return "", err
	}
	reply = strings.TrimSpace(strings.Trim(reply, "\"`'. \n"))
	for _, c := range categories {
		if c == reply {
			return c, nil
		}
	}
	return "", nil
}
