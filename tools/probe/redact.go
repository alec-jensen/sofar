package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Redactor makes a fixture safe to commit: names, account numbers and ids become
// stable pseudonyms; the structure of descriptions (processors, prefixes, token
// shapes) stays; every amount in a file is scaled by one constant factor, so
// signs, relative sizes and fractions (a half stays a half) are preserved; every
// date shifts by one constant number of whole weeks, so weekdays and intervals
// are preserved. The same seed gives the same output.
type Redactor struct {
	seed      string
	factor    float64 // one scale for every amount in the file
	shiftSecs int64   // whole weeks
}

var firstNames = []string{"Alex", "Blair", "Casey", "Drew", "Emery", "Finley", "Gray", "Harper", "Indy", "Jules", "Kai", "Lane", "Morgan", "Noel", "Oakley", "Parker"}
var lastNames = []string{"Ashford", "Bellamy", "Calloway", "Dunmore", "Eastwick", "Fairchild", "Garrison", "Hollis", "Ingram", "Jericho", "Kestrel", "Linden", "Marlow", "Northrop", "Ormsby", "Pemberton"}
var merchantWords = []string{"HARBOR", "MAPLE", "SUMMIT", "CEDAR", "RIVER", "BRIGHT", "NORTH", "CORNER", "VALLEY", "STONE"}
var streetNames = []string{"OAK", "PINE", "ELM", "LAKE", "HILL", "PARK", "MILL", "BAY"}

// NewRedactor derives the constant factor and shift from the seed.
func NewRedactor(seed string) *Redactor {
	h := sha256.Sum256([]byte("params:" + seed))
	n := binary.BigEndian.Uint64(h[:8])
	factor := 0.93 + float64(n%1400)/10000 // 0.93 to 1.07, never exactly 1
	if math.Abs(factor-1) < 0.01 {
		factor += 0.02
	}
	weeks := int64(n>>16%40) + 4
	return &Redactor{seed: seed, factor: factor, shiftSecs: -weeks * 7 * 86400}
}

func (r *Redactor) pick(kind, original string, list []string) string {
	h := sha256.Sum256([]byte(r.seed + "|" + kind + "|" + strings.ToLower(original)))
	return list[binary.BigEndian.Uint32(h[:4])%uint32(len(list))]
}

// Name pseudonymizes a person: the same input always gives the same output.
func (r *Redactor) Name(first, last string) (string, string) {
	return r.pick("first", first, firstNames), r.pick("last", last, lastNames)
}

var (
	// "Transfer from LAST,FIRST MI" and "Transfer to First MI Last"
	transferFrom = regexp.MustCompile(`(?i)(transfer from )([A-Za-z'\-]+),([A-Za-z'\-]+)( [A-Z])?`)
	transferTo   = regexp.MustCompile(`(?i)(transfer to )([A-Za-z'\-]+)( [A-Z])? ([A-Za-z'\-]+)`)
	p2pFrom      = regexp.MustCompile(`(?i)((?:zelle|venmo|cash app|paypal)[a-z ]*? (?:from|to) )([A-Za-z'\-]+)(?: ([A-Za-z'\-]+))?`)
	cardMask     = regexp.MustCompile(`(?i)(x{3,}|\*{3,})\d{3,4}`)
	cardNo       = regexp.MustCompile(`(?i)(card\s+\d+\s+#)\d{4}`)
	longDigits   = regexp.MustCompile(`\b\d{6,}\b`)
	street       = regexp.MustCompile(`\b\d{1,5} [A-Z][A-Z]+(?: [A-Z][A-Z]+)? (?:ST|AVE|RD|BLVD|DR|LN|CT|WAY|HWY|PKWY)\b`)
	email        = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	phone        = regexp.MustCompile(`\b\d{3}[-. ]\d{3}[-. ]\d{4}\b`)
	handle       = regexp.MustCompile(`@[A-Za-z0-9_\-]{3,}`)
)

// Text redacts a bank description or memo, keeping its structure.
func (r *Redactor) Text(s string) string {
	s = transferFrom.ReplaceAllStringFunc(s, func(m string) string {
		g := transferFrom.FindStringSubmatch(m)
		f, l := r.Name(g[3], g[2])
		return g[1] + strings.ToUpper(l) + "," + strings.ToUpper(f) + g[4]
	})
	s = transferTo.ReplaceAllStringFunc(s, func(m string) string {
		g := transferTo.FindStringSubmatch(m)
		if strings.EqualFold(g[2], "share") || strings.EqualFold(g[2], "savings") || strings.EqualFold(g[2], "checking") {
			return m // an own-account transfer ("Transfer to Share 01") names no person
		}
		f, l := r.Name(g[2], g[4])
		return g[1] + f + g[3] + " " + l
	})
	s = p2pFrom.ReplaceAllStringFunc(s, func(m string) string {
		g := p2pFrom.FindStringSubmatch(m)
		f, l := r.Name(g[2], g[3])
		out := g[1] + strings.ToUpper(f)
		if g[3] != "" {
			out += " " + strings.ToUpper(l)
		}
		return out
	})
	s = cardMask.ReplaceAllString(s, "${1}000")
	s = cardNo.ReplaceAllString(s, "${1}0000")
	s = email.ReplaceAllString(s, "person@example.invalid")
	s = phone.ReplaceAllString(s, "555-010-0100")
	s = handle.ReplaceAllStringFunc(s, func(m string) string {
		return "@" + strings.ToLower(r.pick("handle", m, firstNames)) + "-" + strings.ToLower(r.pick("handle2", m, lastNames))
	})
	s = street.ReplaceAllStringFunc(s, func(m string) string {
		parts := strings.Fields(m)
		return "100 " + r.pick("street", m, streetNames) + " " + parts[len(parts)-1]
	})
	s = longDigits.ReplaceAllStringFunc(s, func(m string) string { return strings.Repeat("0", len(m)) })
	return s
}

