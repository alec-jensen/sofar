package recap

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestS19_8_RecapImageIsValidAndEscapesWhatItIsGiven(t *testing.T) {
	p := 83
	r := Month{Month: "2026-09", Plan: 400000, Spent: 123456, Income: 400000, OverspendGross: 2500, CoversApplied: 2500, EFPercent: 40, AccuracyPct: &p,
		Goals:      []GoalLine{{Name: `<script>alert("x")</script> & trip`, Percent: 50}},
		Categories: []CategoryChange{{CategoryID: "groceries", This: 12000, Last: 9000}}}
	b := r.SVG(func(id string) string { return `<b>` + id })
	d := xml.NewDecoder(strings.NewReader(string(b)))
	for {
		if _, err := d.Token(); err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("not well formed: %v", err)
			}
			break
		}
	}
	s := string(b)
	if strings.Contains(s, "<script>") || strings.Contains(s, "<b>") || !strings.Contains(s, "$1,234") || !strings.Contains(s, "83%") {
		t.Fatalf("%s", s)
	}
	if strings.Contains(s, "!") {
		t.Fatal("calm copy, no exclamation points")
	}
}
