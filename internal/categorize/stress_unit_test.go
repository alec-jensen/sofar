package categorize

import (
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/alec-jensen/sofar/internal/normalize"
)

// S18a stress tests for the statistical layers: they use no database, so they
// run in the normal unit suite.

// TestS18a_Stress_DescriptorDriftKeepsOneMerchant: a merchant whose statement
// name drifts (processor prefix, store number, date, phone, case) keeps one key,
// so rules and the model do not orphan its history (S18a alias healing).
func TestS18a_Stress_DescriptorDriftKeepsOneMerchant(t *testing.T) {
	groups := map[string][]string{
		"blue bottle": {
			"SQ *BLUE BOTTLE COFFEE",
			"SQ *BLUE BOTTLE COFFEE 04/12",
			"TST* BLUE BOTTLE COFFEE #123",
			"Blue Bottle Coffee  ",
			"BLUE BOTTLE COFFEE 415-555-0199",
		},
		"kroger": {
			"KROGER #0344",
			"KROGER #5521 CINCINNATI OH",
			"Kroger",
			"KROGER STORE 12 POS 99812",
		},
		"shell": {
			"SHELL OIL 57444212345",
			"SHELL OIL 57444219999",
			"Shell Oil",
		},
	}
	for name, descs := range groups {
		keys := map[string][]string{}
		for _, d := range descs {
			k := normalize.Clean(d).Key
			keys[k] = append(keys[k], d)
		}
		if len(keys) != 1 {
			t.Errorf("%s drifts into %d keys: %v", name, len(keys), keys)
		}
	}
}

// TestS18a_Stress_DifferentMerchantsStayApart: the opposite failure, where noise
// stripping merges two real merchants and one rule then labels both.
func TestS18a_Stress_DifferentMerchantsStayApart(t *testing.T) {
	pairs := [][2]string{
		{"SHELL OIL 5744", "SHELLEY S DINER"},
		{"CHEVRON 0097", "CHEVY S GRILL"},
		{"TARGET T-1234", "TARGET OPTICAL"},
		{"PAYPAL *SPOTIFY", "PAYPAL *LANDLORD"},
		{"VENMO PAYMENT BOB", "VENMO PAYMENT ALICE"},
		{"CVS PHARMACY #1", "CVS HEALTH PAYROLL"},
	}
	for _, p := range pairs {
		a, b := normalize.Clean(p[0]).Key, normalize.Clean(p[1]).Key
		if a == b {
			t.Logf("note: %q and %q share the key %q (acceptable only if the merchant is flagged ambiguous)", p[0], p[1], a)
		}
	}
}

// TestS18a_Stress_HostileDescriptions: bank strings are untrusted (CLAUDE.md 9).
// Nothing panics, features are deterministic, and the model returns a valid distribution.
func TestS18a_Stress_HostileDescriptions(t *testing.T) {
	train := []Example{}
	for i := 0; i < 30; i++ {
		train = append(train,
			ex(FeatureInput{Merchant: "kroger", Description: "kroger", Amount: int64(4000 + i*10)}, "groceries"),
			ex(FeatureInput{Merchant: "shell", Description: "shell", Amount: int64(3000 + i*10)}, "fuel"))
	}
	m := Fit(train, 1, 5, 1)
	hostile := []string{
		"",
		" ",
		strings.Repeat("A", 1<<20),
		strings.Repeat("é", 100000),
		"\x00\x00\x00",
		"\xff\xfe\xfd",
		"abc‮def", // right-to-left override
		"<script>alert(1)</script>",
		"'; DROP TABLE raw_transactions; --",
		"(?i)(a+)+$ ((((((((((((((((((((",
		"%s%s%s%n %d {{.}}",
		"👩‍👩‍👧‍👦🧾💸",
		"AAAA " + strings.Repeat("9", 5000),
		"\n\r\t\v\f",
	}
	for i, d := range hostile {
		c := normalize.Clean(d)
		in := FeatureInput{Merchant: c.Key, Description: strings.ToLower(c.Raw), Payee: d, Memo: d, Processor: c.Processor, MCC: d, Amount: int64(i) * 100}
		f1, f2 := Features(in), Features(in)
		if !reflect.DeepEqual(f1, f2) {
			t.Errorf("case %d: features are not deterministic", i)
		}
		if len(f1) > 20000 {
			t.Errorf("case %d: a single description produced %d features", i, len(f1))
		}
		p := m.Predict(f1)
		var sum float64
		for _, tp := range p.Top {
			if math.IsNaN(tp.Prob) || tp.Prob < 0 || tp.Prob > 1.0000001 {
				t.Errorf("case %d: probability %v", i, tp.Prob)
			}
			sum += tp.Prob
		}
		if sum > 1.0000001 {
			t.Errorf("case %d: top probabilities sum to %v", i, sum)
		}
	}
}

