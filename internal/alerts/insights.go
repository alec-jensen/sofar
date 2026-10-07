package alerts

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Insight is one observation in the feed. It reads, never decides: nothing here
// changes a number, and each carries the reason it was raised.
type Insight struct {
	Key   string  `json:"key"`
	Kind  string  `json:"kind"` // category_trend, subscription_creep, pace, savings_rate, concentration, anomaly
	Title string  `json:"title"`
	Body  string  `json:"body"`
	Why   string  `json:"why"`
	Score float64 `json:"score"` // for ranking only
}

// spendable says whether a transaction counts as spending for an insight.
func spendable(t Txn) bool {
	if t.Amount >= 0 || t.Pending {
		return false
	}
	switch t.Category {
	case "excluded", "transfer", "":
		return false
	}
	return true
}

// monthSpend sums spending by category for one month, optionally only up to a day of the month.
func monthSpend(s Snapshot, ym civil.YearMonth, upTo int) (total money.Cents, byCat, byMerchant map[string]money.Cents) {
	byCat, byMerchant = map[string]money.Cents{}, map[string]money.Cents{}
	for _, t := range s.Txns {
		if !spendable(t) || !ym.Contains(t.Date) || (upTo > 0 && t.Date.D > upTo) {
			continue
		}
		total += -t.Amount
		byCat[t.Category] += -t.Amount
		if t.Merchant != "" {
			byMerchant[t.Merchant] += -t.Amount
		}
	}
	return
}

func monthIncome(s Snapshot, ym civil.YearMonth) money.Cents {
	var n money.Cents
	for _, t := range s.Txns {
		if t.Amount > 0 && !t.Pending && ym.Contains(t.Date) && t.Category != "excluded" && t.Category != "transfer" && t.Category != "" {
			n += t.Amount
		}
	}
	return n
}

