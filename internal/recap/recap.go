// Package recap builds the month recap and the year in review (S19.8). It only reads: snapshots,
// the transactions of the month and the label log. Nothing here changes a number.
package recap

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recompute"
)

// ErrNoData means that month has no snapshot yet.
var ErrNoData = errors.New("recap: nothing to recap for that month")

// Service builds recaps.
type Service struct {
	DB     *sql.DB
	Rec    *recompute.Service
	Ledger *ledger.Service
}

// New builds a Service.
func New(db *sql.DB, rec *recompute.Service, led *ledger.Service) *Service {
	return &Service{DB: db, Rec: rec, Ledger: led}
}

// CategoryChange is a category that moved against the month before.
type CategoryChange struct {
	CategoryID string      `json:"category_id"`
	This       money.Cents `json:"this"`
	Last       money.Cents `json:"last"`
}

// BigTxn is one of the month's largest outflows.
type BigTxn struct {
	ID          string      `json:"id"`
	Date        string      `json:"date"`
	Description string      `json:"description"`
	Amount      money.Cents `json:"amount"`
}

// GoalLine is a goal's progress at the end of the month.
type GoalLine struct {
	Name    string      `json:"name"`
	Saved   money.Cents `json:"saved"`
	Target  money.Cents `json:"target"`
	Percent int         `json:"percent"`
}

// Absorption is a plan change that was soaked up by the spend base, with why.
type Absorption struct {
	Amount money.Cents `json:"amount"`
	From   money.Cents `json:"from"`
	To     money.Cents `json:"to"`
}

// Month is the recap of one month.
type Month struct {
	Month          string           `json:"month"`
	Plan           money.Cents      `json:"plan"`
	Income         money.Cents      `json:"income"`
	Spent          money.Cents      `json:"spent"` // spending, bills and subscriptions, netted
	Fixed          money.Cents      `json:"fixed"`
	SpendBase      money.Cents      `json:"spend_base"`
	Extra          money.Cents      `json:"extra"` // money that landed in the pot beyond the plan
	Allocated      money.Cents      `json:"allocated"`
	Unallocated    money.Cents      `json:"unallocated"`
	OverspendGross money.Cents      `json:"overspend_gross"`
	CoversApplied  money.Cents      `json:"covers_applied"`
	OverspendOpen  money.Cents      `json:"overspend_open"`
	SavingsPlanned money.Cents      `json:"savings_planned"`
	SavingsMoved   money.Cents      `json:"savings_verified"`
	EFTarget       money.Cents      `json:"ef_target"`
	EFBalance      money.Cents      `json:"ef_balance"`
	EFPercent      int              `json:"ef_percent"`
	Goals          []GoalLine       `json:"goals"`
	Absorption     []Absorption     `json:"absorption"`
	Reviewed       int              `json:"reviewed"`
	Accepted       int              `json:"accepted"`     // suggestions taken as they were
	AccuracyPct    *int             `json:"accuracy_pct"` // nil when nothing was suggested
	Categories     []CategoryChange `json:"category_changes"`
	Biggest        []BigTxn         `json:"biggest"`
}

func pct(a, b money.Cents) int {
	if b <= 0 {
		return 0
	}
	p := int(int64(a) * 100 / int64(b))
	if p < 0 {
		return 0
	}
	return p
}

// spendByCategory sums a month's outflows by category, parts of splits in their own categories.
func (s *Service) spendByCategory(ctx context.Context, ym civil.YearMonth) (map[string]money.Cents, []ledger.Txn, error) {
	page, err := s.Ledger.View(ctx, ledger.Filter{Month: &ym})
	if err != nil {
		return nil, nil, err
	}
	out := map[string]money.Cents{}
	for _, t := range page.Items {
		if t.Pending || t.Type == "transfer" {
			continue
		}
		if len(t.Splits) > 0 {
			for _, p := range t.Splits {
				if p.Amount < 0 && (p.Bucket == "spending" || p.Bucket == "bills" || p.Bucket == "subscriptions") {
					out[p.CategoryID] += -p.Amount
				}
			}
			continue
		}
		if t.Amount < 0 && (t.Bucket == "spending" || t.Bucket == "bills" || t.Bucket == "subscriptions") {
			out[t.CategoryID] += -t.Amount
		}
	}
	return out, page.Items, nil
}

