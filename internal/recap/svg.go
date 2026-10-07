package recap

import (
	"fmt"
	"html"
	"strings"

	"github.com/alec-jensen/sofar/internal/money"
)

func dollars(c money.Cents) string {
	neg := ""
	if c < 0 {
		neg, c = "-", -c
	}
	whole := fmt.Sprint(int64(c) / 100)
	var b strings.Builder
	for i, ch := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(ch)
	}
	return neg + "$" + b.String()
}

// SVG draws the recap as a self-contained image (no scripts, no external files), calm and lowercase,
// for saving or sharing. Every string that came from the owner's data is escaped.
func (r Month) SVG(names func(id string) string) []byte {
	if names == nil {
		names = func(id string) string { return strings.ReplaceAll(id, "_", " ") }
	}
	var b strings.Builder
	y := 0
	row := func(label, value string) {
		y += 34
		fmt.Fprintf(&b, `<text x="40" y="%d" fill="#4a5a50" font-size="22">%s</text><text x="680" y="%d" text-anchor="end" fill="#16231b" font-size="24" font-weight="600">%s</text>`, y, html.EscapeString(label), y, html.EscapeString(value))
	}
	head := func(t string) {
		y += 52
		fmt.Fprintf(&b, `<text x="40" y="%d" fill="#2f6b4a" font-size="20" letter-spacing="1">%s</text>`, y, html.EscapeString(strings.ToLower(t)))
	}
	y = 40
	fmt.Fprintf(&b, `<text x="40" y="%d" fill="#16231b" font-size="34" font-weight="700">%s</text>`, y+20, html.EscapeString(r.Label()))
	y += 30
	head("the plan")
	row("plan", dollars(r.Plan))
	row("spent", dollars(r.Spent))
	row("income", dollars(r.Income))
	if r.OverspendGross > 0 {
		row("went over by", dollars(r.OverspendGross))
		row("covered", dollars(r.CoversApplied))
	}
	head("saving")
	row("planned", dollars(r.SavingsPlanned))
	row("moved", dollars(r.SavingsMoved))
	row("emergency fund", fmt.Sprintf("%d%%", r.EFPercent))
	for _, g := range r.Goals {
		row(g.Name, fmt.Sprintf("%d%%", g.Percent))
	}
	if len(r.Categories) > 0 {
		head("what moved")
		for _, c := range r.Categories {
			row(names(c.CategoryID), dollars(c.This)+" (was "+dollars(c.Last)+")")
		}
	}
	if r.AccuracyPct != nil {
		head("sorting")
		row("suggestions you agreed with", fmt.Sprintf("%d%%", *r.AccuracyPct))
	}
	h := y + 40
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 720 %d" width="720" height="%d" role="img" aria-label="%s" font-family="system-ui, sans-serif"><rect width="720" height="%d" rx="24" fill="#f6f8f3"/>%s</svg>`,
		h, h, html.EscapeString(r.Label()), h, b.String()))
}
