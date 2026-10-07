// Package search is the structured transaction query language (S19.4): a
// parser that never fails on input, a SQL builder that never puts input into
// the statement text, saved searches, and undoable bulk edits.
package search

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/alec-jensen/sofar/internal/civil"
)

// Term is one clause of a query. Terms are ANDed.
type Term struct {
	Neg   bool
	Field string // "" for free text, else one of the fields below
	Value string // the raw value as typed

	Lo, Hi     *int64      // amount, in cents of the absolute value
	From, To   *civil.Date // date range, inclusive
	LoOpen     bool        // amount lower bound is exclusive (>)
	HiOpen     bool        // amount upper bound is exclusive (<)
	FromOpen   bool
	ToOpen     bool
	Unparsable bool // a value the field could not understand; it matches nothing
}

// Query is a parsed search.
type Query struct {
	Terms    []Term
	Warnings []string
}

var aliases = map[string]string{
	"desc": "description", "description": "description", "memo": "memo", "note": "note", "notes": "note",
	"merchant": "merchant", "payee": "merchant", "category": "category", "cat": "category",
	"account": "account", "acct": "account", "tag": "tag", "amount": "amount", "amt": "amount",
	"date": "date", "month": "month", "before": "before", "after": "after", "is": "is", "has": "has",
}

var flags = map[string]bool{"pending": true, "posted": true, "reviewed": true, "unreviewed": true, "hidden": true, "uncategorized": true,
	"split": true, "income": true, "expense": true, "transfer": true, "manual": true}

var hasFields = map[string]bool{"note": true, "tags": true, "memo": true, "split": true}

// tokenize splits on whitespace; a double quote opens a quoted run at the start
// of a token or right after "field:", and closes at the next quote.
func tokenize(s string) []string {
	var out []string
	rs := []rune(s)
	i := 0
	for i < len(rs) {
		for i < len(rs) && unicode.IsSpace(rs[i]) {
			i++
		}
		if i >= len(rs) {
			break
		}
		var b strings.Builder
		start := true // at a position where a quote may open
		for i < len(rs) && (!unicode.IsSpace(rs[i]) || false) {
			c := rs[i]
			if c == '"' && start {
				b.WriteRune('"')
				i++
				for i < len(rs) && rs[i] != '"' {
					b.WriteRune(rs[i])
					i++
				}
				b.WriteRune('"')
				if i < len(rs) {
					i++
				}
				start = false
				continue
			}
			b.WriteRune(c)
			i++
			start = c == ':' || c == '-' && b.Len() == 1
		}
		out = append(out, b.String())
	}
	return out
}

func unquote(v string) (string, bool) {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return v[1 : len(v)-1], true
	}
	return v, false
}

// Parse reads a query. today anchors relative dates ("today", "7d", "lastmonth").
// It never fails: what it cannot understand becomes free text or a warning.
func Parse(s string, today civil.Date) Query {
	var q Query
	for _, tok := range tokenize(s) {
		neg := false
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			neg, tok = true, tok[1:]
		}
		field, value := "", tok
		if i := strings.IndexByte(tok, ':'); i > 0 {
			if f, ok := aliases[strings.ToLower(tok[:i])]; ok && !strings.ContainsAny(tok[:i], `"`) {
				field, value = f, tok[i+1:]
			}
		}
		v, quoted := unquote(value)
		if !quoted && hasSpace(v) {
			quoted = true // a quote run in the middle of a word: take the words as one phrase
		}
		// quotes are syntax, never part of what is searched for
		v = strings.TrimSpace(strings.ReplaceAll(v, `"`, ""))
		if v == "" && !quoted {
			if field != "" {
				q.Warnings = append(q.Warnings, "nothing after "+field+":")
			}
			continue
		}
		if v == "" {
			continue
		}
		t := Term{Neg: neg, Field: field, Value: v}
		switch field {
		case "amount":
			parseAmount(&t)
		case "date", "month":
			parseDate(&t, today)
		case "before", "after":
			parseDate(&t, today)
			if t.From != nil && t.To != nil {
				if field == "before" {
					d := t.From.AddDays(-1)
					t.From, t.To, t.FromOpen, t.ToOpen = nil, &d, false, false
				} else {
					d := t.To.AddDays(1)
					t.From, t.To, t.FromOpen, t.ToOpen = &d, nil, false, false
				}
			}
		case "is":
			t.Value = strings.ToLower(v)
			if !flags[t.Value] {
				t.Unparsable = true
				q.Warnings = append(q.Warnings, "is:"+v+" is not a filter I know")
			}
		case "has":
			t.Value = strings.ToLower(v)
			if !hasFields[t.Value] {
				t.Unparsable = true
				q.Warnings = append(q.Warnings, "has:"+v+" is not a filter I know")
			}
		}
		if t.Unparsable && (field == "amount" || field == "date" || field == "month") {
			q.Warnings = append(q.Warnings, field+":"+v+" could not be read")
		}
		if field == "" && quoted {
			t.Value = v
		}
		q.Terms = append(q.Terms, t)
	}
	return q
}

// parseCents reads "12", "12.5", "$1,200.00" as cents.
func parseCents(s string) (int64, bool) {
	s = strings.NewReplacer("$", "", ",", "", " ", "").Replace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, false
	}
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 2 || whole == "" && frac == "" {
		return 0, false
	}
	for len(frac) < 2 {
		frac += "0"
	}
	if whole == "" {
		whole = "0"
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w < 0 || w > 1<<40 {
		return 0, false
	}
	f, err := strconv.ParseInt(frac, 10, 64)
	if err != nil || f < 0 {
		return 0, false
	}
	return w*100 + f, true
}