// Month recaps one month from its stored snapshot.
func (s *Service) Month(ctx context.Context, ym civil.YearMonth) (Month, error) {
	snap, err := s.Rec.GetSnapshot(ctx, s.DB, ym)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Month{}, ErrNoData
		}
		return Month{}, err
	}
	st := snap.State
	r := Month{Month: ym.String(), Plan: st.Plan, Income: st.Income, Fixed: st.Fixed, SpendBase: st.SpendBase,
		Allocated: st.PotAllocated, Unallocated: st.PotUnallocated, OverspendGross: st.OverspendGross, CoversApplied: st.CoversApplied,
		OverspendOpen: st.OverspendOpen, SavingsPlanned: st.SavingsPlanned, SavingsMoved: st.SavingsVerified, EFTarget: st.EFTarget,
		EFBalance: st.Envelopes[budget.EnvEF], Goals: []GoalLine{}, Absorption: []Absorption{}, Categories: []CategoryChange{}, Biggest: []BigTxn{}}
	r.Extra = st.Pot
	r.EFPercent = pct(r.EFBalance, r.EFTarget)
	for _, a := range st.Absorption {
		r.Absorption = append(r.Absorption, Absorption{Amount: a.Amount, From: a.From, To: a.To})
	}
	goals, err := budgetcfg.ListGoals(ctx, s.DB)
	if err != nil {
		return r, err
	}
	for _, g := range goals {
		v, ok := g.At(ym)
		if !ok || g.AbandonedOn != nil {
			continue
		}
		saved := st.Envelopes[budget.Goal(g.ID)]
		r.Goals = append(r.Goals, GoalLine{Name: g.Name, Saved: saved, Target: v.Target, Percent: pct(saved, v.Target)})
	}

	this, items, err := s.spendByCategory(ctx, ym)
	if err != nil {
		return r, err
	}
	last, _, err := s.spendByCategory(ctx, ym.Prev())
	if err != nil {
		return r, err
	}
	for _, v := range this {
		r.Spent += v
	}
	seen := map[string]bool{}
	var ch []CategoryChange
	for c, v := range this {
		seen[c] = true
		ch = append(ch, CategoryChange{CategoryID: c, This: v, Last: last[c]})
	}
	for c, v := range last {
		if !seen[c] {
			ch = append(ch, CategoryChange{CategoryID: c, This: 0, Last: v})
		}
	}
	abs := func(c CategoryChange) money.Cents { return (c.This - c.Last).Abs() }
	sort.Slice(ch, func(i, j int) bool {
		return abs(ch[i]) > abs(ch[j]) || abs(ch[i]) == abs(ch[j]) && ch[i].CategoryID < ch[j].CategoryID
	})
	for _, c := range ch {
		if abs(c) >= 1000 && len(r.Categories) < 5 {
			r.Categories = append(r.Categories, c)
		}
	}
	var big []ledger.Txn
	for _, t := range items {
		if t.Amount < 0 && !t.Pending && t.Type != "transfer" && (t.Bucket == "spending" || t.Bucket == "bills" || t.Bucket == "subscriptions") {
			big = append(big, t)
		}
	}
	sort.Slice(big, func(i, j int) bool {
		return big[i].Amount < big[j].Amount || big[i].Amount == big[j].Amount && big[i].ID < big[j].ID
	})
	for i, t := range big {
		if i == 3 {
			break
		}
		r.Biggest = append(r.Biggest, BigTxn{ID: t.ID, Date: t.PostedOn.String(), Description: t.Description, Amount: -t.Amount})
	}

	from := time.Date(ym.Y, ym.M, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	var sugg int
	if err = s.DB.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE suggested IS NOT NULL AND suggested = final),
		count(*) FILTER (WHERE suggested IS NOT NULL) FROM label_events WHERE label_source='user' AND at >= $1 AND at < $2`, from, to).Scan(&r.Reviewed, &r.Accepted, &sugg); err != nil {
		return r, err
	}
	if sugg > 0 {
		p := r.Accepted * 100 / sugg
		r.AccuracyPct = &p
	}
	return r, nil
}

// YearCategory is a category's total over a year.
type YearCategory struct {
	CategoryID string      `json:"category_id"`
	Total      money.Cents `json:"total"`
}

// Year is the year in review.
type Year struct {
	Year            int            `json:"year"`
	Months          int            `json:"months"`
	Income          money.Cents    `json:"income"`
	Spent           money.Cents    `json:"spent"`
	SavingsPlanned  money.Cents    `json:"savings_planned"`
	SavingsMoved    money.Cents    `json:"savings_verified"`
	OverspendMonths int            `json:"overspend_months"`
	SavedPct        int            `json:"saved_pct"` // of income that was not spent
	EFStart         money.Cents    `json:"ef_start"`
	EFEnd           money.Cents    `json:"ef_end"`
	TopCategories   []YearCategory `json:"top_categories"`
	BiggestMonth    string         `json:"biggest_month"`
	QuietestMonth   string         `json:"quietest_month"`
	GoalsDone       []string       `json:"goals_done"`
}

// Year sums the snapshots and transactions of a calendar year.
func (s *Service) Year(ctx context.Context, year int) (Year, error) {
	y := Year{Year: year, TopCategories: []YearCategory{}, GoalsDone: []string{}}
	cats := map[string]money.Cents{}
	var hi, lo money.Cents
	for m := time.January; m <= time.December; m++ {
		ym := civil.YearMonth{Y: year, M: m}
		snap, err := s.Rec.GetSnapshot(ctx, s.DB, ym)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return y, err
		}
		st := snap.State
		this, _, err := s.spendByCategory(ctx, ym)
		if err != nil {
			return y, err
		}
		var spent money.Cents
		for c, v := range this {
			cats[c] += v
			spent += v
		}
		if y.Months == 0 {
			y.EFStart = st.Envelopes[budget.EnvEF]
			hi, lo = spent, spent
			y.BiggestMonth, y.QuietestMonth = ym.String(), ym.String()
		}
		if spent > hi {
			hi, y.BiggestMonth = spent, ym.String()
		}
		if spent < lo {
			lo, y.QuietestMonth = spent, ym.String()
		}
		y.Months++
		y.Income += st.Income
		y.Spent += spent
		y.SavingsPlanned += st.SavingsPlanned
		y.SavingsMoved += st.SavingsVerified
		y.EFEnd = st.Envelopes[budget.EnvEF]
		if st.OverspendGross > 0 {
			y.OverspendMonths++
		}
	}
	if y.Months == 0 {
		return y, ErrNoData
	}
	if y.Income > 0 {
		p := int(int64(y.Income-y.Spent) * 100 / int64(y.Income))
		if p < 0 {
			p = 0
		}
		y.SavedPct = p
	}
	for c, v := range cats {
		y.TopCategories = append(y.TopCategories, YearCategory{CategoryID: c, Total: v})
	}
	sort.Slice(y.TopCategories, func(i, j int) bool {
		a, b := y.TopCategories[i], y.TopCategories[j]
		return a.Total > b.Total || a.Total == b.Total && a.CategoryID < b.CategoryID
	})
	if len(y.TopCategories) > 5 {
		y.TopCategories = y.TopCategories[:5]
	}
	goals, err := budgetcfg.ListGoals(ctx, s.DB)
	if err != nil {
		return y, err
	}
	for _, g := range goals {
		if g.CompletedOn != nil && g.CompletedOn.Y == year {
			y.GoalsDone = append(y.GoalsDone, g.Name)
		}
	}
	return y, nil
}

// Label is a short heading for a recap, used by the image export.
func (r Month) Label() string { return fmt.Sprintf("your %s recap", r.Month) }
