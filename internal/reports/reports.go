// Package reports builds the reports of S19.20: spending by category, group, merchant or tag over time,
// income against spending, net cash flow, the savings rate, plan history, a cash-flow sankey, pace
// against plan, and a builder that runs any search over any grouping. Everything is read from the
// ledger and the stored snapshots; nothing here changes a number.
package reports

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/search"
)

// Errors.
var (
	ErrNotFound = errors.New("reports: not found")
	ErrInvalid  = errors.New("reports: invalid request")
)

// MaxMonths bounds a report's range.
const MaxMonths = 60

// Service builds reports.
type Service struct {
	DB   *sql.DB
	Rec  *recompute.Service
	Now  func() time.Time
	Home *time.Location
}

// New builds a Service.
func New(db *sql.DB, rec *recompute.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Rec: rec, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// Spec describes a report.
type Spec struct {
	Metric  string `json:"metric"`   // spend, income, net, saved, count
	GroupBy string `json:"group_by"` // category, group, bucket, merchant, tag, account, month, none
	From    string `json:"from"`     // 2026-01
	To      string `json:"to"`
	Query   string `json:"query"` // the search language narrows what is counted
	Limit   int    `json:"limit"` // rows before the rest roll into "other"
}

var metrics = map[string]bool{"spend": true, "income": true, "net": true, "saved": true, "count": true}
var groupings = map[string]bool{"category": true, "group": true, "bucket": true, "merchant": true, "tag": true, "account": true, "month": true, "none": true}

// Row is one line of a report with a value per month.
type Row struct {
	Key    string        `json:"key"`
	Label  string        `json:"label"`
	Total  money.Cents   `json:"total"`
	Series []money.Cents `json:"series"`
}

// Result is a report.
type Result struct {
	Spec     Spec          `json:"spec"`
	Months   []string      `json:"months"`
	Rows     []Row         `json:"rows"`
	Totals   []money.Cents `json:"totals"` // per month
	Total    money.Cents   `json:"total"`
	Income   money.Cents   `json:"income"`
	Spent    money.Cents   `json:"spent"`
	Saved    money.Cents   `json:"saved"`
	Warnings []string      `json:"warnings"`
}

func (s *Service) normalize(sp Spec) (Spec, civil.YearMonth, civil.YearMonth, error) {
	if sp.Metric == "" {
		sp.Metric = "spend"
	}
	if sp.GroupBy == "" {
		sp.GroupBy = "category"
	}
	if !metrics[sp.Metric] || !groupings[sp.GroupBy] {
		return sp, civil.YearMonth{}, civil.YearMonth{}, fmt.Errorf("%w: unknown metric or grouping", ErrInvalid)
	}
	cur := s.today().Month()
	to, from := cur, cur.AddMonths(-5)
	var err error
	if sp.To != "" {
		if to, err = civil.ParseYearMonth(sp.To); err != nil {
			return sp, from, to, fmt.Errorf("%w: months look like 2026-10", ErrInvalid)
		}
	}
	if sp.From != "" {
		if from, err = civil.ParseYearMonth(sp.From); err != nil {
			return sp, from, to, fmt.Errorf("%w: months look like 2026-10", ErrInvalid)
		}
	} else if sp.To != "" {
		from = to.AddMonths(-5)
	}
	if to.Before(from) || (to.Y*12+int(to.M))-(from.Y*12+int(from.M)) >= MaxMonths {
		return sp, from, to, fmt.Errorf("%w: a report covers 1 to %d months", ErrInvalid, MaxMonths)
	}
	if sp.Limit <= 0 || sp.Limit > 100 {
		sp.Limit = 12
	}
	if len(sp.Query) > 500 {
		return sp, from, to, fmt.Errorf("%w: the query is too long", ErrInvalid)
	}
	sp.From, sp.To = from.String(), to.String()
	return sp, from, to, nil
}

type line struct {
	date     civil.Date
	month    civil.YearMonth
	amount   money.Cents // signed, netted by links
	category string
	catName  string
	bucket   string
	group    string
	desc     string
	tags     []string
	account  string
}

// lines reads every counted line in a range: split parts in their own categories, amounts netted by the
// links that pay them back, pending and hidden rows left out (the same things the engine leaves out).
func (s *Service) lines(ctx context.Context, from, to civil.YearMonth, query string) ([]line, error) {
	q := search.Parse(query, s.today())
	where, args, hidden := q.Where(3)
	hide := " AND coalesce(o.hidden,false) = false"
	if hidden {
		hide = ""
	}
	// $1 and $2 are the first and last day of the range, by the month each line is counted in
	sqlText := `
WITH base AS (
  SELECT r.id AS id, coalesce(r.transacted_on, r.posted_on) AS d, coalesce(o.month_override, date_trunc('month', coalesce(r.transacted_on, r.posted_on))::date) AS m,
         r.description AS description, a.name AS account,
         CASE WHEN r.amount < 0 THEN r.amount + coalesce((SELECT sum(l.amount) FROM links l WHERE l.expense_txn_id = r.id AND l.part_no IS NULL AND l.state IN ('tentative','confirmed')),0)
              ELSE r.amount - coalesce((SELECT sum(l.amount) FROM links l WHERE l.payment_txn_id = r.id AND l.state IN ('tentative','confirmed')),0) END AS amount,
         coalesce(o.category_id,'') AS category_id, to_json(coalesce(o.tags,'{}'::text[])) AS tags
  FROM raw_transactions r JOIN accounts a ON a.id = r.account_id AND a.kind IN ('budget','tracked')
  LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
  LEFT JOIN categories c ON c.id = o.category_id
  LEFT JOIN import_batches ib ON ib.id = r.import_batch_id
  WHERE r.retired_at IS NULL AND NOT r.pending AND (ib.id IS NULL OR ib.status <> 'undone')` + hide + ` AND (` + where + `)
    AND NOT EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id = r.id)
  UNION ALL
  SELECT r.id, coalesce(r.transacted_on, r.posted_on), coalesce(o.month_override, date_trunc('month', coalesce(r.transacted_on, r.posted_on))::date), r.description, a.name,
         sp.amount + CASE WHEN sp.amount < 0 THEN coalesce((SELECT sum(l.amount) FROM links l WHERE l.expense_txn_id = r.id AND l.part_no = sp.part_no AND l.state IN ('tentative','confirmed')),0) ELSE 0 END,
         sp.category_id, to_json(sp.tags || coalesce(o.tags,'{}'::text[]))
  FROM txn_splits sp JOIN raw_transactions r ON r.id = sp.raw_txn_id JOIN accounts a ON a.id = r.account_id AND a.kind IN ('budget','tracked')
  LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
  LEFT JOIN categories c ON c.id = o.category_id
  LEFT JOIN import_batches ib ON ib.id = r.import_batch_id
  WHERE r.retired_at IS NULL AND NOT r.pending AND (ib.id IS NULL OR ib.status <> 'undone')` + hide + ` AND (` + where + `)
)
SELECT b.d, b.m, b.amount, b.category_id, coalesce(c.name,''), coalesce(g.bucket,''), coalesce(g.name,''), b.description, b.tags, b.account
FROM base b LEFT JOIN categories c ON c.id = b.category_id LEFT JOIN category_groups g ON g.id = c.group_id
WHERE b.m BETWEEN $1::date AND $2::date ORDER BY b.m, b.id`
	all := append([]any{from.First().String(), to.First().String()}, args...)
	rows, err := s.DB.QueryContext(ctx, sqlText, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []line
	for rows.Next() {
		var l line
		var m, dd time.Time
		var amt int64
		var tags []byte
		if err = rows.Scan(&dd, &m, &amt, &l.category, &l.catName, &l.bucket, &l.group, &l.desc, &tags, &l.account); err != nil {
			return nil, err
		}
		l.date, l.month, l.amount = civil.DateOf(dd), civil.DateOf(m).Month(), money.Cents(amt)
		json.Unmarshal(tags, &l.tags)
		out = append(out, l)
	}
	return out, rows.Err()
}

func isSpendBucket(b string) bool {
	return b == "spending" || b == "bills" || b == "subscriptions" || b == ""
}

// contribution is what a line adds to the metric.
func contribution(metric string, l line) money.Cents {
	switch metric {
	case "spend":
		if isSpendBucket(l.bucket) && !(l.bucket == "" && l.amount > 0) {
			return -l.amount // an outflow counts positive; a refund in the same category counts against it
		}
	case "income":
		if l.bucket == "income" && l.amount > 0 {
			return l.amount
		}
	case "saved":
		if l.bucket == "savings" {
			return -l.amount
		}
	case "count":
		if l.amount != 0 {
			return 1
		}
	case "net":
		if l.bucket == "income" && l.amount > 0 {
			return l.amount
		}
		if isSpendBucket(l.bucket) && !(l.bucket == "" && l.amount > 0) {
			return l.amount
		}
	}
	return 0
}

func keysFor(group string, l line) []struct{ key, label string } {
	type kl = struct{ key, label string }
	switch group {
	case "category":
		if l.category == "" {
			return []kl{{"", "uncategorized"}}
		}
		return []kl{{l.category, l.catName}}
	case "group":
		if l.group == "" {
			return []kl{{"", "uncategorized"}}
		}
		return []kl{{l.group, l.group}}
	case "bucket":
		if l.bucket == "" {
			return []kl{{"", "uncategorized"}}
		}
		return []kl{{l.bucket, l.bucket}}
	case "merchant":
		k := normalize.MerchantKey(l.desc)
		if k == "" {
			k = "unknown"
		}
		return []kl{{k, k}}
	case "tag":
		if len(l.tags) == 0 {
			return []kl{{"", "untagged"}}
		}
		seen := map[string]bool{}
		var out []kl
		for _, t := range l.tags {
			t = strings.ToLower(strings.TrimSpace(t))
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, kl{t, t})
			}
		}
		return out
	case "account":
		return []kl{{l.account, l.account}}
	case "month":
		return []kl{{l.month.String(), l.month.String()}}
	}
	return []kl{{"all", "total"}}
}

