//go:build integration

package metrics_test

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/alec-jensen/sofar/internal/metrics"
	"github.com/alec-jensen/sofar/internal/testkit"
)

func TestS19_18_MetricsFromTheDatabaseCarryNoNamesOrAmounts(t *testing.T) {
	db := testkit.DB(t)
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	acct := testkit.Account(t, db, "Chase Checking 123456789")
	db.Exec(`INSERT INTO balance_snapshots (account_id, balance, pulled_at) VALUES ($1, 99999, $2)`, acct, now.Add(-90*time.Minute))
	testkit.RawTxn(t, db, acct, testkit.Raw{PostedOn: "2026-10-19", Amount: -4287, Description: "TORCHYS TACOS"})
	db.Exec(`INSERT INTO label_events (txn_id, suggested, source, final, scope, weight, merchant_key, label_source, at)
		SELECT id, 'groceries','rule','groceries','merchant',1,'x','user',$1 FROM raw_transactions LIMIT 1`, now.Add(-time.Hour))
	reg := prometheus.NewRegistry()
	reg.MustRegister(&metrics.DBCollector{DB: db, Now: func() time.Time { return now }})
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	var text strings.Builder
	for _, mf := range mfs {
		for _, m := range mf.Metric {
			got[mf.GetName()] = m.GetGauge().GetValue()
			for _, l := range m.Label {
				text.WriteString(l.GetName() + "=" + l.GetValue() + " ")
			}
		}
	}
	if got["sofar_sync_age_seconds"] != 5400 || got["sofar_review_backlog"] != 1 || got["sofar_suggestion_accuracy_ratio"] != 1 {
		t.Fatalf("%v", got)
	}
	if strings.Contains(text.String(), "Chase") || strings.Contains(text.String(), "123456789") || !strings.Contains(text.String(), "account=a1") {
		t.Fatalf("accounts are a1, a2, never a name or id: %s", text.String())
	}
}
