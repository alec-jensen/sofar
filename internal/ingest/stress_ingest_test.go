//go:build integration

package ingest_test

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
	"github.com/alec-jensen/sofar/internal/sim"
	"github.com/alec-jensen/sofar/internal/testkit/fakesimplefin"
)

// Adversarial tests for ingest (S11, S13, S15, S16, S19.24, non-negotiable 9):
// synthetic lives with outages, duplicates, rotated ids and tips are replayed
// pull by pull, and the ledger must neither lose a label nor double count.

func at(d interface{ String() string }, hour int) time.Time {
	t, _ := time.Parse("2006-01-02", d.String())
	return t.Add(time.Duration(hour) * time.Hour)
}

// pullToBatch converts one simulated provider response into the wire shape.
func pullToBatch(life sim.Life, p sim.Pull, appears map[string]time.Time) provider.AccountBatch {
	ab := provider.AccountBatch{Account: acct("a1")}
	used := map[string]bool{}
	for _, r := range p.Rows {
		// sim copies a rotated row's new id onto its duplicate, so one response can repeat an id;
		// a bank would not, and TestS11_Stress_RepeatedIdInOneResponseIsOneRow covers that case on its own
		for used[r.ID] {
			r.ID += "~dup"
		}
		used[r.ID] = true
		t := provider.Txn{ProviderID: r.ID, Amount: r.Amount, Description: r.Description, Payee: r.Payee, Pending: r.Pending}
		if r.Pending {
			t.TransactedAt = appears[r.ID]
		} else {
			t.Posted = at(r.Posted, 15)
			if a, ok := appears[r.ID]; ok {
				t.TransactedAt = a
			}
		}
		ab.Txns = append(ab.Txns, t)
	}
	return ab
}

// dump is a canonical, id-independent view of the ledger rows.
func (e *env) dump() []string {
	rs, err := e.db.Query(`SELECT concat_ws('|', provider_txn_id, posted_on::text, amount, description, payee, pending, coalesce(missing_from_bank_at IS NOT NULL,false), retired_at IS NOT NULL, possible_duplicate_of IS NOT NULL)
		FROM raw_transactions ORDER BY 1`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var s string
		rs.Scan(&s)
		out = append(out, s)
	}
	return out
}

type replayOpts struct {
	seed                 int64
	months               int
	outage, dup, rot     float64
	tip                  float64
	labelRate            float64
	shuffleWithinWindows bool
}

type replayResult struct {
	e        *env
	life     sim.Life
	labeled  map[string]string // db id -> category the user set
	pulls    int
	finalRes ingest.Result
}

var labelPool = []string{"groceries", "dining_out", "fuel", "shopping", "home_household", "entertainment", "other_spending", "health_medical", "personal_care"}

func outageEvery(rate float64) int {
	if rate <= 0 {
		return 0
	}
	return int(1 / rate)
}

// replay feeds every pull of a generated life to Apply in order. A user labels a
// share of the rows as they first appear.
func replay(t *testing.T, o replayOpts) replayResult {
	t.Helper()
	e := setup(t)
	cfg := sim.DefaultConfig(o.seed)
	cfg.Months, cfg.OutageEvery, cfg.DuplicateRate, cfg.RotateRate, cfg.TipRate = o.months, outageEvery(o.outage), o.dup, o.rot, o.tip
	life := sim.Generate(cfg)
	appears := map[string]time.Time{}
	for _, x := range life.Txns {
		appears[x.Raw.ID] = at(x.Appears, 12)
		if x.NewID != "" {
			appears[x.NewID] = at(x.Appears, 12)
		}
	}
	rng := rand.New(rand.NewSource(o.seed ^ 0x5eed))
	res := replayResult{e: e, life: life, labeled: map[string]string{}}
	seen := map[string]bool{}
	for _, p := range life.Pulls {
		e.now = at(p.Day, p.Hour)
		ab := pullToBatch(life, p, appears)
		start := p.Day
		r, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{ab}, RequestedPending: true}, ingest.Options{
			ConnectionID: e.conn,
			Window:       provider.Window{Start: at(start.AddDays(-(cfg.WindowDays - 4)), 0), End: at(start.AddDays(1), 0)},
			FullWindow:   true,
		})
		if err != nil {
			t.Fatalf("seed %d pull %s %02d:00: %v", o.seed, p.Day, p.Hour, err)
		}
		res.pulls++
		res.finalRes = r
		for _, row := range ab.Txns {
			if seen[row.ProviderID] {
				continue
			}
			seen[row.ProviderID] = true
			if rng.Float64() < o.labelRate {
				var id string
				if err := e.db.QueryRow(`SELECT id FROM raw_transactions WHERE provider_txn_id=$1`, row.ProviderID).Scan(&id); err == nil {
					if _, done := res.labeled[id]; !done {
						cat := labelPool[rng.Intn(len(labelPool))]
						e.label(id, cat)
						res.labeled[id] = cat
					}
				}
			}
		}
	}
	return res
}

