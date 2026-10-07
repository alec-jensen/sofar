//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/rules"
	"github.com/alec-jensen/sofar/internal/sim"
)

// The performance targets of A9.8. They are tunable expectations, listed in docs/config-defaults.md.
// perfLives is the number of accounts, each a simulated life: 25 is about ten years and 230 thousand transactions.
var perfLives = func() int {
	if n, err := strconv.Atoi(os.Getenv("SOFAR_PERF_LIVES")); err == nil && n > 0 {
		return n
	}
	return 25
}()

const (
	heroTarget     = 200 * time.Millisecond
	oldMonthTarget = 3 * time.Second
	backtestTarget = 10 * time.Second
	perfMonths     = 120
	seedBatchRows  = 4000
)

type seedRow struct {
	Account  string `json:"account_id"`
	ID       string `json:"pid"`
	Posted   string `json:"posted_on"`
	Amount   int64  `json:"amount"`
	Desc     string `json:"description"`
	Payee    string `json:"payee"`
	Category string `json:"category"`
}

// seedTenYears bulk-inserts simulated lives straight into the tables and returns how many rows went in.
func seedTenYears(t *testing.T, c *client) int {
	t.Helper()
	ctx := context.Background()
	var cats map[string]bool = map[string]bool{}
	rs, err := c.srv.DB.QueryContext(ctx, `SELECT id FROM categories`)
	if err != nil {
		t.Fatal(err)
	}
	for rs.Next() {
		var id string
		rs.Scan(&id)
		cats[id] = true
	}
	rs.Close()
	total := 0
	for i := 0; i < perfLives; i++ {
		cfg := sim.DefaultConfig(int64(1000 + i))
		cfg.Months = perfMonths
		cfg.Start = civil.Date{Y: 2016, M: 10, D: 1}
		life := sim.Generate(cfg)
		var acct string
		if err := c.srv.DB.QueryRowContext(ctx, `INSERT INTO accounts (provider, provider_account_id, name, kind) VALUES ('perf',$1,$1,'budget') RETURNING id`, fmt.Sprintf("life-%d", i)).Scan(&acct); err != nil {
			t.Fatal(err)
		}
		var batch []seedRow
		flush := func() {
			if len(batch) == 0 {
				return
			}
			raw, _ := json.Marshal(batch)
			if _, err := c.srv.DB.ExecContext(ctx, `INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, payee, fingerprint)
				SELECT account_id::uuid, pid, posted_on::date, amount, description, payee, md5(pid) FROM jsonb_to_recordset($1::jsonb) AS x(account_id text, pid text, posted_on text, amount bigint, description text, payee text)`, string(raw)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.srv.DB.ExecContext(ctx, `INSERT INTO transaction_overlays (raw_txn_id, category_id, reviewed_at)
				SELECT r.id, x.category, now() FROM jsonb_to_recordset($1::jsonb) AS x(account_id text, pid text, category text)
				JOIN raw_transactions r ON r.account_id = x.account_id::uuid AND r.provider_txn_id = x.pid WHERE x.category <> ''`, string(raw)); err != nil {
				t.Fatal(err)
			}
			total += len(batch)
			fmt.Fprintln(os.Stderr, "perf: seeded rows", total)
			batch = batch[:0]
		}
		for _, tx := range life.Txns {
			if tx.DuplicateOf != "" || tx.Raw.Pending {
				continue
			}
			cat := tx.Truth.Category
			if !cats[cat] {
				cat = ""
			}
			batch = append(batch, seedRow{acct, tx.Raw.ID, tx.Raw.Posted.String(), int64(tx.Raw.Amount), tx.Raw.Description, tx.Raw.Payee, cat})
			if len(batch) >= seedBatchRows {
				flush()
			}
		}
		flush()
	}
	return total
}

func p50(d []time.Duration) time.Duration {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d[len(d)/2]
}

// TestA9_8_TenYearsOfData measures the targets against about a quarter of a million transactions. It is slow to seed,
// so it runs when SOFAR_PERF=1 (the scheduled CI job sets it).
func TestA9_8_TenYearsOfData(t *testing.T) {
	if os.Getenv("SOFAR_PERF") != "1" {
		t.Skip("set SOFAR_PERF=1 to run the ten-year performance check")
	}
	ctx := context.Background()
	c := signedIn(t)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	c.srv.Recompute.Now = func() time.Time { return now }

	t0 := time.Now()
	n := seedTenYears(t, c)
	t.Logf("seeded %d transactions in %s", n, time.Since(t0).Round(time.Millisecond))

	t0 = time.Now()
	res, err := c.srv.Recompute.RecomputeAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("recompute of every month: %s (%+v)", time.Since(t0).Round(time.Millisecond), res)

	// the hero screen
	var ds []time.Duration
	for i := 0; i < 5; i++ {
		s := time.Now()
		defer func() {}()
		c.must("GET", "/api/v1/home", "", 200)
		ds = append(ds, time.Since(s))
		fmt.Fprintln(os.Stderr, "perf: home call", i, ds[len(ds)-1])
	}
	hero := p50(ds)
	t.Logf("hero (home) median of 15: %s", hero.Round(time.Millisecond))
	if hero > heroTarget {
		t.Errorf("the hero screen takes %s, the target is %s", hero, heroTarget)
	}

	// change one old transaction: a small edit three years back, then a recompute with early cutoff
	var id, month string
	if err := c.srv.DB.QueryRowContext(ctx, `SELECT x.id::text, to_char(x.posted_on,'YYYY-MM') FROM raw_transactions x WHERE x.posted_on >= '2023-03-01' AND x.amount < 0 ORDER BY x.posted_on LIMIT 1`).Scan(&id, &month); err != nil {
		t.Fatal(err)
	}
	c.must("PATCH", "/api/v1/transactions/"+id, `{"category_id":"gift_other","reviewed":true}`, 200)
	s := time.Now()
	if _, err = c.srv.Recompute.Recompute(ctx); err != nil {
		t.Fatal(err)
	}
	old := time.Since(s)
	t.Logf("recompute after an edit in %s: %s", month, old.Round(time.Millisecond))
	if old > oldMonthTarget {
		t.Errorf("recomputing a changed old month takes %s, the target is %s", old, oldMonthTarget)
	}

	// a rule backtest over the full history
	cat := "groceries"
	rule := rules.Rule{Name: "perf", Layer: rules.LayerUser, Stage: rules.StageDefault, Enabled: true,
		Conditions: rules.Condition{Op: "and", Args: []rules.Condition{{Field: "description", Op: "contains", Value: "a"}, {Field: "amount", Op: "lte", Value: -100}}},
		Actions:    rules.Actions{Category: &cat}}
	s = time.Now()
	matches, _, err := c.srv.Categorize.Preview(ctx, rule, 10)
	if err != nil {
		t.Fatal(err)
	}
	bt := time.Since(s)
	t.Logf("rule backtest over %d transactions (%d match): %s", n, matches, bt.Round(time.Millisecond))
	if bt > backtestTarget {
		t.Errorf("a rule backtest takes %s, the target is %s", bt, backtestTarget)
	}
}
