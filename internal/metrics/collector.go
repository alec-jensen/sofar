package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// DBCollector reads the figures an operator watches straight from the database at scrape time: how stale each
// account's data is, how many transactions wait for review, and how often the engine's suggestions were right.
// Accounts are labelled by their order (a1, a2...), never by id or name, and nothing here carries an amount or a description.
type DBCollector struct {
	DB  *sql.DB
	Now func() time.Time
}

var (
	syncAge  = prometheus.NewDesc("sofar_sync_age_seconds", "Seconds since each active account last had a balance.", []string{"account"}, nil)
	backlog  = prometheus.NewDesc("sofar_review_backlog", "Transactions waiting for review.", nil, nil)
	accuracy = prometheus.NewDesc("sofar_suggestion_accuracy_ratio", "Share of suggestions the owner agreed with over 30 days.", nil, nil)
	pauses   = prometheus.NewDesc("sofar_sync_paused", "1 while the provider is paused.", nil, nil)
)

// Describe implements prometheus.Collector.
func (c *DBCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- syncAge
	ch <- backlog
	ch <- accuracy
	ch <- pauses
}

// Collect implements prometheus.Collector.
func (c *DBCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	rows, err := c.DB.QueryContext(ctx, `SELECT (SELECT max(pulled_at) FROM balance_snapshots b WHERE b.account_id = a.id) FROM accounts a WHERE a.active AND a.kind IN ('budget','tracked','balance_only','liability') ORDER BY a.created_at, a.id`)
	if err == nil {
		i := 0
		for rows.Next() {
			var at sql.NullTime
			rows.Scan(&at)
			i++
			if at.Valid {
				ch <- prometheus.MustNewConstMetric(syncAge, prometheus.GaugeValue, now.Sub(at.Time).Seconds(), fmt.Sprintf("a%d", i))
			}
		}
		rows.Close()
	}
	var n int
	if c.DB.QueryRowContext(ctx, `SELECT count(*) FROM raw_transactions x JOIN accounts a ON a.id=x.account_id AND a.kind='budget' LEFT JOIN transaction_overlays o ON o.raw_txn_id=x.id
		WHERE NOT x.pending AND x.retired_at IS NULL AND o.reviewed_at IS NULL AND coalesce(o.hidden,false)=false`).Scan(&n) == nil {
		ch <- prometheus.MustNewConstMetric(backlog, prometheus.GaugeValue, float64(n))
	}
	var tot, ok int
	if c.DB.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE suggested = final) FROM label_events WHERE label_source='user' AND NOT undone AND suggested IS NOT NULL AND at > $1`, now.AddDate(0, 0, -30)).Scan(&tot, &ok) == nil && tot > 0 {
		ch <- prometheus.MustNewConstMetric(accuracy, prometheus.GaugeValue, float64(ok)/float64(tot))
	}
	var paused int
	c.DB.QueryRowContext(ctx, `SELECT count(*) FROM provider_pause WHERE paused_until > $1`, now).Scan(&paused)
	v := 0.0
	if paused > 0 {
		v = 1
	}
	ch <- prometheus.MustNewConstMetric(pauses, prometheus.GaugeValue, v)
}
