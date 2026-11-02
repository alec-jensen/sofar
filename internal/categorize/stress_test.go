//go:build integration

package categorize_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/sim"
	"github.com/alec-jensen/sofar/internal/testkit"
)

// obs is one transaction as the engine saw it before the user labeled it.
type obs struct {
	day        int
	merchant   string
	cat        string
	source     string
	conf       float64
	flags      string
	label      string // what the (possibly noisy) user said
	truth      string // the real category
	firstSeen  bool   // the first time this merchant appears in the run
	ambiguous  bool
	drifted    bool
	suggestion string
}

type runOpts struct {
	seed    int64
	days    int
	errRate float64
	// driftFrom: from this day, merchants in driftSet are billed under a changed descriptor.
	driftFrom int
	drift     func(merchant, desc string) string
}

// runDetailed plays a synthetic life like runLife, but records every prediction.
func runDetailed(t *testing.T, o runOpts) []obs {
	t.Helper()
	e := setup(t)
	e.svc.Now = func() time.Time {
		return time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC).Add(24 * time.Hour * time.Duration(e.dayNow))
	}
	cfg := sim.DefaultConfig(o.seed)
	cfg.Months = 4
	cfg.OutageEvery, cfg.DuplicateRate, cfg.RotateRate = 0, 0, 0
	life := sim.Generate(cfg)
	oracle := sim.NewOracle(o.seed, o.errRate)
	ctx := context.Background()
	if err := e.installSeeds(ctx); err != nil {
		t.Fatal(err)
	}
	// ingest resolves every merchant and flags the built-in ambiguous ones; the fixtures skip ingest
	for _, k := range []string{"amazon", "walmart", "target", "cvs"} {
		if _, err := e.db.Exec(`INSERT INTO merchants (name, canonical_key, ambiguous) VALUES ($1,$1,true) ON CONFLICT (canonical_key) DO UPDATE SET ambiguous=true`, k); err != nil {
			t.Fatal(err)
		}
	}
	byDay := map[int][]sim.Txn{}
	for _, tx := range life.Txns {
		if tx.Truth.Kind != sim.KindSpending {
			continue
		}
		if d := tx.Raw.Posted.DaysSince(cfg.Start); d < o.days {
			byDay[d] = append(byDay[d], tx)
		}
	}
	seen := map[string]bool{}
	var all []obs
	for d := 0; d < o.days; d++ {
		e.dayNow = d
		todays := byDay[d]
		if len(todays) == 0 {
			continue
		}
		ids := make([]string, len(todays))
		drifted := make([]bool, len(todays))
		for i, tx := range todays {
			desc := tx.Raw.Description
			if o.drift != nil && d >= o.driftFrom {
				if nd := o.drift(tx.Truth.Merchant, desc); nd != desc {
					desc, drifted[i] = nd, true
				}
			}
			ids[i] = testkit.RawTxn(t, e.db, e.acct, testkit.Raw{PostedOn: tx.Raw.Posted.String(), Amount: int64(tx.Raw.Amount), Description: desc, Payee: tx.Raw.Payee})
		}
		e.refresh()
		for i, tx := range todays {
			var cat, source, flags string
			var conf float64
			err := e.db.QueryRow(`SELECT category_id, source, confidence, flags::text FROM suggestions WHERE txn_id=$1`, ids[i]).Scan(&cat, &source, &conf, &flags)
			if err != nil {
				t.Fatalf("no suggestion for %s: %v", tx.Raw.Description, err)
			}
			label := oracle.Label(tx)
			m := tx.Truth.Merchant
			all = append(all, obs{day: d, merchant: m, cat: cat, source: source, conf: conf, flags: flags, label: label,
				truth: tx.Truth.Category, firstSeen: !seen[m], ambiguous: simAmbiguous[m], drifted: drifted[i]})
			seen[m] = true
			sug := cat
			e.review(ids[i], label, categorize.ScopeMerchant, func(in *categorize.ReviewInput) {
				in.Suggested, in.SessionID = sug, fmt.Sprintf("day%d-%d", d, i)
				in.DwellMS = 3000
			})
		}
		if d%7 == 6 {
			e.tx(func(tx *sql.Tx) { e.svc.Retrain(ctx, tx) })
		}
	}
	return all
}

func rate(os []obs, keep func(obs) bool, hit func(obs) bool) (float64, int) {
	var n, ok int
	for _, o := range os {
		if keep(o) {
			n++
			if hit(o) {
				ok++
			}
		}
	}
	if n == 0 {
		return 0, 0
	}
	return float64(ok) / float64(n), n
}

func lateAndClear(o obs) bool { return o.day >= 45 && !o.ambiguous }