func parseAmount(t *Term) {
	v := t.Value
	i64 := func(n int64) *int64 { return &n }
	switch {
	case strings.Contains(v, ".."):
		a, b, _ := strings.Cut(v, "..")
		if a != "" {
			c, ok := parseCents(a)
			if !ok {
				t.Unparsable = true
				return
			}
			t.Lo = i64(c)
		}
		if b != "" {
			c, ok := parseCents(b)
			if !ok {
				t.Unparsable = true
				return
			}
			t.Hi = i64(c)
		}
		if t.Lo == nil && t.Hi == nil {
			t.Unparsable = true
		}
	case strings.HasPrefix(v, ">="), strings.HasPrefix(v, "<="):
		c, ok := parseCents(v[2:])
		if !ok {
			t.Unparsable = true
			return
		}
		if v[0] == '>' {
			t.Lo = i64(c)
		} else {
			t.Hi = i64(c)
		}
	case strings.HasPrefix(v, ">"), strings.HasPrefix(v, "<"):
		c, ok := parseCents(v[1:])
		if !ok {
			t.Unparsable = true
			return
		}
		if v[0] == '>' {
			t.Lo, t.LoOpen = i64(c), true
		} else {
			t.Hi, t.HiOpen = i64(c), true
		}
	default:
		c, ok := parseCents(v)
		if !ok {
			t.Unparsable = true
			return
		}
		t.Lo, t.Hi = i64(c), i64(c)
	}
	if t.Lo != nil && t.Hi != nil && *t.Lo > *t.Hi {
		t.Unparsable = true
	}
}

// dateSpan reads one date expression as an inclusive span.
func dateSpan(v string, today civil.Date) (civil.Date, civil.Date, bool) {
	switch strings.ToLower(v) {
	case "today":
		return today, today, true
	case "yesterday":
		d := today.AddDays(-1)
		return d, d, true
	case "thismonth":
		m := today.Month()
		return m.First(), m.Last(), true
	case "lastmonth":
		m := today.Month().Prev()
		return m.First(), m.Last(), true
	}
	if n := len(v); n > 1 && (v[n-1] == 'd' || v[n-1] == 'D') {
		if days, err := strconv.Atoi(v[:n-1]); err == nil && days >= 1 && days <= 3650 {
			return today.AddDays(-(days - 1)), today, true
		}
	}
	if d, err := civil.ParseDate(v); err == nil {
		return d, d, true
	}
	if ym, err := civil.ParseYearMonth(v); err == nil {
		return ym.First(), ym.Last(), true
	}
	return civil.Date{}, civil.Date{}, false
}

func parseDate(t *Term, today civil.Date) {
	v := t.Value
	set := func(f, to *civil.Date) { t.From, t.To = f, to }
	switch {
	case strings.Contains(v, ".."):
		a, b, _ := strings.Cut(v, "..")
		var from, to *civil.Date
		if a != "" {
			lo, _, ok := dateSpan(a, today)
			if !ok {
				t.Unparsable = true
				return
			}
			from = &lo
		}
		if b != "" {
			_, hi, ok := dateSpan(b, today)
			if !ok {
				t.Unparsable = true
				return
			}
			to = &hi
		}
		if from == nil && to == nil || from != nil && to != nil && to.Before(*from) {
			t.Unparsable = true
			return
		}
		set(from, to)
	case strings.HasPrefix(v, ">="), strings.HasPrefix(v, "<="):
		lo, hi, ok := dateSpan(v[2:], today)
		if !ok {
			t.Unparsable = true
			return
		}
		if v[0] == '>' {
			set(&lo, nil)
		} else {
			set(nil, &hi)
		}
	case strings.HasPrefix(v, ">"), strings.HasPrefix(v, "<"):
		lo, hi, ok := dateSpan(v[1:], today)
		if !ok {
			t.Unparsable = true
			return
		}
		if v[0] == '>' {
			d := hi.AddDays(1)
			set(&d, nil)
		} else {
			d := lo.AddDays(-1)
			set(nil, &d)
		}
	default:
		lo, hi, ok := dateSpan(v, today)
		if !ok {
			t.Unparsable = true
			return
		}
		set(&lo, &hi)
	}
}

func hasSpace(v string) bool { return strings.IndexFunc(v, unicode.IsSpace) >= 0 }

func quoteIfNeeded(v string, freeText bool) string {
	if v == "" || hasSpace(v) || strings.HasPrefix(v, "-") || freeText && strings.Contains(v, ":") {
		return `"` + v + `"`
	}
	return v
}

// String writes the query back in a form Parse reads to the same terms.
func (q Query) String() string {
	var parts []string
	for _, t := range q.Terms {
		s := ""
		if t.Neg {
			s = "-"
		}
		if t.Field != "" {
			s += t.Field + ":"
		}
		parts = append(parts, s+quoteIfNeeded(t.Value, t.Field == ""))
	}
	return strings.Join(parts, " ")
}

// Empty reports whether the query has no clauses.
func (q Query) Empty() bool { return len(q.Terms) == 0 }

// Describe is a short human summary for a saved list's subtitle.
func (q Query) Describe() string {
	if q.Empty() {
		return "everything"
	}
	return fmt.Sprintf("%d filters", len(q.Terms))
}
