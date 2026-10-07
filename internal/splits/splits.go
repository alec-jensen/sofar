// Package splits holds what sits around split transactions (S19.6): learned
// split suggestions, refunds allocated across the parts of a split, and typed
// tags that are learned like categories. The split itself is a ledger overlay
// event; nothing here writes budget tables.
package splits

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
)

// Errors.
var (
	ErrNotFound = errors.New("splits: not found")
	ErrInvalid  = errors.New("splits: invalid request")
)

// Service is the split helper.
type Service struct {
	DB     *sql.DB
	Ledger *ledger.Service
	Links  *links.Service
	Now    func() time.Time
}

// New builds a Service.
func New(db *sql.DB, led *ledger.Service, lk *links.Service) *Service {
	return &Service{DB: db, Ledger: led, Links: lk, Now: time.Now}
}

// Share is one category's portion of a split, in whole percent.
type Share struct {
	CategoryID string `json:"category_id"`
	Percent    int    `json:"percent"`
}

// Suggestion is a learned split for a merchant.
type Suggestion struct {
	Merchant string `json:"merchant"`
	Shares   []Share
	Evidence int // how many earlier splits it comes from
}

// Parts turns shares into ledger parts for a transaction total (signed). A part
// that would round to nothing is folded into the first one.
func Parts(total money.Cents, shares []Share) []ledger.SplitPart {
	w := make([]int64, len(shares))
	for i, s := range shares {
		w[i] = int64(s.Percent)
	}
	amounts := money.Apportion(total, w)
	var out []ledger.SplitPart
	for i, a := range amounts {
		if a == 0 {
			continue
		}
		out = append(out, ledger.SplitPart{Amount: int64(a), CategoryID: shares[i].CategoryID})
	}
	return out
}

