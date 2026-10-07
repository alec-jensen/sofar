package receipts

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/store"
)

// MaxOrderRows bounds one import.
const MaxOrderRows = 20000

// Line is one item of an order history.
type Line struct {
	ID      int64  `json:"id"`
	OrderID string `json:"order_id"`
	Date    string `json:"date"`
	Title   string `json:"title"`
	Amount  int64  `json:"amount"`
	Seq     int    `json:"-"`
}

var headerAliases = map[string][]string{
	"order":  {"order id", "order_id", "orderid", "order number"},
	"date":   {"order date", "date", "ordered on"},
	"title":  {"title", "product name", "item", "description", "item name"},
	"amount": {"item total", "total owed", "total", "item subtotal", "price"},
}

func moneyCents(s string) (int64, bool) {
	s = strings.TrimSpace(strings.NewReplacer("$", "", ",", "", " ", "").Replace(s))
	neg := strings.HasPrefix(s, "-") || strings.HasPrefix(s, "(")
	s = strings.Trim(s, "-()")
	if s == "" {
		return 0, false
	}
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 2 {
		return 0, false
	}
	for len(frac) < 2 {
		frac += "0"
	}
	var w, f int64
	if _, err := fmt.Sscanf(whole+" "+frac, "%d %d", &w, &f); err != nil || w < 0 || w > 1<<40 {
		return 0, false
	}
	v := w*100 + f
	if neg {
		v = -v
	}
	return v, true
}

func orderDate(s string) (civil.Date, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		if d, err := civil.ParseDate(s[:10]); err == nil {
			return d, true
		}
	}
	for _, layout := range []string{"1/2/2006", "01/02/2006", "January 2, 2006", "Jan 2, 2006", "2 January 2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return civil.DateOf(t), true
		}
	}
	return civil.Date{}, false
}

// ParseOrders reads an order-history CSV (Amazon's "request my data" and order-report layouts, among
// others): it finds the order id, date, title and amount columns by header name. Refunded or free
// lines (zero or negative) are skipped. Each line carries a sequence number among identical lines of
// the same order, so reading the same file twice yields the same lines.
func ParseOrders(r io.Reader) ([]Line, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	head, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: that does not look like an order history file", ErrInvalid)
	}
	col := map[string]int{}
	for i, h := range head {
		h = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")))
		for key, names := range headerAliases {
			for _, n := range names {
				if h == n {
					if _, ok := col[key]; !ok {
						col[key] = i
					}
				}
			}
		}
	}
	for _, need := range []string{"order", "date", "title", "amount"} {
		if _, ok := col[need]; !ok {
			return nil, fmt.Errorf("%w: i could not find the %s column (looking for %s)", ErrInvalid, need, strings.Join(headerAliases[need], ", "))
		}
	}
	var out []Line
	seen := map[string]int{}
	for rows := 0; ; rows++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: a row could not be read", ErrInvalid)
		}
		if rows >= MaxOrderRows {
			return nil, fmt.Errorf("%w: that file has more than %d rows", ErrInvalid, MaxOrderRows)
		}
		get := func(k string) string {
			if i := col[k]; i < len(rec) {
				return rec[i]
			}
			return ""
		}
		amt, ok := moneyCents(get("amount"))
		d, dok := orderDate(get("date"))
		id := normalize.Sanitize(get("order"))
		title := normalize.Sanitize(get("title"))
		if !ok || !dok || amt <= 0 || id == "" || title == "" {
			continue
		}
		k := fmt.Sprintf("%s|%s|%d|%s", id, title, amt, d)
		out = append(out, Line{OrderID: id, Date: d.String(), Title: title, Amount: amt, Seq: seen[k]})
		seen[k]++
	}
	return out, nil
}