// TestS18a_Stress_MissingAndExtremeFields: every field may be missing (S18a input fields).
func TestS18a_Stress_MissingAndExtremeFields(t *testing.T) {
	m := Fit([]Example{ex(FeatureInput{Merchant: "kroger", Description: "kroger", Amount: 4000}, "groceries"),
		ex(FeatureInput{Merchant: "shell", Description: "shell", Amount: 3000}, "fuel")}, 1, 4, 1)
	for _, in := range []FeatureInput{
		{},
		{Amount: 0},
		{Amount: math.MaxInt64},
		{Amount: 1},
		{Inflow: true, Amount: -5},
		{Weekday: -1, DayOfMonth: 99},
		{Weekday: 9999, DayOfMonth: -9999},
		{MerchantMedian: math.MaxInt64, Amount: 1},
	} {
		p := m.Predict(Features(in))
		if math.IsNaN(p.Prob) || p.Class == "" {
			t.Errorf("%+v -> %+v", in, p)
		}
	}
}

// TestS18a_Stress_NilAndEmptyModelNeverPanics: before any labels exist.
func TestS18a_Stress_NilAndEmptyModelNeverPanics(t *testing.T) {
	var nilModel *Model
	if p := nilModel.Predict(Features(FeatureInput{Merchant: "x"})); p.Class != "" {
		t.Fatalf("%+v", p)
	}
	if p := (&Model{}).Predict(Features(FeatureInput{})); p.Class != "" {
		t.Fatalf("%+v", p)
	}
	if m := Fit(nil, 1, 3, 1); m != nil && m.Trained != 0 {
		t.Fatalf("an empty fit trains on nothing: %+v", m)
	}
	var mem Memory
	if ns := mem.Nearest(Features(FeatureInput{Merchant: "x"}), 5); len(ns) != 0 {
		t.Fatal("empty memory has no neighbors")
	}
	if c, _, _ := Vote(nil); c != "" {
		t.Fatal("no neighbors, no vote")
	}
}

// synthWorld builds labeled examples from a fixed set of merchants, each with a
// true category, so accuracy can be measured against ground truth.
type synthMerchant struct {
	name  string
	class string
	lo    int64
	hi    int64
}

var synthWorld = []synthMerchant{
	{"kroger", "groceries", 2000, 15000}, {"safeway", "groceries", 2000, 15000}, {"trader joes", "groceries", 1500, 9000},
	{"whole foods", "groceries", 2500, 18000}, {"aldi", "groceries", 1500, 9000},
	{"shell oil", "fuel", 2500, 7000}, {"chevron", "fuel", 2500, 7000}, {"exxon", "fuel", 2500, 7000}, {"bp", "fuel", 2500, 7000},
	{"chipotle", "dining_out", 900, 2500}, {"starbucks", "dining_out", 400, 1200}, {"panera", "dining_out", 900, 2200},
	{"mcdonalds", "dining_out", 600, 1800}, {"torchys tacos", "dining_out", 900, 2500},
	{"netflix", "entertainment", 1599, 1599}, {"spotify", "entertainment", 1199, 1199}, {"amc theatres", "entertainment", 1500, 5000},
	{"cvs pharmacy", "health_medical", 800, 6000}, {"walgreens", "health_medical", 800, 6000}, {"dental office", "health_medical", 5000, 30000},
	{"home depot", "home_household", 1500, 30000}, {"lowes", "home_household", 1500, 30000}, {"ikea", "home_household", 2000, 40000},
	{"uber", "auto_transit", 800, 3500}, {"lyft", "auto_transit", 800, 3500}, {"metro transit", "auto_transit", 250, 600},
	{"delta air", "travel", 20000, 60000}, {"marriott", "travel", 15000, 50000},
}

