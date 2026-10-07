package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
)

// Probe reads SimpleFIN and measures it. It is read-only: it only issues the
// documented GET requests, stays within a hard per-run cap and a persisted
// rolling budget, stops on any quota warning, and prints only aggregates. Raw
// responses go outside the repository, with owner-only permissions.
type Probe struct {
	Home    string // ~/.sofar-probe
	HTTP    *http.Client
	Allowed []string
	Access  string // from SIMPLEFIN_ACCESS_URL, never written anywhere
	Now     func() time.Time
	Out     io.Writer
	RunCap  int // requests per run (12)
	Rolling int // requests per rolling day across runs (20)

	used int
}

// ErrRunCap means this run has used its requests.
var ErrRunCap = errors.New("probe: this run's request cap is reached")

// limiter enforces the per-run cap and the persisted rolling budget.
type limiter struct{ p *Probe }

func (l limiter) path() string { return filepath.Join(l.p.Home, "budget.json") }

func (l limiter) Take(ctx context.Context, key string) error {
	if l.p.used >= l.p.RunCap {
		return ErrRunCap
	}
	var taken []time.Time
	if b, err := os.ReadFile(l.path()); err == nil {
		json.Unmarshal(b, &taken)
	}
	now := l.p.Now()
	kept := taken[:0]
	for _, t := range taken {
		if now.Sub(t) < 24*time.Hour {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.p.Rolling {
		return provider.ErrBudget
	}
	kept = append(kept, now)
	b, _ := json.Marshal(kept)
	if err := os.WriteFile(l.path(), b, 0o600); err != nil {
		return err
	}
	l.p.used++
	return nil
}

func (l limiter) Pause(ctx context.Context, key string, until time.Time) error {
	return os.WriteFile(filepath.Join(l.p.Home, "paused-until"), []byte(until.Format(time.RFC3339)), 0o600)
}

func (p *Probe) client() (*simplefin.Client, error) {
	if p.Access == "" {
		return nil, errors.New("SIMPLEFIN_ACCESS_URL is not set: the probe cannot measure anything. Export a separate probe token's access URL in the shell and run again")
	}
	if b, err := os.ReadFile(filepath.Join(p.Home, "paused-until")); err == nil {
		if until, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err == nil && until.After(p.Now()) {
			return nil, fmt.Errorf("a quota warning paused the probe until %s", until.Format(time.RFC3339))
		}
	}
	c, err := simplefin.New(p.Access, p.Allowed, p.HTTP)
	if err != nil {
		return nil, err
	}
	c.Limiter, c.Key = limiter{p}, "probe"
	return c, nil
}

func (p *Probe) rawDir() (string, error) {
	d := filepath.Join(p.Home, "raw")
	return d, os.MkdirAll(d, 0o700)
}

func (p *Probe) save(name string, body []byte) error {
	d, err := p.rawDir()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d, name), body, 0o600)
}

// ---- measurement ----

// AccountStat is what one account showed, pseudonymized.
type AccountStat struct {
	Label        string             `json:"label"`
	Institution  string             `json:"institution"`
	Currency     string             `json:"currency"`
	HasBalance   bool               `json:"has_balance"`
	HasAvailable bool               `json:"has_available_balance"`
	HasBalDate   bool               `json:"has_balance_date"`
	Available    string             `json:"available_vs_balance"` // equal, lower, higher, absent
	Txns         int                `json:"transactions"`
	Pending      int                `json:"pending"`
	PendingZero  int                `json:"pending_posted_zero"`
	DepthDays    int                `json:"history_depth_days"`
	FieldShare   map[string]float64 `json:"field_share"`
}

// Findings is the aggregate of a snapshot: counts and flags, never text.
type Findings struct {
	At             string         `json:"at"`
	Accounts       []AccountStat  `json:"accounts"`
	ErrCodes       map[string]int `json:"errlist_codes"`
	WindowWarnings []string       `json:"window_warnings"`
	RecommendedDay int            `json:"recommended_window_days"`
	Requests       int            `json:"requests"`
	NoPendingDiff  []int          `json:"no_pending_difference"` // per compared account: pending rows only the pending=1 request showed
}