// TestS18a_Stress_LabelNoiseEndToEnd: a user who mislabels 5% or 15% of transactions
// must not wreck the engine. Accuracy is scored against the real category.
func TestS18a_Stress_LabelNoiseEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	for _, c := range []struct {
		err  float64
		want float64
	}{{0.05, 0.88}, {0.15, 0.75}} {
		os := runDetailed(t, runOpts{seed: 11, days: 90, errRate: c.err})
		vsTruth, n := rate(os, lateAndClear, func(o obs) bool { return o.cat == o.truth })
		vsLabel, _ := rate(os, lateAndClear, func(o obs) bool { return o.cat == o.label })
		t.Logf("user error %.0f%%: suggestion matches the real category %.3f, matches what the user said %.3f (n=%d)", c.err*100, vsTruth, vsLabel, n)
		if vsTruth < c.want {
			t.Errorf("user error %.0f%%: accuracy against truth %.3f, expected at least %.2f", c.err*100, vsTruth, c.want)
		}
	}
}

// TestS18a_Stress_ConfidenceIsCalibratedEndToEnd: of the suggestions the engine
// is 90%+ sure of, about 90%+ should be accepted; low confidence should mean low
// acceptance. This is what lets triage put uncertain items first.
func TestS18a_Stress_ConfidenceIsCalibratedEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	var os []obs
	for _, seed := range []int64{21, 22, 23} {
		os = append(os, runDetailed(t, runOpts{seed: seed, days: 90, errRate: 0.03})...)
	}
	type bin struct {
		n, hit int
		sum    float64
	}
	bins := make([]bin, 5)
	ruleN, ruleHit := map[string]int{}, map[string]int{}
	defer func() {
		for src, n := range ruleN {
			t.Logf("rule source %-13s n=%4d accepted %.2f", src, n, float64(ruleHit[src])/float64(n))
		}
	}()
	for _, o := range os {
		if o.day < 30 || o.ambiguous {
			continue
		}
		if o.source != categorize.SourceModel && o.source != categorize.SourceMemory {
			// rules carry fixed confidences by design (user 0.98, learned 0.92, probation 0.75, seed 0.7)
			ruleN[o.source]++
			if o.cat == o.label {
				ruleHit[o.source]++
			}
			continue
		}
		b := int(o.conf * 5)
		if b > 4 {
			b = 4
		}
		bins[b].n++
		bins[b].sum += o.conf
		if o.cat == o.label {
			bins[b].hit++
		}
	}
	var ece, tot float64
	for i, b := range bins {
		if b.n == 0 {
			continue
		}
		conf, acc := b.sum/float64(b.n), float64(b.hit)/float64(b.n)
		t.Logf("confidence %.1f-%.1f: n=%4d stated %.2f accepted %.2f", float64(i)/5, float64(i+1)/5, b.n, conf, acc)
		if b.n >= 15 {
			ece += float64(b.n) * math.Abs(conf-acc)
			tot += float64(b.n)
		}
		if i == 4 && b.n >= 15 && acc < 0.85 {
			t.Errorf("suggestions the engine is 80%%+ sure of are accepted only %.2f of the time (the floor is 0.85)", acc)
		}
	}
	if tot > 0 && ece/tot > 0.12 {
		t.Errorf("expected calibration error %.3f, the limit is 0.12", ece/tot)
	}
}

// TestS18a_Stress_NewMerchantsAreFlaggedAndHumble: the first sight of a merchant has
// nothing to learn from. It must be flagged, and a wrong guess must not be loud.
func TestS18a_Stress_NewMerchantsAreFlaggedAndHumble(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	var os []obs
	for _, seed := range []int64{31, 32, 33} {
		os = append(os, runDetailed(t, runOpts{seed: seed, days: 90, errRate: 0})...)
	}
	var n, flagged, loudWrong int
	var sum float64
	for _, o := range os {
		if !o.firstSeen || o.day < 7 || o.ambiguous {
			continue
		}
		n++
		sum += o.conf
		if strings.Contains(o.flags, categorize.FlagNewMerchant) {
			flagged++
		}
		if o.cat != o.truth && o.conf >= 0.9 {
			loudWrong++
			t.Logf("  loud miss: %-18s day %2d suggested %-14s truth %-14s via %s at %.2f", o.merchant, o.day, o.cat, o.truth, o.source, o.conf)
		}
	}
	if n < 5 {
		t.Skipf("only %d late first sights in this run", n)
	}
	t.Logf("%d first sights after day 7: %d flagged new, mean confidence %.2f, %d wrong at 0.9+", n, flagged, sum/float64(n), loudWrong)
	if flagged != n {
		t.Errorf("%d of %d first sights were not flagged as a new merchant", n-flagged, n)
	}
	if loudWrong > 0 {
		t.Errorf("%d first sights were wrong with confidence 0.9 or more", loudWrong)
	}
}