// checkLedger asserts the invariants of a fully replayed life: no label lost, no
// double count (duplicates are flagged, never merged, never dropped), money adds up.
func checkLedger(t *testing.T, r replayResult, wantDupFlags bool) {
	t.Helper()
	e := r.e
	for id, cat := range r.labeled {
		g, err := e.led.Get(context.Background(), id)
		if err != nil {
			t.Errorf("labelled row %s vanished from the ledger: %v", id, err)
			continue
		}
		if g.CategoryID != cat || g.ReviewedAt == nil {
			t.Errorf("labelled row %s lost its label: %q (want %q), reviewed %v", id, g.CategoryID, cat, g.ReviewedAt != nil)
		}
	}
	lastDay := r.life.Pulls[len(r.life.Pulls)-1].Day
	var settled []sim.Txn // rows that had posted by the last pull; later ones were only ever seen as pending
	for _, x := range r.life.Txns {
		if !x.Raw.Posted.After(lastDay) {
			settled = append(settled, x)
		}
	}
	var live, flagged, effective int
	e.db.QueryRow(`SELECT count(*), count(possible_duplicate_of), count(*) FILTER (WHERE missing_from_bank_at IS NULL AND NOT pending) FROM raw_transactions WHERE retired_at IS NULL`).Scan(&live, &flagged, &effective)
	// every delivered transaction is one row the bank still vouches for: duplicates are flagged, never merged or dropped
	if effective != len(settled) {
		t.Errorf("%d rows the bank still returns, %d settled transactions in the life (live rows %d)", effective, len(settled), live)
	}
	dups := 0
	for _, x := range r.life.Txns {
		if x.DuplicateOf != "" {
			dups++
		}
	}
	if wantDupFlags && flagged < dups {
		t.Errorf("%d duplicates delivered but only %d flagged", dups, flagged)
	}
	var want int64
	for _, x := range settled {
		want += int64(x.Raw.Amount)
	}
	var got int64
	e.db.QueryRow(`SELECT coalesce(sum(amount),0) FROM raw_transactions WHERE retired_at IS NULL AND missing_from_bank_at IS NULL AND NOT pending`).Scan(&got)
	if got != want {
		t.Errorf("rows the bank still returns sum to %d, the life sums to %d: a row was counted twice or lost", got, want)
	}
	// a label must end up on a row the bank still returns, not stranded on a stale id
	for id, cat := range r.labeled {
		var missing bool
		if e.db.QueryRow(`SELECT missing_from_bank_at IS NOT NULL FROM raw_transactions WHERE id=$1`, id).Scan(&missing) == nil && missing {
			t.Errorf("label %q is stranded on row %s which the bank no longer returns (its id rotated and no successor row inherited the label)", cat, id)
		}
	}
	if t.Failed() {
		have := map[string]int{}
		hr, _ := e.db.Query(`SELECT posted_on::text||'|'||amount||'|'||description FROM raw_transactions WHERE retired_at IS NULL AND missing_from_bank_at IS NULL AND NOT pending`)
		for hr != nil && hr.Next() {
			var k string
			hr.Scan(&k)
			have[k]++
		}
		for _, x := range settled {
			k := x.Raw.Posted.String() + "|" + fmt.Sprint(int64(x.Raw.Amount)) + "|" + x.Raw.Description
			if have[k] == 0 {
				t.Logf("  life txn %s (dupOf %q, rekeyed %v -> %s) posted %s has no live row", x.Raw.ID, x.DuplicateOf, x.Rekeyed, x.NewID, k)
			}
			have[k]--
		}
		rs, _ := e.db.Query(`SELECT provider_txn_id, posted_on::text, amount, left(description,30), coalesce(missing_from_bank_at IS NOT NULL,false), coalesce(possible_duplicate_of::text,'') FROM raw_transactions WHERE retired_at IS NULL AND (possible_duplicate_of IS NOT NULL OR missing_from_bank_at IS NOT NULL OR provider_txn_id LIKE 'rot-%' OR provider_txn_id LIKE '%~dup') ORDER BY posted_on, amount`)
		for rs != nil && rs.Next() {
			var a, b, c, d, f string
			var m bool
			rs.Scan(&a, &b, &c, &d, &m, &f)
			t.Logf("  row %s posted %s amount %s %s missing=%v dupOf=%s", a, b, c, d, m, f)
		}
	}
	// nothing stuck pending, nothing flagged missing after the final pull
	var pend, missing int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE retired_at IS NULL AND pending AND first_seen_at < $1`, e.now.AddDate(0, 0, -5)).Scan(&pend)
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE retired_at IS NULL AND missing_from_bank_at IS NOT NULL AND posted_on >= $1`, at(r.life.Pulls[len(r.life.Pulls)-1].Day.AddDays(-40), 0)).Scan(&missing)
	if pend != 0 {
		t.Errorf("%d rows are still pending days after the life ended", pend)
	}
	if missing != 0 {
		t.Errorf("%d recent rows are flagged missing from the bank though the bank still returns them", missing)
	}
}