// ImportOrders stores the lines it has not seen before. It returns how many were new.
func (s *Service) ImportOrders(ctx context.Context, lines []Line) (int, error) {
	n := 0
	for _, l := range lines {
		res, err := s.DB.ExecContext(ctx, `INSERT INTO order_lines (order_id, ordered_on, title, amount, seq) VALUES ($1,$2::date,$3,$4,$5) ON CONFLICT DO NOTHING`, l.OrderID, l.Date, l.Title, l.Amount, l.Seq)
		if err != nil {
			return n, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// ChargeMatch is a charge and the order lines that paid for it.
type ChargeMatch struct {
	TxnID       string    `json:"txn_id"`
	Date        string    `json:"date"`
	Amount      int64     `json:"amount"`
	Description string    `json:"description"`
	Lines       []Line    `json:"lines"`
	Orders      []string  `json:"orders"`
	Ambiguous   bool      `json:"ambiguous"`
	Choices     [][]int64 `json:"choices,omitempty"` // line ids of each way it could add up
}

// maxSubsetItems bounds the search for a combination of orders that adds up to a charge.
const maxSubsetItems = 16

// MatchCharges looks at charges whose description contains one of the words (default amazon and amzn),
// and finds the order lines that add up to each one. One charge may cover several orders. An exact
// sum within a window of days after the order is a match; if more than one combination of equal size
// fits, the charge is left alone and the choices are returned. Nothing is split here.
func (s *Service) MatchCharges(ctx context.Context, words []string) ([]ChargeMatch, error) {
	if len(words) == 0 {
		words = []string{"amazon", "amzn"}
	}
	var conds []string
	var args []any
	for _, w := range words {
		args = append(args, "%"+strings.NewReplacer(`%`, `\%`, `_`, `\_`).Replace(strings.ToLower(w))+"%")
		conds = append(conds, fmt.Sprintf("lower(x.description) LIKE $%d", len(args)))
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT x.id, to_char(coalesce(x.transacted_on, x.posted_on),'YYYY-MM-DD'), x.amount, x.description
		FROM raw_transactions x LEFT JOIN transaction_overlays o ON o.raw_txn_id = x.id
		WHERE x.amount < 0 AND x.retired_at IS NULL AND coalesce(o.hidden,false)=false AND NOT EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id=x.id)
		  AND NOT EXISTS (SELECT 1 FROM order_lines l WHERE l.charge_txn_id = x.id) AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY x.posted_on DESC LIMIT 300`, args...)
	if err != nil {
		return nil, err
	}
	type charge struct {
		id, date, desc string
		amount         int64
	}
	var charges []charge
	for rows.Next() {
		var c charge
		if err = rows.Scan(&c.id, &c.date, &c.amount, &c.desc); err != nil {
			rows.Close()
			return nil, err
		}
		charges = append(charges, c)
	}
	rows.Close()

	var out []ChargeMatch
	for _, c := range charges {
		d, _ := civil.ParseDate(c.date)
		lr, err := s.DB.QueryContext(ctx, `SELECT id, order_id, to_char(ordered_on,'YYYY-MM-DD'), title, amount FROM order_lines
			WHERE state='open' AND ordered_on BETWEEN $1::date AND $2::date ORDER BY order_id, id`, d.AddDays(-14).String(), d.AddDays(1).String())
		if err != nil {
			return nil, err
		}
		var lines []Line
		for lr.Next() {
			var l Line
			if err = lr.Scan(&l.ID, &l.OrderID, &l.Date, &l.Title, &l.Amount); err != nil {
				lr.Close()
				return nil, err
			}
			lines = append(lines, l)
		}
		lr.Close()
		// whole orders first (a charge usually covers all of an order, or several orders), then single lines
		groups := map[string][]Line{}
		var order []string
		for _, l := range lines {
			if _, ok := groups[l.OrderID]; !ok {
				order = append(order, l.OrderID)
			}
			groups[l.OrderID] = append(groups[l.OrderID], l)
		}
		var units [][]Line
		for _, id := range order {
			units = append(units, groups[id])
		}
		sols := subsetSums(units, -c.amount)
		if len(sols) == 0 {
			var single [][]Line
			for _, l := range lines {
				single = append(single, []Line{l})
			}
			sols = subsetSums(single, -c.amount)
			units = single
		}
		if len(sols) == 0 {
			continue
		}
		m := ChargeMatch{TxnID: c.id, Date: c.date, Amount: c.amount, Description: c.desc}
		if len(sols) > 1 {
			m.Ambiguous = true
			for _, sol := range sols {
				var ids []int64
				for _, i := range sol {
					for _, l := range units[i] {
						ids = append(ids, l.ID)
					}
				}
				m.Choices = append(m.Choices, ids)
			}
			out = append(out, m)
			continue
		}
		seen := map[string]bool{}
		for _, i := range sols[0] {
			for _, l := range units[i] {
				m.Lines = append(m.Lines, l)
				if !seen[l.OrderID] {
					seen[l.OrderID] = true
					m.Orders = append(m.Orders, l.OrderID)
				}
			}
		}
		ids := make([]int64, len(m.Lines))
		for i, l := range m.Lines {
			ids[i] = l.ID
		}
		if _, err = s.DB.ExecContext(ctx, `UPDATE order_lines SET charge_txn_id=$1, state='matched' WHERE id = ANY($2::bigint[])`, c.id, store.Int64Array(ids)); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// subsetSums returns the smallest-size combinations of units (by index) whose line amounts add to target.
// Only the smallest size counts: a charge for two orders is not also "explained" by seven small ones.
func subsetSums(units [][]Line, target int64) [][]int {
	if len(units) == 0 || len(units) > maxSubsetItems || target <= 0 {
		return nil
	}
	sums := make([]int64, len(units))
	for i, u := range units {
		for _, l := range u {
			sums[i] += l.Amount
		}
	}
	var best [][]int
	bestSize := 0
	for mask := 1; mask < 1<<len(units); mask++ {
		var sum int64
		size := 0
		for i := range units {
			if mask&(1<<i) != 0 {
				sum += sums[i]
				size++
			}
		}
		if sum != target || (bestSize != 0 && size > bestSize) {
			continue
		}
		if bestSize == 0 || size < bestSize {
			best, bestSize = nil, size
		}
		var idx []int
		for i := range units {
			if mask&(1<<i) != 0 {
				idx = append(idx, i)
			}
		}
		best = append(best, idx)
	}
	sort.SliceStable(best, func(i, j int) bool { return fmt.Sprint(best[i]) < fmt.Sprint(best[j]) })
	return best
}

// ChooseCharge settles an ambiguous charge with the line ids the owner picked.
func (s *Service) ChooseCharge(ctx context.Context, txnID string, lineIDs []int64) error {
	var total int64
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(amount),0), count(*) FROM order_lines WHERE id = ANY($1::bigint[]) AND state='open'`, store.Int64Array(lineIDs)).Scan(&total, &n); err != nil {
		return err
	}
	var amt int64
	if err := s.DB.QueryRowContext(ctx, `SELECT -amount FROM raw_transactions WHERE id=$1`, txnID).Scan(&amt); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	if n != len(lineIDs) || n == 0 || total != amt {
		return fmt.Errorf("%w: those lines do not add up to the charge", ErrInvalid)
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE order_lines SET charge_txn_id=$1, state='matched' WHERE id = ANY($2::bigint[])`, txnID, store.Int64Array(lineIDs))
	return err
}

// ProposeCharge turns a matched charge's order lines into a split proposal.
func (s *Service) ProposeCharge(ctx context.Context, txnID string) (Proposal, error) {
	t, err := s.Ledger.Get(ctx, txnID)
	if err != nil {
		return Proposal{}, ErrNotFound
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT title, amount FROM order_lines WHERE charge_txn_id=$1 ORDER BY id`, txnID)
	if err != nil {
		return Proposal{}, err
	}
	defer rows.Close()
	var items []Item
	for rows.Next() {
		var it Item
		if err = rows.Scan(&it.Description, &it.Amount); err != nil {
			return Proposal{}, err
		}
		items = append(items, it)
	}
	if len(items) == 0 {
		return Proposal{}, fmt.Errorf("%w: no order lines are matched to that charge", ErrInvalid)
	}
	return s.ProposeItems(ctx, t, items)
}

// MarkItemized records that a matched charge has been split.
func (s *Service) MarkItemized(ctx context.Context, tx *sql.Tx, txnID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE order_lines SET state='itemized' WHERE charge_txn_id=$1`, txnID)
	return err
}
