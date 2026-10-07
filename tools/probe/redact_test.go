package main

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRedactText_ShapesFromKnownFacts(t *testing.T) {
	r := NewRedactor("seed-1")
	cases := []struct {
		in       string
		mustKeep []string
		mustGo   []string
	}{
		{"Transfer from SMITH,JOHN Q", []string{"Transfer from "}, []string{"SMITH", "JOHN"}},
		{"Transfer to Mary J Jones", []string{"Transfer to "}, []string{"Mary", "Jones"}},
		{"Transfer from Share 30", []string{"Transfer from Share 30"}, nil},
		{"Transfer to Share 01", []string{"Transfer to Share 01"}, nil},
		{"Withdrawal Master Money PROCESSOR *COFFEE 123 MAIN ST XXXXXXX944 TX Date 09/28/26 99887766 5732 Card 16 #4821", []string{"Withdrawal Master Money PROCESSOR *COFFEE", "Date 09/28/26", "5732", "Card 16 #"}, []string{"123 MAIN ST", "944", "99887766", "4821"}},
		{"Zelle payment from JOHN SMITH 1234567890", []string{"Zelle payment from "}, []string{"JOHN SMITH", "1234567890"}},
		{"VENMO PAYMENT FROM @realname42", []string{"VENMO PAYMENT FROM @"}, []string{"realname42"}},
		{"contact me at jane.doe@mail.com or 555-867-5309", nil, []string{"jane.doe", "5309"}},
	}
	for _, c := range cases {
		got := r.Text(c.in)
		for _, k := range c.mustKeep {
			if !strings.Contains(got, k) {
				t.Errorf("%q -> %q lost the structure %q", c.in, got, k)
			}
		}
		for _, g := range c.mustGo {
			if strings.Contains(got, g) {
				t.Errorf("%q -> %q still contains %q", c.in, got, g)
			}
		}
		if got != r.Text(c.in) {
			t.Errorf("redaction is stable for %q", c.in)
		}
	}
	// the same person gets the same pseudonym everywhere in a file
	a, b := r.Text("Transfer from SMITH,JOHN Q"), r.Text("Transfer from SMITH,JOHN")
	if strings.Fields(a)[2] != strings.Fields(b)[2] {
		t.Errorf("a stable pseudonym per person: %q %q", a, b)
	}
	// a different seed changes the pseudonyms
	if NewRedactor("other").Text("Transfer from SMITH,JOHN Q") == a {
		t.Error("seeds differ")
	}
}

func TestRedactAmounts_PreserveSignRatiosAndFractions(t *testing.T) {
	r := NewRedactor("amounts")
	pairs := [][2]string{{"-22.40", "-11.20"}, {"2500.00", "1250.00"}, {"-0.99", "-1.98"}}
	for _, p := range pairs {
		a, _ := strconv.ParseFloat(r.Amount(p[0]), 64)
		b, _ := strconv.ParseFloat(r.Amount(p[1]), 64)
		orig0, _ := strconv.ParseFloat(p[0], 64)
		orig1, _ := strconv.ParseFloat(p[1], 64)
		if (a < 0) != (orig0 < 0) || math.Abs(a/b-orig0/orig1) > 0.02 {
			t.Errorf("%v %v -> %v %v: sign and ratio kept", p[0], p[1], a, b)
		}
	}
	if r.Amount("100.00") == "100.00" || r.Amount("0.00") != "0.00" {
		t.Error("scaled, and zero stays zero")
	}
	if r.Amount("not a number") != "not a number" {
		t.Error("unreadable amounts pass through untouched")
	}
}

func TestRedactDates_KeepWeekdaysAndIntervals(t *testing.T) {
	r := NewRedactor("dates")
	a := time.Date(2026, 9, 28, 15, 0, 0, 0, time.UTC).Unix()
	b := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC).Unix()
	ta, tb := time.Unix(r.Unix(a), 0).UTC(), time.Unix(r.Unix(b), 0).UTC()
	if ta.Weekday() != time.Unix(a, 0).UTC().Weekday() || tb.Sub(ta) != time.Unix(b, 0).Sub(time.Unix(a, 0)) {
		t.Fatal("weekdays and intervals survive the shift")
	}
	if r.Unix(0) != 0 {
		t.Fatal("a pending row's posted 0 stays 0")
	}
	if ta.Equal(time.Unix(a, 0)) {
		t.Fatal("it did shift")
	}
}

func TestRedactResponse_NoPersonalDataSurvives(t *testing.T) {
	raw := `{"errlist":[{"code":"gen.date","msg":"Requested date range exceeds recommended range of 45 days. In the future, this may be capped.","conn_id":"CONN-REAL","account_id":"ACC-REAL"}],
"connections":[{"conn_id":"CONN-REAL","name":"Real Credit Union","org_id":"realcu.org","org_url":"https://realcu.org","sfin_url":"https://bridge/real"}],
"accounts":[{"id":"ACC-REAL","name":"Individual (4821)","conn_id":"CONN-REAL","currency":"USD","balance":"1234.56","available-balance":"1200.00","balance-date":1790000000,
"transactions":[
{"id":"TXN-REAL-1","posted":1789000000,"amount":"-22.40","description":"Withdrawal Master Money CHIPOTLE 123 OAK AVE XXXXXXX944 Card 16 #4821","payee":"Chipotle","transacted_at":1788900000,"extra":{"category":"5812"}},
{"id":"TXN-REAL-2","posted":0,"amount":"11.20","description":"Transfer from DOE,JANE M","pending":true}]}]}`
	out, err := NewRedactor("resp").Response([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, leak := range []string{"CONN-REAL", "ACC-REAL", "TXN-REAL", "Real Credit Union", "realcu", "4821", "944", "DOE", "JANE", "123 OAK", "Individual"} {
		if strings.Contains(s, leak) {
			t.Errorf("%q leaked into the fixture", leak)
		}
	}
	if !strings.Contains(s, "exceeds recommended range of 45 days") {
		t.Error("the exact window warning text is kept: it is the finding")
	}
	var doc map[string]any
	if err = json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	tx := doc["accounts"].([]any)[0].(map[string]any)["transactions"].([]any)
	if len(tx) != 2 || tx[1].(map[string]any)["pending"] != true || tx[1].(map[string]any)["posted"].(float64) != 0 {
		t.Fatalf("structure kept, pending posted stays 0: %v", tx)
	}
	if !regexp.MustCompile(`"id": "id-[0-9a-f]{12}"`).MatchString(s) {
		t.Error("ids are stable pseudonyms")
	}
	again, _ := NewRedactor("resp").Response([]byte(raw))
	if string(again) != s {
		t.Error("the same seed gives the same file")
	}
}