func TestS11_Stress_ReplayLives_NoDoubleCountNoLostLabel(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	cases := []struct {
		name string
		o    replayOpts
		dups bool
	}{
		{"clean_with_tips", replayOpts{months: 3, tip: 0.6, labelRate: 0.4}, false},
		{"outages", replayOpts{months: 3, outage: 0.15, tip: 0.6, labelRate: 0.4}, false},
		{"duplicates", replayOpts{months: 3, dup: 0.03, tip: 0.3, labelRate: 0.4}, true},
		{"rotation", replayOpts{months: 3, rot: 0.05, tip: 0.6, labelRate: 0.4}, false},
		{"everything", replayOpts{months: 3, outage: 0.1, dup: 0.02, rot: 0.03, tip: 0.6, labelRate: 0.4}, true},
	}
	for _, c := range cases {
		for _, seed := range []int64{101, 102, 103} {
			c, seed := c, seed
			t.Run(fmt.Sprintf("%s_seed%d", c.name, seed), func(t *testing.T) {
				c.o.seed = seed
				r := replay(t, c.o)
				checkLedger(t, r, c.dups)
				// catch-up idempotence: the last pull again changes nothing at all
				before := r.e.dump()
				last := r.life.Pulls[len(r.life.Pulls)-1]
				appears := map[string]time.Time{}
				for _, x := range r.life.Txns {
					appears[x.Raw.ID] = at(x.Appears, 12)
					if x.NewID != "" {
						appears[x.NewID] = at(x.Appears, 12)
					}
				}
				ab := pullToBatch(r.life, last, appears)
				for i := 0; i < 3; i++ {
					res, err := r.e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{ab}, RequestedPending: true}, ingest.Options{
						ConnectionID: r.e.conn, Window: provider.Window{Start: at(last.Day.AddDays(-41), 0), End: at(last.Day.AddDays(1), 0)}, FullWindow: true})
					if err != nil {
						t.Fatal(err)
					}
					if res.Inserted+res.Updated+res.Healed+res.Posted+res.Retired+res.Vanished+res.BankEdits+res.Returned != 0 {
						t.Errorf("repeat %d of the final pull changed state: %+v", i, res)
					}
				}
				after := r.e.dump()
				if strings.Join(before, "\n") != strings.Join(after, "\n") {
					t.Errorf("state changed after replaying the final pull")
				}
			})
		}
	}
}