// Run builds a report from a spec.
func (s *Service) Run(ctx context.Context, sp Spec) (Result, error) {
	sp, from, to, err := s.normalize(sp)
	if err != nil {
		return Result{}, err
	}
	ls, err := s.lines(ctx, from, to, sp.Query)
	if err != nil {
		return Result{}, err
	}
	res := Result{Spec: sp, Months: []string{}, Rows: []Row{}, Warnings: search.Parse(sp.Query, s.today()).Warnings}
	if res.Warnings == nil {
		res.Warnings = []string{}
	}
	idx := map[civil.YearMonth]int{}
	for m := from; !to.Before(m); m = m.Next() {
		idx[m] = len(res.Months)
		res.Months = append(res.Months, m.String())
	}
	res.Totals = make([]money.Cents, len(res.Months))
	rows := map[string]*Row{}
	for _, l := range ls {
		i := idx[l.month]
		res.Income += contribution("income", l)
		res.Spent += contribution("spend", l)
		res.Saved += contribution("saved", l)
		c := contribution(sp.Metric, l)
		if c == 0 {
			continue
		}
		res.Totals[i] += c
		res.Total += c
		for _, kl := range keysFor(sp.GroupBy, l) {
			r := rows[kl.key]
			if r == nil {
				r = &Row{Key: kl.key, Label: kl.label, Series: make([]money.Cents, len(res.Months))}
				rows[kl.key] = r
			}
			r.Series[i] += c
			r.Total += c
		}
	}
	var list []*Row
	for _, r := range rows {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool {
		if sp.GroupBy == "month" {
			return list[i].Key < list[j].Key
		}
		a, b := list[i].Total, list[j].Total
		return a > b || a == b && list[i].Key < list[j].Key
	})
	for i, r := range list {
		if i < sp.Limit || sp.GroupBy == "month" {
			res.Rows = append(res.Rows, *r)
			continue
		}
		if i == sp.Limit {
			res.Rows = append(res.Rows, Row{Key: "other", Label: "other", Series: make([]money.Cents, len(res.Months))})
		}
		o := &res.Rows[len(res.Rows)-1]
		o.Total += r.Total
		for k, v := range r.Series {
			o.Series[k] += v
		}
	}
	return res, nil
}

