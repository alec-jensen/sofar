package networth

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Holding is a position in an account. Shares are times 1e6; the per-share purchase price is cents times 1e4.
type Holding struct {
	ID          int64        `json:"id"`
	AccountID   string       `json:"account_id"`
	Symbol      string       `json:"symbol"`
	SharesE6    int64        `json:"shares_e6"`
	MarketValue money.Cents  `json:"market_value"`
	CostBasis   *money.Cents `json:"cost_basis"`
	PriceE4     *int64       `json:"price_e4"`
	Source      string       `json:"source"`
	AsOf        string       `json:"as_of"`
}

// HoldingInput is what a Bridge sync or the owner provides.
type HoldingInput struct {
	AccountID   string
	Symbol      string
	SharesE6    int64
	MarketValue money.Cents
	CostBasis   *money.Cents
	PriceE4     *int64
	Source      string
	AsOf        civil.Date
}

// SetHolding stores (or replaces) a position.
func (s *Service) SetHolding(ctx context.Context, in HoldingInput) error {
	in.Symbol = strings.ToUpper(strings.TrimSpace(in.Symbol))
	if in.Symbol == "" || len(in.Symbol) > 20 || in.SharesE6 < 0 || in.MarketValue < 0 || (in.CostBasis != nil && *in.CostBasis < 0) || (in.PriceE4 != nil && *in.PriceE4 < 0) {
		return fmt.Errorf("%w: a symbol, shares and a value, none negative", ErrInvalid)
	}
	if in.Source == "" {
		in.Source = "manual"
	}
	if in.Source != "manual" && in.Source != "bridge" {
		return fmt.Errorf("%w: source is manual or bridge", ErrInvalid)
	}
	var cost, price any
	if in.CostBasis != nil {
		cost = int64(*in.CostBasis)
	}
	if in.PriceE4 != nil {
		price = *in.PriceE4
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO holdings (account_id, symbol, shares_e6, market_value, cost_basis, price_e4, source, as_of) VALUES ($1,$2,$3,$4,$5,$6,$7,$8::date)
		ON CONFLICT (account_id, symbol) DO UPDATE SET shares_e6=EXCLUDED.shares_e6, market_value=EXCLUDED.market_value, cost_basis=EXCLUDED.cost_basis, price_e4=EXCLUDED.price_e4, source=EXCLUDED.source, as_of=EXCLUDED.as_of`,
		in.AccountID, in.Symbol, in.SharesE6, int64(in.MarketValue), cost, price, in.Source, in.AsOf.String())
	if err != nil && strings.Contains(err.Error(), "foreign key") {
		return ErrNotFound
	}
	return err
}

// DeleteHolding removes a position.
func (s *Service) DeleteHolding(ctx context.Context, accountID, symbol string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM holdings WHERE account_id::text=$1 AND symbol=$2`, accountID, strings.ToUpper(symbol))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Holdings lists an account's positions.
func (s *Service) Holdings(ctx context.Context, accountID string) ([]Holding, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, account_id::text, symbol, shares_e6, market_value, cost_basis, price_e4, source, to_char(as_of,'YYYY-MM-DD') FROM holdings WHERE account_id::text=$1 ORDER BY market_value DESC, symbol`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Holding{}
	for rows.Next() {
		var h Holding
		var cost, price sql.NullInt64
		var mv int64
		if err = rows.Scan(&h.ID, &h.AccountID, &h.Symbol, &h.SharesE6, &mv, &cost, &price, &h.Source, &h.AsOf); err != nil {
			return nil, err
		}
		h.MarketValue = money.Cents(mv)
		if cost.Valid {
			v := money.Cents(cost.Int64)
			h.CostBasis = &v
		}
		if price.Valid {
			h.PriceE4 = &price.Int64
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Service) holdingTotals(ctx context.Context) (map[string]money.Cents, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT account_id::text, sum(market_value) FROM holdings GROUP BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]money.Cents{}
	for rows.Next() {
		var id string
		var v int64
		if err = rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = money.Cents(v)
	}
	return out, rows.Err()
}

// Basis is the cost basis of a position: the reported total when there is one, otherwise shares times the
// per-share purchase price. It reports false when neither is known.
func Basis(h Holding) (money.Cents, bool) {
	if h.CostBasis != nil {
		return *h.CostBasis, true
	}
	if h.PriceE4 != nil {
		// shares (e6) * price (cents e4) = cents e10
		p := h.SharesE6 * *h.PriceE4
		return money.Cents((p + 5_000_000_000) / 10_000_000_000), true
	}
	return 0, false
}

// Position is a holding with its gain.
type Position struct {
	Holding
	Basis   *money.Cents `json:"basis"`
	Gain    *money.Cents `json:"gain"`
	GainBP  *int         `json:"gain_bp"`
	ShareBP int          `json:"allocation_bp"`
}

// Performance is an account's holdings with gain or loss and allocation, set against its balance. The total of
// the holdings is shown beside the balance and is never added to it.
type Performance struct {
	AccountID     string       `json:"account_id"`
	Balance       *money.Cents `json:"balance"`
	BalanceAsOf   *string      `json:"balance_as_of"`
	HoldingsTotal money.Cents  `json:"holdings_total"`
	Disagree      bool         `json:"holdings_disagree"`
	Positions     []Position   `json:"positions"`
	TotalBasis    money.Cents  `json:"total_basis"`
	TotalGain     money.Cents  `json:"total_gain"`
	Contributions money.Cents  `json:"contributions"` // transfers in, net of transfers out, since the first balance
	Growth        money.Cents  `json:"growth"`        // the balance change not explained by contributions
}

// Performance reads an account's holdings and splits its change into contributions and growth.
func (s *Service) Performance(ctx context.Context, accountID string) (Performance, error) {
	p := Performance{AccountID: accountID, Positions: []Position{}}
	var exists bool
	if err := s.DB.QueryRowContext(ctx, `SELECT true FROM accounts WHERE id::text=$1`, accountID).Scan(&exists); err != nil {
		return p, ErrNotFound
	}
	hs, err := s.Holdings(ctx, accountID)
	if err != nil {
		return p, err
	}
	for _, h := range hs {
		p.HoldingsTotal += h.MarketValue
	}
	for _, h := range hs {
		pos := Position{Holding: h}
		if h.MarketValue > 0 && p.HoldingsTotal > 0 {
			pos.ShareBP = int(int64(h.MarketValue) * 10000 / int64(p.HoldingsTotal))
		}
		if b, ok := Basis(h); ok {
			g := h.MarketValue - b
			pos.Basis, pos.Gain = &b, &g
			p.TotalBasis += b
			p.TotalGain += g
			if b > 0 {
				bp := int(int64(g) * 10000 / int64(b))
				pos.GainBP = &bp
			}
		}
		p.Positions = append(p.Positions, pos)
	}
	sort.SliceStable(p.Positions, func(i, j int) bool { return p.Positions[i].MarketValue > p.Positions[j].MarketValue })
	var first, last sql.NullInt64
	var at sql.NullTime
	s.DB.QueryRowContext(ctx, `SELECT (SELECT balance FROM balance_snapshots WHERE account_id::text=$1 AND balance IS NOT NULL ORDER BY pulled_at ASC LIMIT 1),
		(SELECT balance FROM balance_snapshots WHERE account_id::text=$1 AND balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1),
		(SELECT pulled_at FROM balance_snapshots WHERE account_id::text=$1 AND balance IS NOT NULL ORDER BY pulled_at DESC LIMIT 1)`, accountID).Scan(&first, &last, &at)
	if last.Valid {
		b := money.Cents(last.Int64)
		p.Balance = &b
		d := civil.DateOf(at.Time.In(s.Home)).String()
		p.BalanceAsOf = &d
		bal := last.Int64
		p.Disagree = (bal == 0 && p.HoldingsTotal > 0) || (bal != 0 && p.HoldingsTotal > 0 && abs(int64(p.HoldingsTotal)-bal)*100 > abs(bal)*2)
		var contrib sql.NullInt64
		s.DB.QueryRowContext(ctx, `SELECT sum(r.amount) FROM raw_transactions r LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id LEFT JOIN categories c ON c.id = o.category_id LEFT JOIN category_groups g ON g.id = c.group_id
			WHERE r.account_id::text=$1 AND r.retired_at IS NULL AND NOT r.pending AND (g.bucket IN ('savings') OR o.type = 'transfer' OR c.id IN ('transfer','investments','general_savings'))`, accountID).Scan(&contrib)
		if contrib.Valid {
			p.Contributions = money.Cents(contrib.Int64)
		}
		if first.Valid {
			p.Growth = money.Cents(last.Int64-first.Int64) - p.Contributions
		}
	}
	return p, nil
}

// Price is a source of per-share prices for manually tracked holdings.
type PriceSource interface {
	Price(ctx context.Context, symbol string) (priceE4 int64, asOf civil.Date, err error)
}

// Revalue sets the market value of every manual holding of a symbol from a price (cents times 1e4 per share).
// This is how a pluggable price source, or the owner typing a price, updates positions the Bridge does not report.
func (s *Service) Revalue(ctx context.Context, symbol string, priceE4 int64, on civil.Date) (int, error) {
	if priceE4 <= 0 {
		return 0, fmt.Errorf("%w: a price is positive", ErrInvalid)
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE holdings SET market_value = ((shares_e6::numeric * $2::numeric) / 10000000000)::bigint, as_of=$3::date WHERE symbol=$1 AND source='manual'`, strings.ToUpper(symbol), priceE4, on.String())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
