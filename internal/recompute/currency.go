package recompute

import (
	"context"
	"encoding/json"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/money"
)

// convertForeign brings transactions of foreign-currency accounts into the home currency at the rate on their
// date, using only the cached rates (a plan never waits on the network; a weekend or holiday uses the last
// rate known). A transaction on a home-currency account is the bank-charged amount and is never converted,
// whatever the merchant's currency was. With no rate known a foreign amount is left as it is.
func (s *Service) convertForeign(ctx context.Context, q events.DBTX, d *data) error {
	home := "USD"
	var raw []byte
	if q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='home_currency'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &home)
	}
	rows, err := q.QueryContext(ctx, `SELECT id, currency FROM accounts WHERE currency <> $1`, home)
	if err != nil {
		return err
	}
	foreign := map[string]string{}
	for rows.Next() {
		var id, cur string
		if err = rows.Scan(&id, &cur); err != nil {
			rows.Close()
			return err
		}
		foreign[id] = cur
	}
	rows.Close()
	if len(foreign) == 0 {
		return nil
	}
	cache, err := fx.LoadCache(ctx, q)
	if err != nil {
		return err
	}
	for i := range d.txns {
		t := &d.txns[i]
		cur, ok := foreign[t.AccountID]
		if !ok {
			continue
		}
		rate, ok := cache.Lookup(t.PostedOn, cur, home)
		if !ok {
			continue
		}
		total := fx.Convert(t.Amount, rate)
		if len(t.Splits) > 0 {
			w := make([]int64, len(t.Splits))
			for j, p := range t.Splits {
				w[j] = int64(p.Amount.Abs())
			}
			parts := money.Apportion(total, w)
			sp := append(t.Splits[:0:0], t.Splits...)
			for j := range sp {
				sp[j].Amount = parts[j]
			}
			t.Splits = sp
		}
		t.Amount = total
	}
	return nil
}

// taxBP reads the optional tax set-aside percentage (S19.22): informational planning money that is a standing line
// equal to a share of the previous month's self-employment income, so it fits the model that income funds next month.
func (s *Service) taxBP(ctx context.Context, q events.DBTX) int {
	var on bool
	var bp int
	if q.QueryRowContext(ctx, `SELECT enabled, set_aside_bp FROM tax_settings WHERE id=1`).Scan(&on, &bp) != nil || !on {
		return 0
	}
	return bp
}