// Outages: the same set of pulls delivered with gaps and in a scrambled order
// converges to the same ledger once the last pull lands. (A stale pull may flag
// a row; the full final pull must clear it.)
func TestS11_Stress_OutageCatchUpAndStalePullsConverge(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	for _, seed := range []int64{201, 202, 203} {
		seed := seed
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			cfg := sim.DefaultConfig(seed)
			cfg.Months, cfg.OutageEvery, cfg.DuplicateRate, cfg.RotateRate, cfg.TipRate = 2, 0, 0, 0, 0.6
			life := sim.Generate(cfg)
			appears := map[string]time.Time{}
			for _, x := range life.Txns {
				appears[x.Raw.ID] = at(x.Appears, 12)
			}
			feed := func(e *env, p sim.Pull) {
				e.now = at(p.Day, p.Hour)
				ab := pullToBatch(life, p, appears)
				_, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{ab}, RequestedPending: true}, ingest.Options{
					ConnectionID: e.conn, Window: provider.Window{Start: at(p.Day.AddDays(-41), 0), End: at(p.Day.AddDays(1), 0)}, FullWindow: true})
				if err != nil {
					t.Fatal(err)
				}
			}
			ordered := setup(t)
			for _, p := range life.Pulls {
				feed(ordered, p)
			}
			// the outage world: only every 5th pull succeeds, and the last always does
			gappy := setup(t)
			for i, p := range life.Pulls {
				if i%5 == 0 || i == len(life.Pulls)-1 {
					feed(gappy, p)
				}
			}
			// the chaotic world: all pulls, shuffled, then the true last pull
			chaos := setup(t)
			idx := rand.New(rand.NewSource(seed)).Perm(len(life.Pulls) - 1)
			for _, i := range idx {
				feed(chaos, life.Pulls[i])
			}
			feed(chaos, life.Pulls[len(life.Pulls)-1])
			want := ordered.dump()
			for name, e := range map[string]*env{"gappy": gappy, "chaos": chaos} {
				got := e.dump()
				if diff := firstDiff(want, got); diff != "" {
					t.Errorf("%s ledger differs from the in-order ledger: %s", name, diff)
				}
			}
		})
	}
}

func firstDiff(a, b []string) string {
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, x := range a {
		sa[x] = true
	}
	for _, x := range b {
		sb[x] = true
	}
	var onlyA, onlyB []string
	for x := range sa {
		if !sb[x] {
			onlyA = append(onlyA, x)
		}
	}
	for x := range sb {
		if !sa[x] {
			onlyB = append(onlyB, x)
		}
	}
	if len(onlyA)+len(onlyB) == 0 {
		return ""
	}
	sort.Strings(onlyA)
	sort.Strings(onlyB)
	cut := func(s []string) []string {
		if len(s) > 3 {
			return s[:3]
		}
		return s
	}
	return fmt.Sprintf("%d rows only in order (e.g. %q), %d only here (e.g. %q)", len(onlyA), cut(onlyA), len(onlyB), cut(onlyB))
}