func atoi(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		i, err := t.Int64()
		if err != nil {
			f, _ := t.Float64()
			return int64(f)
		}
		return i
	case string:
		i, _ := strconv.ParseInt(t, 10, 64)
		return i
	}
	return 0
}

func decodeRaw(raw []byte) (map[string]any, error) {
	var doc map[string]any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	return doc, d.Decode(&doc)
}

// analyze folds one raw accounts response into the findings.
func (f *Findings) analyze(raw []byte, now time.Time, errors bool) error {
	doc, err := decodeRaw(raw)
	if err != nil {
		return err
	}
	conns := map[string]string{}
	if cs, ok := doc["connections"].([]any); ok {
		for i, c := range cs {
			if m, ok := c.(map[string]any); ok {
				conns[fmt.Sprint(m["conn_id"])] = fmt.Sprintf("Institution %c", 'A'+rune(i%26))
			}
		}
	}
	if es, ok := doc["errlist"].([]any); ok && errors {
		for _, e := range es {
			if m, ok := e.(map[string]any); ok {
				code := fmt.Sprint(m["code"])
				f.ErrCodes[code]++
				if msg, _ := m["msg"].(string); strings.Contains(strings.ToLower(msg), "recommended range") {
					f.WindowWarnings = append(f.WindowWarnings, msg)
					if m := rangeDays.FindStringSubmatch(msg); m != nil {
						f.RecommendedDay, _ = strconv.Atoi(m[1])
					}
				}
			}
		}
	}
	accs, _ := doc["accounts"].([]any)
	for _, a := range accs {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		st := AccountStat{Label: fmt.Sprintf("Account %d", len(f.Accounts)+1), Institution: conns[fmt.Sprint(m["conn_id"])], Currency: fmt.Sprint(m["currency"]), FieldShare: map[string]float64{}}
		_, st.HasBalance = m["balance"]
		_, st.HasAvailable = m["available-balance"]
		_, st.HasBalDate = m["balance-date"]
		st.Available = "absent"
		if st.HasAvailable && st.HasBalance {
			b, a := atoi(m["balance"]), atoi(m["available-balance"])
			bf, _ := strconv.ParseFloat(fmt.Sprint(m["balance"]), 64)
			af, _ := strconv.ParseFloat(fmt.Sprint(m["available-balance"]), 64)
			_, _ = b, a
			switch {
			case af == bf:
				st.Available = "equal"
			case af < bf:
				st.Available = "lower"
			default:
				st.Available = "higher"
			}
		}
		txs, _ := m["transactions"].([]any)
		present := map[string]int{}
		var oldest int64
		for _, t := range txs {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			st.Txns++
			for _, k := range []string{"payee", "memo", "transacted_at", "extra"} {
				if v, ok := tm[k]; ok && v != nil && fmt.Sprint(v) != "" && fmt.Sprint(v) != "map[]" && fmt.Sprint(v) != "0" {
					present[k]++
				}
			}
			pend, _ := tm["pending"].(bool)
			posted := atoi(tm["posted"])
			if pend {
				st.Pending++
				if posted == 0 {
					st.PendingZero++
				}
			}
			if posted > 0 && (oldest == 0 || posted < oldest) {
				oldest = posted
			}
		}
		for k, n := range present {
			st.FieldShare[k] = float64(n) / float64(max(1, st.Txns))
		}
		if oldest > 0 {
			st.DepthDays = int(now.Sub(time.Unix(oldest, 0)).Hours() / 24)
		}
		f.Accounts = append(f.Accounts, st)
	}
	return nil
}

var rangeDays = regexpDays()

// ---- commands ----