// Insights computes the feed for a snapshot, ranked best first.
func Insights(s Snapshot) []Insight {
	var out []Insight
	cur := s.Today.Month()
	p1, p2 := cur.Prev(), cur.Prev().Prev()
	dom := s.Today.D

	// category versus trailing average, compared at the same point in the month
	_, nowCat, nowMer := monthSpend(s, cur, 0)
	_, c1, _ := monthSpend(s, p1, dom)
	_, c2, _ := monthSpend(s, p2, dom)
	if dom >= 7 {
		for cat, v := range nowCat {
			avg := (c1[cat] + c2[cat]) / 2
			if avg < 2000 || v <= avg*13/10 || v-avg < 2000 {
				continue
			}
			pct := int(int64(v-avg) * 100 / int64(avg))
			out = append(out, Insight{Key: fmt.Sprintf("category_trend:%s:%s", cat, cur), Kind: "category_trend",
				Title: fmt.Sprintf("%s is running %d%% above usual", cat, pct),
				Body:  fmt.Sprintf("%s so far this month, against about %s by this point in the last two months.", cents(v), cents(avg)),
				Why:   "this month's spending in the category, compared with the average of the previous two months up to the same day.",
				Score: float64(v - avg)})
		}
	}

	// pace: total spending so far against the same point in earlier months
	total, _, _ := monthSpend(s, cur, 0)
	t1, _, _ := monthSpend(s, p1, dom)
	t2, _, _ := monthSpend(s, p2, dom)
	if dom >= 10 && t1 > 0 && t2 > 0 {
		avg := (t1 + t2) / 2
		if total > avg*12/10 && total-avg >= 5000 {
			out = append(out, Insight{Key: fmt.Sprintf("pace:%s", cur), Kind: "pace",
				Title: "spending is ahead of your usual pace",
				Body:  fmt.Sprintf("%s so far, against about %s by day %d in the last two months.", cents(total), cents(avg), dom),
				Why:   "total spending this month compared with the same point in the previous two months.", Score: float64(total - avg)})
		}
	}

	// subscription creep: price changes that add up
	var creep money.Cents
	var names []string
	for _, g := range s.Signals {
		if g.Kind == "bill.price_change" && g.Amount > g.Was {
			creep += g.Amount - g.Was
			names = append(names, g.Name)
		}
	}
	if creep > 0 {
		sort.Strings(names)
		out = append(out, Insight{Key: fmt.Sprintf("subscription_creep:%s:%d", cur, creep), Kind: "subscription_creep",
			Title: fmt.Sprintf("recurring prices crept up by %s a month", cents(creep)),
			Body:  strings.Join(names, ", ") + " cost more than they did.",
			Why:   "recurring items whose latest charge is higher than the one before it.", Score: float64(creep) * 12})
	}

	// savings rate of the last full month
	if inc := monthIncome(s, p1); inc > 0 {
		spent, _, _ := monthSpend(s, p1, 0)
		rate := int(int64(inc-spent) * 100 / int64(inc))
		if rate >= 0 {
			out = append(out, Insight{Key: fmt.Sprintf("savings_rate:%s", p1), Kind: "savings_rate",
				Title: fmt.Sprintf("you kept about %d%% of last month's income", rate),
				Body:  fmt.Sprintf("%s in, %s out.", cents(inc), cents(spent)),
				Why:   "income minus spending for the last full month, as a share of income. just a number to know, not a target.", Score: 1})
		}
	}

	// merchant concentration this month
	if total >= 10000 {
		var top string
		var topV money.Cents
		for m, v := range nowMer {
			if v > topV {
				top, topV = m, v
			}
		}
		if topV*100/total >= 30 {
			out = append(out, Insight{Key: fmt.Sprintf("concentration:%s:%s", top, cur), Kind: "concentration",
				Title: fmt.Sprintf("%d%% of this month's spending is at %s", int(topV*100/total), top),
				Body:  fmt.Sprintf("%s of %s.", cents(topV), cents(total)),
				Why:   "the merchant with the biggest share of this month's spending.", Score: float64(topV) / 2})
		}
	}

	// anomalies: a purchase far above that merchant's usual
	for _, t := range s.Txns {
		if !spendable(t) || s.Now.Sub(t.SeenAt) > 7*24*time.Hour {
			continue
		}
		h := history(s, t)
		if len(h) < 3 {
			continue
		}
		if m := median(h); m > 0 && -t.Amount > m*3 && -t.Amount-m >= 5000 {
			out = append(out, Insight{Key: "anomaly:" + t.ID, Kind: "anomaly",
				Title: fmt.Sprintf("an unusual charge at %s", t.Merchant),
				Body:  fmt.Sprintf("%s, where it is usually about %s.", cents(-t.Amount), cents(m)),
				Why:   "more than three times that merchant's median and at least $50 over it.", Score: float64(-t.Amount - m)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// Feed returns the insights that are not dismissed or snoozed.
func (s *Service) Feed(ctx context.Context) ([]Insight, error) {
	snap, err := s.Load(ctx)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	rs, err := s.DB.QueryContext(ctx, `SELECT key FROM insight_state WHERE dismissed_at IS NOT NULL OR snoozed_until > $1`, s.Now())
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var k string
		rs.Scan(&k)
		hidden[k] = true
	}
	var out []Insight
	for _, in := range Insights(snap) {
		if !hidden[in.Key] {
			out = append(out, in)
		}
	}
	return out, nil
}

// DismissInsight hides one for good; SnoozeInsight until a time.
func (s *Service) DismissInsight(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO insight_state (key, dismissed_at) VALUES ($1, now()) ON CONFLICT (key) DO UPDATE SET dismissed_at=now()`, key)
	return err
}

// SnoozeInsight hides one until a time.
func (s *Service) SnoozeInsight(ctx context.Context, key string, until time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO insight_state (key, snoozed_until) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET snoozed_until=$2`, key, until)
	return err
}

// Digest is the weekly summary text: the top few insights, calm and short. Empty when there is nothing to say.
func (s *Service) Digest(ctx context.Context) (Message, bool) {
	feed, err := s.Feed(ctx)
	if err != nil || len(feed) == 0 {
		return Message{}, false
	}
	if len(feed) > 4 {
		feed = feed[:4]
	}
	var lines []string
	for _, in := range feed {
		lines = append(lines, in.Title+". "+in.Body)
	}
	return Message{Title: "your week in sofar", Body: strings.Join(lines, "\n"), URL: "/insights", Count: len(feed)}, true
}

// SendWeeklyDigest pushes the digest once a week (keyed by ISO week), on Sunday evenings outside quiet hours.
func (s *Service) SendWeeklyDigest(ctx context.Context) (bool, error) {
	now := s.Now().In(s.Home)
	if now.Weekday() != time.Sunday || now.Hour() < 17 || s.QuietHours(ctx).active(now.Hour()) {
		return false, nil
	}
	y, w := now.ISOWeek()
	key := fmt.Sprintf("insight_digest:%d-%02d", y, w)
	var n int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM notifications_sent WHERE key=$1`, key).Scan(&n)
	if n > 0 {
		return false, nil
	}
	m, ok := s.Digest(ctx)
	if !ok {
		return false, nil
	}
	if err := s.deliver(ctx, KindPush, m); err != nil {
		return false, err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO notifications_sent (key, kind) VALUES ($1,'insight_digest') ON CONFLICT DO NOTHING`, key)
	return true, err
}