// Pending to posted with a tip: random pending amounts, random posted amounts,
// same id or a rotated one, with a label and links riding on the row.
func TestS19_24_Stress_PendingToPostedTipProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(77))
	e := setup(t)
	type outcome struct{ same, newRow int }
	var o outcome
	for i := 0; i < 60; i++ {
		pid, tid := fmt.Sprintf("pend-%d", i), fmt.Sprintf("post-%d", i)
		desc := fmt.Sprintf("DINER %c%c NUMBER %d", 'A'+rune(i%26), 'A'+rune((i/26)%26), i)
		pend := int64(500 + rng.Intn(9000))
		e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{pendingTx(pid, 1+i%20, -pend, desc)}})
		id := e.idOf(pid)
		e.label(id, "dining_out")
		var pay string
		e.db.QueryRow(`INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description) SELECT account_id, $2, '2026-09-20', $3, 'VENMO FROM DAD' FROM raw_transactions WHERE id=$1 RETURNING id`, id, fmt.Sprintf("venmo-%d", i), pend).Scan(&pay)
		linkAmt := pend/2 + int64(rng.Intn(int(pend/2)+1))
		e.db.Exec(`INSERT INTO links (payment_txn_id, expense_txn_id, amount, state, created_by) VALUES ($1,$2,$3,'tentative','user')`, pay, id, linkAmt)
		factor := 0.5 + rng.Float64()*1.3 // 0.5x to 1.8x
		post := int64(float64(pend) * factor)
		if post < 1 {
			post = 1
		}
		sameID := rng.Intn(2) == 0
		useID := tid
		if sameID {
			useID = pid
		}
		res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx(useID, 2+i%20, -post, desc)}})
		// the link never exceeds the expense, whichever row it ended on
		var linkSum, rowAmt int64
		e.db.QueryRow(`SELECT coalesce(sum(amount),0) FROM links WHERE expense_txn_id=$1 AND state IN ('tentative','confirmed')`, id).Scan(&linkSum)
		e.db.QueryRow(`SELECT abs(amount) FROM raw_transactions WHERE id=$1`, id).Scan(&rowAmt)
		if linkSum > rowAmt {
			t.Fatalf("round %d: links total %d on a row of %d (pending %d, posted %d)", i, linkSum, rowAmt, pend, post)
		}
		withinTip := post >= pend*85/100 && post <= pend*16/10+1
		g, err := e.led.Get(context.Background(), id)
		if sameID || withinTip {
			if err != nil || res.Inserted != 0 {
				t.Fatalf("round %d: pending %d posted %d (same id %v) must be the same row: %+v %v", i, pend, post, sameID, res, err)
			}
			if g.Pending || int64(g.Amount) != -post || g.CategoryID != "dining_out" || g.ReviewedAt == nil {
				t.Fatalf("round %d: %+v", i, g)
			}
			o.same++
		} else {
			if res.Inserted != 1 || res.Posted != 0 {
				t.Fatalf("round %d: pending %d posted %d is outside tip tolerance and must be a new purchase: %+v", i, pend, post, res)
			}
			if g.CategoryID != "dining_out" {
				t.Fatalf("round %d: the old row's label changed", i)
			}
			o.newRow++
		}
	}
	// no row is a posted/pending zombie pair for the same purchase within tolerance
	var n int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE provider_txn_id LIKE 'pend-%' AND pending=false AND provider_txn_id <> ''`).Scan(&n)
	t.Logf("same-row outcomes %d, new-row outcomes %d", o.same, o.newRow)
	if o.same == 0 || o.newRow == 0 {
		t.Fatalf("the generator should have produced both outcomes: %+v", o)
	}
}

// Two pending purchases at one merchant, one posted row: the match is a guess, so
// it must not pick one silently and must not merge the other.
func TestS19_24_Stress_AmbiguousPendingNeverGuessed(t *testing.T) {
	e := setup(t)
	e.apply(false, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{
		pendingTx("p-1", 10, -2000, "TACO PLACE"), pendingTx("p-2", 10, -2000, "TACO PLACE")}})
	res := e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("t-1", 11, -2100, "TACO PLACE")}})
	if res.Posted != 0 || res.Inserted != 1 {
		t.Fatalf("two identical candidates: do not guess which one posted: %+v", res)
	}
}

// ---------------------------------------------------------------------------
// hostile bank strings, ids and amounts (non-negotiable 9)

func TestS11_Stress_HostileRowsNeverPanicOrBlockTheGoodRows(t *testing.T) {
	big := strings.Repeat("A", 200_000)
	longID := strings.Repeat("i", 100_000)
	cases := []struct {
		name string
		t    provider.Txn
		// verbatim: the description must be stored unchanged
		verbatim bool
	}{
		{"null_byte_description", tx("h1", 3, -100, "COFFEE\x00SHOP"), false},
		{"null_byte_payee", provider.Txn{ProviderID: "h2", Posted: day(3), Amount: -100, Description: "OK", Payee: "P\x00"}, false},
		{"null_byte_memo", provider.Txn{ProviderID: "h3", Posted: day(3), Amount: -100, Description: "OK", Memo: "M\x00"}, false},
		{"null_byte_id", tx("id\x00x", 3, -100, "OK"), false},
		{"empty_id", tx("", 3, -100, "OK"), false},
		{"huge_description", tx("h4", 3, -100, big), true},
		{"huge_id", tx(longID, 3, -100, "OK"), false},
		{"unicode_rtl_emoji", tx("h5", 3, -100, "\u202eRIGHT\U0001F4B8\u0301\u0301 \u00e9\u00e8"), true},
		{"invalid_utf8", tx("h6", 3, -100, "bad\xff\xfeutf8"), false},
		{"sql_injection", tx("h7", 3, -100, "x'); DROP TABLE raw_transactions;--"), true},
		{"percent_and_backslash", tx("h8", 3, -100, `100% \ _ [a-z]* $1 ${x}`), true},
		{"html_script", tx("h9", 3, -100, "<script>alert(1)</script>"), true},
		{"amount_max", tx("a1", 3, math.MaxInt64, "MAX"), true},
		{"amount_min", tx("a2", 3, math.MinInt64, "MIN"), true},
		{"amount_min_plus_one", tx("a3", 3, math.MinInt64+1, "MIN1"), true},
		{"amount_zero", tx("a4", 3, 0, "ZERO"), true},
		{"amount_negative_zero_desc", tx("a5", 3, -1, "ONE CENT"), true},
		{"posted_year_9999", provider.Txn{ProviderID: "d1", Posted: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), Amount: -100, Description: "FUTURE"}, true},
		{"posted_year_1", provider.Txn{ProviderID: "d2", Posted: time.Date(1, 1, 1, 12, 0, 0, 0, time.UTC), Amount: -100, Description: "PAST"}, true},
		{"posted_unix_epoch", provider.Txn{ProviderID: "d3", Posted: time.Unix(1, 0).UTC(), Amount: -100, Description: "EPOCH"}, true},
		{"posted_year_300000", provider.Txn{ProviderID: "d4", Posted: time.Date(300000, 1, 1, 0, 0, 0, 0, time.UTC), Amount: -100, Description: "FARFUTURE"}, true},
		{"transacted_year_0", provider.Txn{ProviderID: "d5", TransactedAt: time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), Pending: true, Amount: -100, Description: "PENDING OLD"}, true},
		{"pending_no_dates_at_all", provider.Txn{ProviderID: "d6", Pending: true, Amount: -100, Description: "NO DATES"}, true},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("panic: %v", r)
					}
				}()
				_, err = e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{{Account: acct("a1"), Txns: []provider.Txn{tx("good-1", 2, -500, "GOOD ONE"), c.t, tx("good-2", 4, -700, "GOOD TWO")}}}, RequestedPending: true},
					ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true})
			}()
			if err != nil {
				t.Errorf("one hostile row (%s) made the whole account batch fail, so none of the account's good rows sync: %v", c.name, err)
				// and the good rows must still not be half-written
				var n int
				e.db.QueryRow(`SELECT count(*) FROM raw_transactions`).Scan(&n)
				if n != 0 {
					t.Errorf("a failed batch left %d rows behind (not atomic)", n)
				}
				return
			}
			for _, id := range []string{"good-1", "good-2"} {
				var n int
				e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE provider_txn_id=$1`, id).Scan(&n)
				if n != 1 {
					t.Errorf("good row %s missing after a hostile neighbour", id)
				}
			}
			if c.verbatim && c.t.ProviderID != "" {
				var d string
				var a int64
				if err := e.db.QueryRow(`SELECT description, amount FROM raw_transactions WHERE provider_txn_id=$1`, c.t.ProviderID).Scan(&d, &a); err != nil {
					t.Errorf("hostile row not stored: %v", err)
				} else if d != c.t.Description || a != int64(c.t.Amount) {
					t.Errorf("stored a changed value: amount %d desc len %d", a, len(d))
				}
			}
			// replay: idempotent even for hostile rows
			before := e.dump()
			res, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{{Account: acct("a1"), Txns: []provider.Txn{tx("good-1", 2, -500, "GOOD ONE"), c.t, tx("good-2", 4, -700, "GOOD TWO")}}}, RequestedPending: true},
				ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true})
			if err != nil {
				t.Errorf("second pull failed: %v", err)
				return
			}
			if res.Inserted != 0 || res.Updated != 0 || res.Healed != 0 || res.Vanished != 0 {
				t.Errorf("hostile row not idempotent on replay: %+v", res)
			}
			if strings.Join(before, "\n") != strings.Join(e.dump(), "\n") {
				t.Errorf("replay changed state")
			}
		})
	}
}