// Snapshot is the one-time measurement: at most 12 requests.
func (p *Probe) Snapshot(ctx context.Context) (Findings, error) {
	f := Findings{At: p.Now().UTC().Format(time.RFC3339), ErrCodes: map[string]int{}}
	c, err := p.client()
	if err != nil {
		return f, err
	}
	stamp := p.Now().UTC().Format("20060102T150405")
	n := 0
	c.Tap = func(q url.Values, body []byte) {
		n++
		p.save(fmt.Sprintf("%s-%02d.json", stamp, n), body)
	}
	accounts, _, err := c.Accounts(ctx) // 1: list with balances only
	if err != nil {
		return f, p.stop(err)
	}
	end := p.Now().Add(24 * time.Hour)
	days := 90
	byAccount := map[string][]byte{}
	for _, a := range accounts {
		win := provider.Window{Start: end.AddDate(0, 0, -days), End: end}
		var raw []byte
		c.Tap = func(q url.Values, body []byte) { raw = body; n++; p.save(fmt.Sprintf("%s-%02d.json", stamp, n), body) }
		b, err := c.Transactions(ctx, win, []string{a.ProviderID}) // 2: one request per account, widest window
		if err != nil {
			return f, p.stop(err)
		}
		f.analyze(raw, p.Now(), true) // errors only matter here: the first answer holds the warning
		f.Accounts = f.Accounts[:len(f.Accounts)-lenAccounts(raw)]
		for _, e := range b.Errors {
			if e.Kind == provider.KindQuota {
				return f, p.stop(provider.ProviderError{Kind: provider.KindQuota, Code: e.Code})
			}
			if e.Kind == provider.KindWindowWarning && e.RecommendedDays > 0 && e.RecommendedDays < days {
				days = e.RecommendedDays
				win = provider.Window{Start: end.AddDate(0, 0, -days), End: end}
				if b, err = c.Transactions(ctx, win, []string{a.ProviderID}); err != nil { // re-request inside the recommended size
					return f, p.stop(err)
				}
				break
			}
		}
		byAccount[a.ProviderID] = raw
		if err := f.analyze(raw, p.Now(), false); err != nil {
			return f, err
		}
	}
	// 3: one or two accounts again without pending=1, to compare
	compared := 0
	for _, a := range accounts {
		if compared >= 2 {
			break
		}
		compared++
		raw, err := p.rawNoPending(ctx, a.ProviderID, end.AddDate(0, 0, -days), end)
		if err != nil {
			return f, p.stop(err)
		}
		n++
		p.save(fmt.Sprintf("%s-%02d-nopending.json", stamp, n), raw)
		with, _ := decodeRaw(byAccount[a.ProviderID])
		without, _ := decodeRaw(raw)
		f.NoPendingDiff = append(f.NoPendingDiff, countTxns(with)-countTxns(without))
	}
	f.Requests = p.used
	b, _ := json.MarshalIndent(f, "", "  ")
	if err := os.WriteFile(filepath.Join(p.Home, "findings-"+stamp+".json"), b, 0o600); err != nil {
		return f, err
	}
	return f, nil
}

func countTxns(doc map[string]any) int {
	n := 0
	accs, _ := doc["accounts"].([]any)
	for _, a := range accs {
		if m, ok := a.(map[string]any); ok {
			if txs, ok := m["transactions"].([]any); ok {
				n += len(txs)
			}
		}
	}
	return n
}

func (p *Probe) stop(err error) error {
	var pe provider.ProviderError
	if errors.As(err, &pe) && pe.Kind == provider.KindQuota {
		os.WriteFile(filepath.Join(p.Home, "paused-until"), []byte(p.Now().Add(24*time.Hour).Format(time.RFC3339)), 0o600)
	}
	return err
}