// CSV writes a result as a spreadsheet: a row per line, a column per month, and a total.
func (r Result) CSV(w io.Writer) error {
	cw := csv.NewWriter(w)
	head := append([]string{"label"}, r.Months...)
	head = append(head, "total")
	if err := cw.Write(head); err != nil {
		return err
	}
	f := func(c money.Cents) string {
		if r.Spec.Metric == "count" {
			return fmt.Sprint(int64(c))
		}
		return fmt.Sprintf("%d.%02d", int64(c)/100, abs64(int64(c))%100)
	}
	cell := func(v string) string {
		// a spreadsheet would run a cell that starts like a formula; bank strings are untrusted
		if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
			return "'" + v
		}
		return v
	}
	for _, row := range r.Rows {
		rec := []string{cell(row.Label)}
		for _, v := range row.Series {
			rec = append(rec, f(v))
		}
		if err := cw.Write(append(rec, f(row.Total))); err != nil {
			return err
		}
	}
	tot := []string{"total"}
	for _, v := range r.Totals {
		tot = append(tot, f(v))
	}
	if err := cw.Write(append(tot, f(r.Total))); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// ---- plan history ----

// PlanMonth is one month of the plan's own history.
type PlanMonth struct {
	Month          string      `json:"month"`
	Plan           money.Cents `json:"plan"`
	Fixed          money.Cents `json:"fixed"`
	SpendBase      money.Cents `json:"spend_base"`
	Pot            money.Cents `json:"pot"`
	PotUnallocated money.Cents `json:"pot_unallocated"`
	Overcommitted  money.Cents `json:"overcommitted"`
	OverspendGross money.Cents `json:"overspend_gross"`
	Absorbed       money.Cents `json:"absorbed"`
	Income         money.Cents `json:"income"`
}