// ID pseudonymizes an account or transaction id, keeping its length class.
func (r *Redactor) ID(id string) string {
	if id == "" {
		return ""
	}
	h := sha256.Sum256([]byte(r.seed + "|id|" + id))
	return fmt.Sprintf("id-%x", h[:6])
}

// Amount scales a decimal string by the file's constant factor, keeping sign and two decimals.
func (r *Redactor) Amount(s string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return s
	}
	return strconv.FormatFloat(math.Round(f*r.factor*100)/100, 'f', 2, 64)
}

// Unix shifts an instant by whole weeks; zero (pending) stays zero.
func (r *Redactor) Unix(v int64) int64 {
	if v == 0 {
		return 0
	}
	return v + r.shiftSecs
}

// Response redacts one SimpleFIN accounts response (raw JSON) and returns indented JSON.
func (r *Redactor) Response(raw []byte) ([]byte, error) {
	var doc map[string]any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if err := d.Decode(&doc); err != nil {
		return nil, err
	}
	num := func(v any) (int64, bool) {
		n, ok := v.(json.Number)
		if !ok {
			return 0, false
		}
		i, err := n.Int64()
		if err != nil {
			f, ferr := n.Float64()
			return int64(f), ferr == nil
		}
		return i, true
	}
	str := func(v any) (string, bool) {
		switch t := v.(type) {
		case string:
			return t, true
		case json.Number:
			return t.String(), true
		}
		return "", false
	}
	if errs, ok := doc["errlist"].([]any); ok {
		for _, e := range errs {
			if m, ok := e.(map[string]any); ok {
				if v, ok := m["conn_id"].(string); ok {
					m["conn_id"] = r.ID(v)
				}
				if v, ok := m["account_id"].(string); ok {
					m["account_id"] = r.ID(v)
				}
				if v, ok := m["msg"].(string); ok {
					m["msg"] = r.Text(v)
				}
			}
		}
	}
	if conns, ok := doc["connections"].([]any); ok {
		for i, c := range conns {
			if m, ok := c.(map[string]any); ok {
				m["conn_id"] = r.ID(fmt.Sprint(m["conn_id"]))
				m["name"] = "Institution " + string(rune('A'+i%26))
				m["org_id"], m["org_url"], m["sfin_url"] = "example.invalid", "https://example.invalid", "https://bridge.example.invalid"
			}
		}
	}
	if accs, ok := doc["accounts"].([]any); ok {
		for i, a := range accs {
			m, ok := a.(map[string]any)
			if !ok {
				continue
			}
			m["id"] = r.ID(fmt.Sprint(m["id"]))
			if v, ok := m["conn_id"].(string); ok {
				m["conn_id"] = r.ID(v)
			}
			m["name"] = fmt.Sprintf("Account %d (0000)", i+1)
			delete(m, "org")
			for _, k := range []string{"balance", "available-balance"} {
				if v, ok := str(m[k]); ok {
					m[k] = r.Amount(v)
				}
			}
			if v, ok := num(m["balance-date"]); ok {
				m["balance-date"] = r.Unix(v)
			}
			txs, _ := m["transactions"].([]any)
			for _, t := range txs {
				tm, ok := t.(map[string]any)
				if !ok {
					continue
				}
				tm["id"] = r.ID(fmt.Sprint(tm["id"]))
				for _, k := range []string{"posted", "transacted_at"} {
					if v, ok := num(tm[k]); ok {
						tm[k] = r.Unix(v)
					}
				}
				if v, ok := str(tm["amount"]); ok {
					tm["amount"] = r.Amount(v)
				}
				for _, k := range []string{"description", "payee", "memo"} {
					if v, ok := tm[k].(string); ok {
						tm[k] = r.Text(v)
					}
				}
				delete(tm, "extra") // free-form and unpredictable: dropped, its presence is recorded by the report instead
			}
		}
	}
	return json.MarshalIndent(doc, "", "  ")
}