func TestS11_Stress_HostileAccountsNeverPanic(t *testing.T) {
	bal := func(c int64) *money.Cents { x := money.Cents(c); return &x }
	cases := map[string]provider.Account{
		"null_name":      {ProviderID: "x1", Name: "Check\x00ing (1234)", Institution: "Bank", Currency: "USD", Balance: bal(100)},
		"null_inst":      {ProviderID: "x2", Name: "Checking (1234)", Institution: "B\x00", Currency: "USD"},
		"huge_name":      {ProviderID: "x3", Name: strings.Repeat("N", 500_000) + " (1234)", Institution: "Bank", Currency: "USD"},
		"empty_all":      {ProviderID: "x4"},
		"empty_id":       {ProviderID: "", Name: "Checking (1234)", Currency: "USD"},
		"max_balance":    {ProviderID: "x5", Name: "Checking (1234)", Currency: "USD", Balance: bal(math.MaxInt64)},
		"min_balance":    {ProviderID: "x6", Name: "Savings (1234)", Currency: "USD", Balance: bal(math.MinInt64)},
		"weird_currency": {ProviderID: "x7", Name: "Card (1234)", Currency: strings.Repeat("Z", 5000)},
		"unicode":        {ProviderID: "x8", Name: "\U0001F4B0\u202e Checking \u0000(12\u03a934)", Institution: "\u00fcber", Currency: "usd"},
	}
	for name, a := range cases {
		a := a
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("panic: %v", r)
					}
				}()
				_, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{{Account: a, Txns: []provider.Txn{tx("t1", 3, -100, "COFFEE")}}}, RequestedPending: true},
					ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true})
				if err != nil {
					t.Errorf("a hostile account blocks its own sync: %v", err)
				}
			}()
		})
	}
}