// PlanHistory reads the stored snapshots for a range of months: plan, pot, spend base and what the
// spend base absorbed. Months without a snapshot are left out.
func (s *Service) PlanHistory(ctx context.Context, from, to civil.YearMonth) ([]PlanMonth, error) {
	if to.Before(from) || (to.Y*12+int(to.M))-(from.Y*12+int(from.M)) >= MaxMonths {
		return nil, fmt.Errorf("%w: a report covers 1 to %d months", ErrInvalid, MaxMonths)
	}
	out := []PlanMonth{}
	for m := from; !to.Before(m); m = m.Next() {
		snap, err := s.Rec.GetSnapshot(ctx, s.DB, m)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		st := snap.State
		var absorbed money.Cents
		for _, a := range st.Absorption {
			absorbed += a.Amount
		}
		out = append(out, PlanMonth{Month: m.String(), Plan: st.Plan, Fixed: st.Fixed, SpendBase: st.SpendBase, Pot: st.Pot, PotUnallocated: st.PotUnallocated,
			Overcommitted: st.Overcommitted, OverspendGross: st.OverspendGross, Absorbed: absorbed, Income: st.Income})
	}
	return out, nil
}

// ---- sankey ----

// Node and Link make the cash-flow diagram: where money came from and where it went.
type Node struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Side  string `json:"side"` // source, hub, sink
}

// Link carries an amount from one node to another.
type Link struct {
	Source string      `json:"source"`
	Target string      `json:"target"`
	Value  money.Cents `json:"value"`
}

// Sankey is the cash-flow diagram of a range.
type Sankey struct {
	Nodes []Node `json:"nodes"`
	Links []Link `json:"links"`
}

// Sankey builds income by category on the left, one hub, and spending by group, savings and what was left on the right.
func (s *Service) Sankey(ctx context.Context, from, to civil.YearMonth) (Sankey, error) {
	if to.Before(from) || (to.Y*12+int(to.M))-(from.Y*12+int(from.M)) >= MaxMonths {
		return Sankey{}, fmt.Errorf("%w: a report covers 1 to %d months", ErrInvalid, MaxMonths)
	}
	ls, err := s.lines(ctx, from, to, "")
	if err != nil {
		return Sankey{}, err
	}
	income := map[string]money.Cents{}
	spend := map[string]money.Cents{}
	var inc, spent, saved money.Cents
	for _, l := range ls {
		switch c := contribution("income", l); {
		case c > 0:
			name := l.catName
			if name == "" {
				name = "income"
			}
			income[name] += c
			inc += c
		}
		if c := contribution("spend", l); c != 0 {
			name := l.group
			if name == "" {
				name = "uncategorized"
			}
			spend[name] += c
			spent += c
		}
		saved += contribution("saved", l)
	}
	sk := Sankey{Nodes: []Node{{ID: "hub", Label: "your money", Side: "hub"}}, Links: []Link{}}
	add := func(prefix string, m map[string]money.Cents, side string, toHub bool) {
		var keys []string
		for k, v := range m {
			if v > 0 {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] || m[keys[i]] == m[keys[j]] && keys[i] < keys[j] })
		for _, k := range keys {
			id := prefix + ":" + k
			sk.Nodes = append(sk.Nodes, Node{ID: id, Label: k, Side: side})
			if toHub {
				sk.Links = append(sk.Links, Link{Source: id, Target: "hub", Value: m[k]})
			} else {
				sk.Links = append(sk.Links, Link{Source: "hub", Target: id, Value: m[k]})
			}
		}
	}
	add("in", income, "source", true)
	add("out", spend, "sink", false)
	if saved > 0 {
		sk.Nodes = append(sk.Nodes, Node{ID: "out:saved", Label: "saved", Side: "sink"})
		sk.Links = append(sk.Links, Link{Source: "hub", Target: "out:saved", Value: saved})
	}
	if left := inc - spent - saved; left > 0 {
		sk.Nodes = append(sk.Nodes, Node{ID: "out:left", Label: "left over", Side: "sink"})
		sk.Links = append(sk.Links, Link{Source: "hub", Target: "out:left", Value: left})
	}
	return sk, nil
}