// rawNoPending is the comparison request the client never makes: the same
// read-only GET without pending=1. It exists only in the probe.
func (p *Probe) rawNoPending(ctx context.Context, account string, start, end time.Time) ([]byte, error) {
	if err := (limiter{p}).Take(ctx, "probe"); err != nil {
		return nil, err
	}
	u, err := simplefin.ParseAccessURL(p.Access)
	if err != nil {
		return nil, err
	}
	pw, _ := u.User.Password()
	user := u.User.Username()
	u.User = nil
	u.Path = strings.TrimSuffix(u.Path, "/") + "/accounts"
	u.RawQuery = url.Values{"version": {"2"}, "account": {account}, "start-date": {strconv.FormatInt(start.Unix(), 10)}, "end-date": {strconv.FormatInt(end.Unix(), 10)}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(user, pw)
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return nil, errors.New("the bridge could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the bridge answered HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 50<<20))
}

// ---- observe ----

type seenTxn struct {
	Posted int64  `json:"posted"`
	Amount string `json:"amount"`
	Desc   string `json:"desc"` // a hash, never text
	Pend   bool   `json:"pend"`
	Acct   string `json:"acct"`
}

// Delta is one observe run's change against the previous run, as counts.
type Delta struct {
	At            string            `json:"at"`
	New           int               `json:"new"`
	PendingToPost int               `json:"pending_to_posted"`
	AmountChanged int               `json:"amount_changed"`
	DescChanged   int               `json:"description_changed"`
	Vanished      int               `json:"vanished"`
	IDChanged     int               `json:"id_changed"`
	Balance       map[string]string `json:"balance_changed"`
	Changed       bool              `json:"data_changed"`
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}

// Observe takes one request over a recent window and records what changed since the last run.
func (p *Probe) Observe(ctx context.Context) (Delta, error) {
	d := Delta{At: p.Now().UTC().Format(time.RFC3339), Balance: map[string]string{}}
	c, err := p.client()
	if err != nil {
		return d, err
	}
	var raw []byte
	c.Tap = func(q url.Values, body []byte) { raw = body }
	end := p.Now().Add(24 * time.Hour)
	b, err := c.Transactions(ctx, provider.Window{Start: end.AddDate(0, 0, -14), End: end}, nil)
	if err != nil {
		return d, p.stop(err)
	}
	for _, e := range b.Errors {
		if e.Kind == provider.KindQuota {
			return d, p.stop(provider.ProviderError{Kind: provider.KindQuota, Code: e.Code})
		}
	}
	p.save("observe-"+p.Now().UTC().Format("20060102T150405")+".json", raw)

	statePath := filepath.Join(p.Home, "state.json")
	prev := map[string]seenTxn{}
	prevBal := map[string]string{}
	if sb, err := os.ReadFile(statePath); err == nil {
		var st struct {
			Txns map[string]seenTxn `json:"txns"`
			Bal  map[string]string  `json:"bal"`
		}
		json.Unmarshal(sb, &st)
		prev, prevBal = st.Txns, st.Bal
	}
	cur := map[string]seenTxn{}
	bal := map[string]string{}
	for ai, ab := range b.Accounts {
		label := fmt.Sprintf("Account %d", ai+1)
		if ab.Account.Balance != nil {
			bal[label] = fmt.Sprintf("%d/%d", int64(*ab.Account.Balance), availableOf(ab.Account))
		}
		for _, t := range ab.Txns {
			cur[ab.Account.ProviderID+"/"+t.ProviderID] = seenTxn{Posted: t.Posted.Unix(), Amount: fmt.Sprint(int64(t.Amount)), Desc: hash(t.Description + "|" + t.Payee), Pend: t.Pending, Acct: ab.Account.ProviderID}
		}
	}
	if len(prev) > 0 {
		var gone []seenTxn
		for k, old := range prev {
			now, ok := cur[k]
			switch {
			case !ok:
				gone = append(gone, old)
				d.Vanished++
			case old.Pend && !now.Pend:
				d.PendingToPost++
			case old.Amount != now.Amount:
				d.AmountChanged++
			case old.Desc != now.Desc:
				d.DescChanged++
			}
		}
		for k, now := range cur {
			if _, ok := prev[k]; ok {
				continue
			}
			d.New++
			for _, g := range gone { // an id change: a vanished row reappears under a new id with the same content
				if g.Acct == now.Acct && g.Amount == now.Amount && g.Desc == now.Desc && g.Posted == now.Posted {
					d.IDChanged++
					break
				}
			}
		}
		for label, v := range bal {
			if prevBal[label] != v {
				d.Balance[label] = "changed"
			}
		}
		d.Changed = d.New+d.PendingToPost+d.AmountChanged+d.DescChanged+d.Vanished+len(d.Balance) > 0
	}
	sb, _ := json.Marshal(map[string]any{"txns": cur, "bal": bal})
	if err := os.WriteFile(statePath, sb, 0o600); err != nil {
		return d, err
	}
	line, _ := json.Marshal(d)
	f, err := os.OpenFile(filepath.Join(p.Home, "observe.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return d, err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return d, err
}

func availableOf(a provider.Account) int64 {
	if a.Available == nil {
		return -1
	}
	return int64(*a.Available)
}

// Report summarizes the observe log and the latest snapshot as markdown. It
// contains counts and field-presence flags only.
func (p *Probe) Report() (string, error) {
	var sb strings.Builder
	sb.WriteString("# SimpleFIN probe report\n\n")
	files, _ := filepath.Glob(filepath.Join(p.Home, "findings-*.json"))
	sort.Strings(files)
	if len(files) > 0 {
		var f Findings
		b, _ := os.ReadFile(files[len(files)-1])
		json.Unmarshal(b, &f)
		fmt.Fprintf(&sb, "## Snapshot %s (%d requests)\n\n", f.At, f.Requests)
		for _, a := range f.Accounts {
			fmt.Fprintf(&sb, "- **%s** (%s, %s): %d transactions, %d pending (%d with posted 0), history about %d days, balance %v, available balance %s vs balance\n  fields present: %s\n",
				a.Label, a.Institution, a.Currency, a.Txns, a.Pending, a.PendingZero, a.DepthDays, a.HasBalance, a.Available, shares(a.FieldShare))
		}
		if len(f.WindowWarnings) > 0 {
			fmt.Fprintf(&sb, "\nWindow warnings (recommended size %d days):\n", f.RecommendedDay)
			for _, w := range f.WindowWarnings {
				fmt.Fprintf(&sb, "- %s\n", w)
			}
		}
		if len(f.ErrCodes) > 0 {
			fmt.Fprintf(&sb, "\nerrlist codes seen: %v\n", f.ErrCodes)
		}
		fmt.Fprintf(&sb, "\nRows only the pending=1 request showed, per compared account: %v\n\n", f.NoPendingDiff)
	} else {
		sb.WriteString("No snapshot has been taken yet.\n\n")
	}
	if b, err := os.ReadFile(filepath.Join(p.Home, "observe.jsonl")); err == nil {
		runs, changed, ids, pend, edits, vanished := 0, 0, 0, 0, 0, 0
		var hours []int
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var d Delta
			if json.Unmarshal([]byte(line), &d) != nil {
				continue
			}
			runs++
			ids += d.IDChanged
			pend += d.PendingToPost
			edits += d.AmountChanged + d.DescChanged
			vanished += d.Vanished
			if d.Changed {
				changed++
				if t, err := time.Parse(time.RFC3339, d.At); err == nil {
					hours = append(hours, t.Hour())
				}
			}
		}
		sort.Ints(hours)
		fmt.Fprintf(&sb, "## Observation (%d runs)\n\n- runs with any change: %d at UTC hours %v\n- pending items that posted: %d\n- amount or description edits: %d\n- vanished rows: %d\n- id changes (same content, new id): %d\n", runs, changed, hours, pend, edits, vanished, ids)
	}
	return sb.String(), nil
}

func shares(m map[string]float64) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", k, m[k]*100))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// Fixtures writes redacted copies of the latest raw responses into dir, ready to commit.
func (p *Probe) Fixtures(dir, seed string) ([]string, error) {
	d, err := p.rawDir()
	if err != nil {
		return nil, err
	}
	files, _ := filepath.Glob(filepath.Join(d, "*.json"))
	sort.Strings(files)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	r := NewRedactor(seed)
	var out []string
	for i, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		red, err := r.Response(raw)
		if err != nil {
			continue
		}
		name := fmt.Sprintf("pull-%02d.json", i+1)
		if strings.Contains(f, "nopending") {
			name = fmt.Sprintf("pull-%02d-nopending.json", i+1)
		}
		if err := os.WriteFile(filepath.Join(dir, name), red, 0o644); err != nil {
			return out, err
		}
		out = append(out, name)
	}
	return out, nil
}

func lenAccounts(raw []byte) int {
	doc, err := decodeRaw(raw)
	if err != nil {
		return 0
	}
	a, _ := doc["accounts"].([]any)
	return len(a)
}