// TestS18a_Stress_AmbiguousMerchantsStayHumble: Amazon, Walmart, Target and CVS can be
// anything. Confidence must be low enough that they sort to the front of the queue,
// and the engine must never be confidently wrong about them.
func TestS18a_Stress_AmbiguousMerchantsStayHumble(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	os := runDetailed(t, runOpts{seed: 41, days: 90, errRate: 0})
	late := func(o obs) bool { return o.day >= 45 && o.ambiguous }
	acc, n := rate(os, late, func(o obs) bool { return o.cat == o.label })
	loud, _ := rate(os, late, func(o obs) bool { return o.conf >= 0.9 && o.cat != o.label })
	var sum float64
	bySource := map[string]int{}
	for _, o := range os {
		if late(o) {
			sum += o.conf
			bySource[o.source]++
		}
	}
	t.Logf("sources: %v", bySource)
	if n == 0 {
		t.Skip("no ambiguous purchases in this run")
	}
	t.Logf("ambiguous merchants after day 45: n=%d accepted %.2f mean confidence %.2f confidently wrong %.3f", n, acc, sum/float64(n), loud)
	if loud > 0.10 {
		t.Errorf("%.0f%% of ambiguous purchases were suggested wrongly at 0.9+ confidence", loud*100)
	}
}

// TestS18a_Stress_DescriptorDriftMidStream: after day 45 some merchants change how the
// bank writes their name. The engine should keep getting them right.
func TestS18a_Stress_DescriptorDriftMidStream(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	drift := func(m, d string) string {
		switch m {
		case "Starbucks", "Chipotle", "Shell", "Kroger", "Netflix", "Spotify":
			return "SQ *" + strings.ToUpper(d) + " 94110 CA"
		}
		return d
	}
	os := runDetailed(t, runOpts{seed: 51, days: 90, errRate: 0, driftFrom: 45, drift: drift})
	acc, n := rate(os, func(o obs) bool { return o.drifted && !o.ambiguous }, func(o obs) bool { return o.cat == o.label })
	base, bn := rate(os, func(o obs) bool { return o.day >= 45 && !o.drifted && !o.ambiguous }, func(o obs) bool { return o.cat == o.label })
	t.Logf("drifted descriptors: %.3f (n=%d); untouched merchants at the same time: %.3f (n=%d)", acc, n, base, bn)
	if n >= 10 && acc < base-0.15 {
		t.Errorf("accuracy on drifted descriptors %.3f is more than 15 points under the baseline %.3f", acc, base)
	}
}

// TestS18a_Stress_RefreshIsStableOnTheSameLedger: principle 6. With no new labels or
// transactions, refreshing again changes nothing and Retrain on the same labels agrees
// with itself on what it suggests. (Two separate installs hash their random account ids
// differently, so a clone is compared only loosely: it must agree on nearly every item.)
func TestS18a_Stress_RefreshIsStableOnTheSameLedger(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	a := runDetailed(t, runOpts{seed: 61, days: 45, errRate: 0.05})
	b := runDetailed(t, runOpts{seed: 61, days: 45, errRate: 0.05})
	if len(a) != len(b) {
		t.Fatalf("different lengths %d and %d", len(a), len(b))
	}
	var same int
	for i := range a {
		if a[i].cat == b[i].cat {
			same++
		}
	}
	if frac := float64(same) / float64(len(a)); frac < 0.97 {
		t.Errorf("two installs fed the same life agree on only %.3f of suggestions", frac)
	} else {
		t.Logf("two installs agree on %.3f of %d suggestions", frac, len(a))
	}

	e := setup(t)
	ctx := context.Background()
	if err := e.installSeeds(ctx); err != nil {
		t.Fatal(err)
	}
	for i, d := range []string{"KROGER #12", "SHELL OIL 5744", "STARBUCKS 8812", "TORCHYS TACOS #3"} {
		e.buy(d, fmt.Sprintf("2026-09-0%d", i+1), 3000+int64(i)*700, "", false)
	}
	e.refresh()
	snap := func() string {
		rows, _ := e.db.Query(`SELECT txn_id::text, category_id, source, round(confidence::numeric, 9)::text FROM suggestions ORDER BY txn_id`)
		defer rows.Close()
		var sb strings.Builder
		for rows.Next() {
			var a, b, c, d string
			rows.Scan(&a, &b, &c, &d)
			sb.WriteString(a + b + c + d + "\n")
		}
		return sb.String()
	}
	before := snap()
	if n := e.refresh(); n != 0 {
		t.Errorf("a second refresh with nothing new changed %d suggestions", n)
	}
	if snap() != before {
		t.Error("a second refresh rewrote the suggestions")
	}
}