// Suggest looks at how the owner split earlier transactions at the same merchant. Two or
// more earlier splits into the same categories, with shares within five points of each
// other, make a suggestion; it is shown, never applied.
func (s *Service) Suggest(ctx context.Context, txnID string) (*Suggestion, error) {
	t, err := s.Ledger.Get(ctx, txnID)
	if err != nil {
		return nil, ErrNotFound
	}
	if len(t.Splits) > 0 {
		return nil, nil // already split
	}
	key := normalize.MerchantKey(t.Description)
	if key == "" {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.description, r.amount, sp.part_no, sp.category_id, sp.amount
		FROM txn_splits sp JOIN raw_transactions r ON r.id = sp.raw_txn_id
		WHERE r.id <> $1 AND r.posted_on > $2 ORDER BY r.posted_on DESC, r.id, sp.part_no`, txnID, t.PostedOn.AddDays(-540).String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type split struct {
		cats    []string
		percent map[string]float64
	}
	byTxn := map[string]*split{}
	var order []string
	for rows.Next() {
		var id, desc, cat string
		var total, amt int64
		var part int
		if err = rows.Scan(&id, &desc, &total, &part, &cat, &amt); err != nil {
			return nil, err
		}
		if normalize.MerchantKey(desc) != key || total == 0 {
			continue
		}
		sp := byTxn[id]
		if sp == nil {
			sp = &split{percent: map[string]float64{}}
			byTxn[id] = sp
			order = append(order, id)
		}
		sp.cats = append(sp.cats, cat)
		sp.percent[cat] += float64(amt) * 100 / float64(total)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	type group struct {
		cats []string
		seen []*split
	}
	groups := map[string]*group{}
	var gorder []string
	for _, id := range order {
		sp := byTxn[id]
		cs := append([]string(nil), sp.cats...)
		sort.Strings(cs)
		k := strings.Join(cs, ",")
		g := groups[k]
		if g == nil {
			g = &group{cats: cs}
			groups[k] = g
			gorder = append(gorder, k)
		}
		g.seen = append(g.seen, sp)
	}
	var best *group
	for _, k := range gorder {
		g := groups[k]
		if len(g.seen) < 2 || len(g.cats) < 2 {
			continue
		}
		// consistent: every category's share within five points of the average
		ok := true
		for _, c := range g.cats {
			var lo, hi float64 = 1e9, -1e9
			for _, sp := range g.seen {
				lo, hi = min(lo, sp.percent[c]), max(hi, sp.percent[c])
			}
			if hi-lo > 5 {
				ok = false
			}
		}
		if ok && (best == nil || len(g.seen) > len(best.seen)) {
			best = g
		}
	}
	if best == nil {
		return nil, nil
	}
	w := make([]int64, len(best.cats))
	for i, c := range best.cats {
		var sum float64
		for _, sp := range best.seen {
			sum += sp.percent[c]
		}
		w[i] = int64(sum / float64(len(best.seen)) * 100)
	}
	pct := money.Apportion(100, w)
	out := &Suggestion{Merchant: key, Evidence: len(best.seen)}
	for i, c := range best.cats {
		if pct[i] > 0 {
			out.Shares = append(out.Shares, Share{CategoryID: c, Percent: int(pct[i])})
		}
	}
	sort.SliceStable(out.Shares, func(i, j int) bool { return out.Shares[i].Percent > out.Shares[j].Percent })
	return out, nil
}

// Allocation is what AllocateRefund did to one part.
type Allocation struct {
	PartNo int   `json:"part_no"`
	Amount int64 `json:"amount"`
}

// AllocateRefund links a refund (money in) to an expense. A split expense gets the refund
// spread across its parts in proportion to their sizes, each part taking no more than it has
// left; whatever cannot be placed stays on the refund. Each link is tentative for the owner to look at.
func (s *Service) AllocateRefund(ctx context.Context, tx *sql.Tx, actor events.Actor, refundID, expenseID string) ([]Allocation, error) {
	exp, err := s.Ledger.Get(ctx, expenseID)
	if err != nil {
		return nil, ErrNotFound
	}
	if exp.Amount >= 0 {
		return nil, fmt.Errorf("%w: that is not an expense", ErrInvalid)
	}
	left, err := s.Links.PaymentRemaining(ctx, tx, refundID)
	if err != nil {
		return nil, err
	}
	if left <= 0 {
		return nil, fmt.Errorf("%w: that refund is already fully placed", ErrInvalid)
	}
	var out []Allocation
	if len(exp.Splits) == 0 {
		l, err := s.Links.Create(ctx, tx, actor, links.Params{PaymentID: refundID, ExpenseID: expenseID})
		if err != nil {
			return nil, wrap(err)
		}
		return []Allocation{{Amount: l.Amount}}, nil
	}
	remaining := make([]int64, len(exp.Splits))
	weights := make([]int64, len(exp.Splits))
	for i, p := range exp.Splits {
		r, err := s.Links.Remaining(ctx, tx, expenseID, &exp.Splits[i].PartNo)
		if err != nil {
			return nil, err
		}
		remaining[i] = r
		weights[i] = int64(p.Amount.Abs())
	}
	var room int64
	for _, r := range remaining {
		room += r
	}
	to := min(left, room)
	want := make([]int64, len(weights))
	for i, a := range money.Apportion(money.Cents(to), weights) {
		want[i] = int64(a)
	}
	// a part cannot take more than it has left; the overflow goes to parts with room
	for pass := 0; pass < len(want); pass++ {
		var over int64
		for i := range want {
			if want[i] > remaining[i] {
				over += want[i] - remaining[i]
				want[i] = remaining[i]
			}
		}
		if over == 0 {
			break
		}
		for i := range want {
			if over == 0 {
				break
			}
			take := min(over, remaining[i]-want[i])
			want[i] += take
			over -= take
		}
	}
	for i, p := range exp.Splits {
		if want[i] <= 0 {
			continue
		}
		part := p.PartNo
		l, err := s.Links.Create(ctx, tx, actor, links.Params{PaymentID: refundID, ExpenseID: expenseID, PartNo: &part, Amount: want[i]})
		if err != nil {
			return nil, wrap(err)
		}
		out = append(out, Allocation{PartNo: part, Amount: l.Amount})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: nothing left on that expense to refund", ErrInvalid)
	}
	return out, nil
}

func wrap(err error) error {
	if errors.Is(err, links.ErrInvalid) {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return err
}