// ---- pace against plan ----

// PacePoint is one day of the current month.
type PacePoint struct {
	Day   int         `json:"day"`
	Spent money.Cents `json:"spent"` // cumulative
	Pace  money.Cents `json:"pace"`  // an even pace through the month's spendable amount
}

// Pace shows spending so far in the month against an even pace through what the plan makes spendable.
func (s *Service) Pace(ctx context.Context) ([]PacePoint, error) {
	today := s.today()
	ym := today.Month()
	snap, err := s.Rec.GetSnapshot(ctx, s.DB, ym)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []PacePoint{}, nil
		}
		return nil, err
	}
	pool := snap.State.SpendPool
	if pool <= 0 {
		pool = snap.State.SpendBase
	}
	perDay := make([]money.Cents, ym.Days()+1)
	// the date of each line is not kept in the grouped query, so spread by the day of the transaction
	rows, err := s.DB.QueryContext(ctx, `SELECT extract(day from coalesce(r.transacted_on, r.posted_on))::int, -r.amount FROM raw_transactions r
		JOIN accounts a ON a.id=r.account_id AND a.kind IN ('budget','tracked') LEFT JOIN transaction_overlays o ON o.raw_txn_id=r.id LEFT JOIN categories c ON c.id=o.category_id LEFT JOIN category_groups g ON g.id=c.group_id
		WHERE r.amount < 0 AND NOT r.pending AND r.retired_at IS NULL AND coalesce(o.hidden,false)=false AND coalesce(g.bucket,'') IN ('spending','bills','subscriptions','')
		  AND coalesce(r.transacted_on, r.posted_on) BETWEEN $1::date AND $2::date`, ym.First().String(), ym.Last().String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d int
		var a int64
		if err = rows.Scan(&d, &a); err != nil {
			return nil, err
		}
		if d >= 1 && d < len(perDay) {
			perDay[d] += money.Cents(a)
		}
	}
	out := []PacePoint{}
	var cum money.Cents
	for d := 1; d <= today.D && d <= ym.Days(); d++ {
		cum += perDay[d]
		out = append(out, PacePoint{Day: d, Spent: cum, Pace: pool * money.Cents(d) / money.Cents(ym.Days())})
	}
	return out, rows.Err()
}

// ---- saved reports ----

// Saved is a stored report spec.
type Saved struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Spec Spec   `json:"spec"`
}

// SaveReport stores a report under a name.
func (s *Service) SaveReport(ctx context.Context, name string, sp Spec) (Saved, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 60 {
		return Saved{}, fmt.Errorf("%w: give it a name of 1 to 60 characters", ErrInvalid)
	}
	sp, _, _, err := s.normalize(sp)
	if err != nil {
		return Saved{}, err
	}
	raw, _ := json.Marshal(sp)
	var id string
	err = s.DB.QueryRowContext(ctx, `INSERT INTO saved_reports (name, spec) VALUES ($1,$2) RETURNING id`, name, raw).Scan(&id)
	if err != nil && strings.Contains(err.Error(), "saved_reports_name") {
		return Saved{}, fmt.Errorf("%w: you already have a report with that name", ErrInvalid)
	}
	return Saved{ID: id, Name: name, Spec: sp}, err
}