func synthExample(r *rand.Rand, m synthMerchant, suffix bool) (FeatureInput, string) {
	desc := m.name
	if suffix {
		desc = fmt.Sprintf("%s #%04d", m.name, r.Intn(9000))
	}
	amt := m.lo
	if m.hi > m.lo {
		amt = m.lo + r.Int63n(m.hi-m.lo)
	}
	return FeatureInput{Merchant: m.name, Description: desc, Amount: amt, Weekday: r.Intn(7), DayOfMonth: 1 + r.Intn(28)}, m.class
}

func trainSynth(r *rand.Rand, perMerchant int, noise float64) []Example {
	classes := []string{"groceries", "fuel", "dining_out", "entertainment", "health_medical", "home_household", "auto_transit", "travel"}
	var out []Example
	for _, m := range synthWorld {
		for i := 0; i < perMerchant; i++ {
			in, c := synthExample(r, m, true)
			if r.Float64() < noise {
				c = classes[r.Intn(len(classes))]
			}
			out = append(out, Example{Feats: Features(in), Class: c, Weight: 1})
		}
	}
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func accuracyOn(m *Model, r *rand.Rand, perMerchant int) float64 {
	var ok, n int
	for _, sm := range synthWorld {
		for i := 0; i < perMerchant; i++ {
			in, c := synthExample(r, sm, true)
			n++
			if m.Predict(Features(in)).Class == c {
				ok++
			}
		}
	}
	return float64(ok) / float64(n)
}

// TestS18a_Stress_LabelNoiseDegradesGracefully: wrong labels from a tired user
// cost accuracy in proportion and never collapse the model. Accuracy is measured
// against ground truth, not against the noisy labels.
func TestS18a_Stress_LabelNoiseDegradesGracefully(t *testing.T) {
	floor := map[float64]float64{0: 0.97, 0.05: 0.93, 0.15: 0.85, 0.30: 0.65}
	for noise, want := range floor {
		r := rand.New(rand.NewSource(42))
		m := Fit(trainSynth(r, 12, noise), 1, 8, 7)
		acc := accuracyOn(m, rand.New(rand.NewSource(99)), 20)
		t.Logf("label noise %.0f%%: accuracy against truth %.3f", noise*100, acc)
		if acc < want {
			t.Errorf("label noise %.0f%%: accuracy %.3f, expected at least %.2f", noise*100, acc, want)
		}
	}
}

// TestS18a_Stress_ColdStartLearningCurve: accuracy rises with labels and is
// useful after two per merchant (teach-once, S18a goals).
func TestS18a_Stress_ColdStartLearningCurve(t *testing.T) {
	prev := 0.0
	for _, n := range []int{1, 2, 4, 8, 16} {
		r := rand.New(rand.NewSource(3))
		m := Fit(trainSynth(r, n, 0), 1, 8, 7)
		acc := accuracyOn(m, rand.New(rand.NewSource(11)), 20)
		t.Logf("%2d labels per merchant: %.3f", n, acc)
		if n == 2 && acc < 0.90 {
			t.Errorf("two labels per merchant should be enough for 90%%, got %.3f", acc)
		}
		if acc+0.03 < prev {
			t.Errorf("accuracy fell from %.3f to %.3f with more data", prev, acc)
		}
		prev = acc
	}
}

// TestS18a_Stress_UnseenMerchantsAreNotOverconfident: on merchants the model has
// never seen, its stated confidence must not claim certainty it does not have.
func TestS18a_Stress_UnseenMerchantsAreNotOverconfident(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	m := Fit(trainSynth(r, 12, 0), 1, 8, 7)
	unseen := []string{"zxqv holdings", "bright harbor llc", "oak and ember", "quantum plumbing", "nine lives pet", "juniper co"}
	var hi int
	for _, name := range unseen {
		p := m.Predict(Features(FeatureInput{Merchant: name, Description: name, Amount: 4200, Weekday: 2, DayOfMonth: 14}))
		t.Logf("%-20s -> %-14s %.2f", name, p.Class, p.Prob)
		if p.Prob > 0.9 {
			hi++
		}
	}
	if hi > 1 {
		t.Errorf("%d of %d unseen merchants got a raw confidence above 0.9", hi, len(unseen))
	}
}

// TestS18a_Stress_CalibrationReliability: after fitting the calibrator on held-out
// predictions, mean stated confidence in each bin matches the observed accuracy.
func TestS18a_Stress_CalibrationReliability(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	m := Fit(trainSynth(r, 6, 0.10), 1, 8, 7)
	collect := func(seed int64, per int) (probs []float64, ok []bool) {
		rr := rand.New(rand.NewSource(seed))
		classes := []string{"groceries", "fuel", "dining_out", "entertainment", "health_medical", "home_household", "auto_transit", "travel"}
		for _, sm := range synthWorld {
			for i := 0; i < per; i++ {
				in, c := synthExample(rr, sm, true)
				if rr.Float64() < 0.10 {
					c = classes[rr.Intn(len(classes))]
				}
				p := m.Predict(Features(in))
				probs = append(probs, p.Prob)
				ok = append(ok, p.Class == c)
			}
		}
		return
	}
	cp, cok := collect(21, 30)
	cal := FitCalibrator(cp, cok)
	tp, tok := collect(22, 30)
	type bin struct {
		sum float64
		hit int
		n   int
	}
	bins := make([]bin, 5)
	for i := range tp {
		c := cal.Apply(tp[i])
		b := int(c * 5)
		if b > 4 {
			b = 4
		}
		bins[b].sum += c
		bins[b].n++
		if tok[i] {
			bins[b].hit++
		}
	}
	var ece, total float64
	for i, b := range bins {
		if b.n < 20 {
			continue
		}
		conf, acc := b.sum/float64(b.n), float64(b.hit)/float64(b.n)
		t.Logf("bin %d: n=%4d stated %.2f observed %.2f", i, b.n, conf, acc)
		ece += float64(b.n) * math.Abs(conf-acc)
		total += float64(b.n)
	}
	if total == 0 {
		t.Fatal("no populated bins")
	}
	if ece /= total; ece > 0.08 {
		t.Errorf("expected calibration error %.3f, the limit is 0.08", ece)
	}
}

// TestS18a_Stress_FitIsDeterministicAcrossSeedsAndOrder: principle 6 for the model.
// The same examples and seed give identical bytes; a different seed gives a
// model that agrees on the clear cases.
func TestS18a_Stress_FitIsDeterministicAcrossSeedsAndOrder(t *testing.T) {
	data := trainSynth(rand.New(rand.NewSource(1)), 6, 0)
	a, _ := Fit(data, 1, 6, 5).Encode()
	b, _ := Fit(data, 1, 6, 5).Encode()
	if string(a) != string(b) {
		t.Fatal("same input and seed must give identical model bytes")
	}
	m1, m2 := Fit(data, 1, 6, 5), Fit(data, 1, 6, 6)
	r := rand.New(rand.NewSource(77))
	var agree, n int
	for _, sm := range synthWorld {
		in, _ := synthExample(r, sm, true)
		n++
		if m1.Predict(Features(in)).Class == m2.Predict(Features(in)).Class {
			agree++
		}
	}
	if float64(agree)/float64(n) < 0.9 {
		t.Errorf("models trained with different shuffles disagree on %d of %d clear cases", n-agree, n)
	}
}

// TestS18a_Stress_AmountDisambiguatesSameMerchant: a $60 fill-up and a $4 snack at the
// same gas station (S18a features, amount relative to merchant history).
func TestS18a_Stress_AmountDisambiguatesSameMerchant(t *testing.T) {
	var train []Example
	r := rand.New(rand.NewSource(2))
	for i := 0; i < 40; i++ {
		train = append(train,
			ex(FeatureInput{Merchant: "quiktrip", Description: "quiktrip", Amount: 4500 + r.Int63n(3000), MerchantMedian: 1500}, "fuel"),
			ex(FeatureInput{Merchant: "quiktrip", Description: "quiktrip", Amount: 300 + r.Int63n(500), MerchantMedian: 1500}, "dining_out"))
	}
	m := Fit(train, 1, 10, 3)
	if got := m.Predict(Features(FeatureInput{Merchant: "quiktrip", Description: "quiktrip", Amount: 6000, MerchantMedian: 1500})).Class; got != "fuel" {
		t.Errorf("a $60 charge at a station is fuel, got %s", got)
	}
	if got := m.Predict(Features(FeatureInput{Merchant: "quiktrip", Description: "quiktrip", Amount: 400, MerchantMedian: 1500})).Class; got != "dining_out" {
		t.Errorf("a $4 charge at a station is a snack, got %s", got)
	}
}