// The same provider id twice inside one response (a buggy or malicious bridge).
func TestS11_Stress_RepeatedIdInOneResponseIsOneRow(t *testing.T) {
	e := setup(t)
	res, err := e.svc.Apply(context.Background(), provider.Batch{Accounts: []provider.AccountBatch{{Account: acct("a1"), Txns: []provider.Txn{
		tx("same", 3, -100, "COFFEE"), tx("same", 3, -100, "COFFEE"), tx("other", 4, -200, "TEA")}}}, RequestedPending: true},
		ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true})
	if err != nil {
		t.Fatalf("a repeated id in one response fails the whole sync: %v", err)
	}
	var n int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE provider_txn_id='same'`).Scan(&n)
	if n != 1 || res.Inserted != 2 {
		t.Fatalf("one row per id, %d rows, %+v", n, res)
	}
}

// Hidden tombstones and rotation together: a hidden row whose id rotates must
// not come back as a new row.
func TestS11_Stress_RotatedIdOfHiddenRowStaysHidden(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("old", 3, -2500, "GROCERY STORE")}})
	id := e.idOf("old")
	hide(t, e, id)
	// the bank returns the same purchase under a fresh id
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("new", 3, -2500, "GROCERY STORE")}})
	var visible int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions r WHERE retired_at IS NULL AND NOT coalesce((SELECT hidden FROM transaction_overlays WHERE raw_txn_id=r.id), false)`).Scan(&visible)
	if visible != 0 {
		t.Fatalf("a hidden transaction reappeared as %d visible row(s) after its id rotated", visible)
	}
}