// SavedReports lists them.
func (s *Service) SavedReports(ctx context.Context) ([]Saved, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, spec FROM saved_reports WHERE archived_at IS NULL ORDER BY lower(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Saved{}
	for rows.Next() {
		var v Saved
		var raw []byte
		if err = rows.Scan(&v.ID, &v.Name, &raw); err != nil {
			return nil, err
		}
		json.Unmarshal(raw, &v.Spec)
		out = append(out, v)
	}
	return out, rows.Err()
}

// RunSaved runs a saved report.
func (s *Service) RunSaved(ctx context.Context, id string) (Result, error) {
	var raw []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT spec FROM saved_reports WHERE id::text=$1 AND archived_at IS NULL`, id).Scan(&raw); err != nil {
		return Result{}, ErrNotFound
	}
	var sp Spec
	json.Unmarshal(raw, &sp)
	// a saved report follows the calendar: with no fixed range it shows the latest months
	return s.Run(ctx, sp)
}

// DeleteSaved archives one.
func (s *Service) DeleteSaved(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE saved_reports SET archived_at=now() WHERE id::text=$1 AND archived_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Presets are the reports S19.20 lists, as specs the builder can run and then change.
func Presets() []Saved {
	return []Saved{
		{ID: "spending_by_category", Name: "spending by category", Spec: Spec{Metric: "spend", GroupBy: "category"}},
		{ID: "spending_by_group", Name: "spending by group", Spec: Spec{Metric: "spend", GroupBy: "group"}},
		{ID: "spending_by_merchant", Name: "spending by merchant", Spec: Spec{Metric: "spend", GroupBy: "merchant"}},
		{ID: "spending_by_tag", Name: "spending by tag", Spec: Spec{Metric: "spend", GroupBy: "tag"}},
		{ID: "month_over_month", Name: "month over month", Spec: Spec{Metric: "spend", GroupBy: "month", From: "", To: ""}},
		{ID: "income_vs_spending", Name: "income against spending", Spec: Spec{Metric: "net", GroupBy: "bucket"}},
		{ID: "net_cash_flow", Name: "net cash flow", Spec: Spec{Metric: "net", GroupBy: "month"}},
		{ID: "savings", Name: "what was saved", Spec: Spec{Metric: "saved", GroupBy: "category"}},
	}
}

// SavingsRate is, for each month, the share of income not spent, as whole percent (not below zero).
func SavingsRate(income, spent money.Cents) int {
	if income <= 0 {
		return 0
	}
	p := int(int64(income-spent) * 100 / int64(income))
	if p < 0 {
		return 0
	}
	return p
}

// MonthlyFlow is income, spending and the savings rate for each month of a range.
type MonthlyFlow struct {
	Month       string      `json:"month"`
	Income      money.Cents `json:"income"`
	Spent       money.Cents `json:"spent"`
	Net         money.Cents `json:"net"`
	Cumulative  money.Cents `json:"cumulative"`
	SavingsRate int         `json:"savings_rate"`
}

// Flow gives income against spending, net cash flow (with a running total) and the savings rate per month.
func (s *Service) Flow(ctx context.Context, from, to civil.YearMonth) ([]MonthlyFlow, error) {
	sp, from, to, err := s.normalize(Spec{From: from.String(), To: to.String()})
	_ = sp
	if err != nil {
		return nil, err
	}
	ls, err := s.lines(ctx, from, to, "")
	if err != nil {
		return nil, err
	}
	by := map[civil.YearMonth]*MonthlyFlow{}
	var out []*MonthlyFlow
	for m := from; !to.Before(m); m = m.Next() {
		f := &MonthlyFlow{Month: m.String()}
		by[m] = f
		out = append(out, f)
	}
	for _, l := range ls {
		f := by[l.month]
		f.Income += contribution("income", l)
		f.Spent += contribution("spend", l)
	}
	res := []MonthlyFlow{}
	var cum money.Cents
	for _, f := range out {
		f.Net = f.Income - f.Spent
		cum += f.Net
		f.Cumulative = cum
		f.SavingsRate = SavingsRate(f.Income, f.Spent)
		res = append(res, *f)
	}
	return res, nil
}

// SpendInDays totals counted spending between two dates (inclusive) that matches a search, optionally only in one
// group of a grouping (a category id, a group name, a tag). Used by soft targets and trip reports.
func (s *Service) SpendInDays(ctx context.Context, from, to civil.Date, query, groupBy, key string) (money.Cents, error) {
	if to.Before(from) || to.DaysSince(from) > 800 {
		return 0, fmt.Errorf("%w: a window of 1 to 800 days", ErrInvalid)
	}
	ls, err := s.lines(ctx, from.Month().AddMonths(-1), to.Month().AddMonths(1), query)
	if err != nil {
		return 0, err
	}
	var total money.Cents
	for _, l := range ls {
		if l.date.Before(from) || l.date.After(to) {
			continue
		}
		c := contribution("spend", l)
		if c == 0 {
			continue
		}
		if groupBy != "" && groupBy != "none" {
			hit := false
			for _, kl := range keysFor(groupBy, l) {
				hit = hit || kl.key == key
			}
			if !hit {
				continue
			}
		}
		total += c
	}
	return total, nil
}