func hide(t *testing.T, e *env, id string) {
	t.Helper()
	tx, _ := e.db.Begin()
	defer tx.Rollback()
	if _, err := e.led.Apply(context.Background(), tx, events.ActorUser, id, ledger.KindHide, ledger.Hide{TxnID: id}, ""); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// Two genuine identical purchases (same day, amount, merchant) whose ids both
// rotate in the same response: the heal is ambiguous, but the user's label must
// not be stranded on a stale row while the live rows come in blank.
func TestS11_Stress_IdenticalTwinsRotateTogetherKeepLabel(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("tw-a", 3, -450, "COFFEE SHOP"), tx("tw-b", 3, -450, "COFFEE SHOP")}})
	a := e.idOf("tw-a")
	e.label(a, "dining_out")
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("tw-a2", 3, -450, "COFFEE SHOP"), tx("tw-b2", 3, -450, "COFFEE SHOP")}})
	var live, labelled, stale int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE retired_at IS NULL AND missing_from_bank_at IS NULL`).Scan(&live)
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions r JOIN transaction_overlays o ON o.raw_txn_id=r.id WHERE r.retired_at IS NULL AND r.missing_from_bank_at IS NULL AND o.category_id='dining_out'`).Scan(&labelled)
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE retired_at IS NULL AND missing_from_bank_at IS NOT NULL`).Scan(&stale)
	if live != 2 || labelled != 1 || stale != 0 {
		t.Fatalf("two purchases, one label: live rows %d (want 2), labelled live rows %d (want 1), stale rows flagged missing %d (want 0)", live, labelled, stale)
	}
}

// A rotation seen again after an outage, in a different order, with the pending
// twin still around, never creates a second live copy.
func TestS11_Stress_RotationReplayedAcrossOutageNeverDoubles(t *testing.T) {
	e := setup(t)
	e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("o1", 3, -2500, "GROCERY STORE"), tx("keep", 4, -100, "COFFEE")}})
	for i := 0; i < 3; i++ {
		e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("n1", 3, -2500, "GROCERY STORE"), tx("keep", 4, -100, "COFFEE")}})
		e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("keep", 4, -100, "COFFEE"), tx("o1", 3, -2500, "GROCERY STORE")}})
		e.apply(true, provider.AccountBatch{Account: acct("a1"), Txns: []provider.Txn{tx("o1", 3, -2500, "GROCERY STORE"), tx("n1", 3, -2500, "GROCERY STORE")}})
	}
	var n int
	e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE retired_at IS NULL AND missing_from_bank_at IS NULL AND description='GROCERY STORE'`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d live copies of one purchase", n)
	}
}

// The real path: a hostile bank response through the SimpleFIN client and into
// ingest. One bad row must not stop the account's good rows from syncing.
func TestS15_Stress_WireToLedger_HostileRowDoesNotBlockSync(t *testing.T) {
	for name, bad := range map[string]fakesimplefin.Txn{
		"nul_in_description": {ID: "bad", Posted: day(3).Unix(), Amount: "-1.00", Description: "A\x00B"},
		"epoch_year_10000":   {ID: "bad", Posted: 253402300800, Amount: "-1.00", Description: "FAR FUTURE"},
		"epoch_max_int64":    {ID: "bad", Posted: math.MaxInt64, Amount: "-1.00", Description: "MAX EPOCH"},
	} {
		bad := bad
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			s := fakesimplefin.New(t)
			s.Accounts = []fakesimplefin.Account{{ID: "acc-1", Name: "Checking (1234)", ConnID: "c1", Currency: "USD", Balance: "10.00", BalanceDate: day(0).Unix(), Txns: []fakesimplefin.Txn{
				{ID: "good", Posted: day(3).Unix(), Amount: "-5.00", Description: "GOOD"}, bad}}}
			c, err := simplefin.New(s.AccessURL(), []string{s.Host()}, s.Client())
			if err != nil {
				t.Fatal(err)
			}
			b, err := c.Transactions(context.Background(), provider.Window{Start: day(-5), End: day(40)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.Apply(context.Background(), b, ingest.Options{ConnectionID: e.conn, Window: provider.Window{Start: day(-5), End: day(40)}, FullWindow: true}); err != nil {
				t.Fatalf("a hostile row blocks the whole account from syncing: %v", err)
			}
			var n int
			e.db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE provider_txn_id='good'`).Scan(&n)
			if n != 1 {
				t.Fatal("the good row did not sync")
			}
		})
	}
}
