package ledger

import (
	"context"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/money"
)

// ViewAsOf returns the transactions as they were at a time (S19.8): rows the app had seen by then,
// with each overlay rebuilt from the decisions that existed and had not been undone by then.
// The bank's own fields are today's (a pending row that later posted shows as posted).
// Hidden transactions are left out, like View.
func (s *Service) ViewAsOf(ctx context.Context, at time.Time) ([]Txn, error) {
	page, err := s.View(ctx, Filter{IncludeHidden: true, SeenBy: at})
	if err != nil {
		return nil, err
	}
	evs, err := events.Effective(ctx, s.DB, events.Filter{SubjectType: SubjectTxn, Kinds: overlayKinds, AsOf: at})
	if err != nil {
		return nil, err
	}
	by := map[string][]events.Event{}
	for _, e := range evs {
		by[e.SubjectID] = append(by[e.SubjectID], e)
	}
	merges, err := events.Effective(ctx, s.DB, events.Filter{Kinds: []string{KindManualMerge}, AsOf: at})
	if err != nil {
		return nil, err
	}
	inherits := map[string]string{} // bank id -> manual id
	away := map[string]bool{}
	for _, m := range merges {
		p, err := s.Reg.Decode(m)
		if err != nil {
			return nil, err
		}
		mm := p.(*ManualMerge)
		inherits[mm.BankID] = mm.ManualID
		away[mm.ManualID] = true
	}
	remapEvs, err := events.Effective(ctx, s.DB, events.Filter{SubjectType: SubjectCategory, Kinds: []string{KindCategoryMerge, KindCategoryDelete}, AsOf: at})
	if err != nil {
		return nil, err
	}
	remap := map[string]string{}
	for _, e := range remapEvs {
		p, err := s.Reg.Decode(e)
		if err != nil {
			return nil, err
		}
		if r, ok := p.(*CategoryRemap); ok {
			remap[r.From] = r.To
		}
	}
	buckets, err := s.bucketsByCategory(ctx)
	if err != nil {
		return nil, err
	}
	var out []Txn
	for _, t := range page.Items {
		list := append([]events.Event(nil), by[t.ID]...)
		if man, ok := inherits[t.ID]; ok {
			list = append(list, by[man]...)
		}
		sort.SliceStable(list, func(i, j int) bool {
			if !list[i].At.Equal(list[j].At) {
				return list[i].At.Before(list[j].At)
			}
			return list[i].ID < list[j].ID
		})
		var st overlayState
		for _, e := range list {
			p, err := s.Reg.Decode(e)
			if err != nil {
				return nil, err
			}
			st.apply(e, p)
		}
		if away[t.ID] {
			st.hidden = true
		}
		if st.hidden {
			continue
		}
		t.CategoryID, t.Bucket, t.Note, t.Tags = "", "", st.note, append([]string(nil), st.tags...)
		t.Hidden, t.FromDiscretionary, t.Type, t.ReviewedAt, t.MonthOverride, t.Splits = false, st.fromDiscretion, st.typ, st.reviewedAt, nil, nil
		if st.category != nil {
			t.CategoryID = resolve(remap, *st.category)
			t.Bucket = buckets[t.CategoryID]
		}
		if st.month != nil {
			if ym, err := civil.ParseYearMonth(*st.month); err == nil {
				t.MonthOverride = &ym
			}
		}
		for i, sp := range st.splits {
			cat := resolve(remap, sp.CategoryID)
			t.Splits = append(t.Splits, Part{PartNo: i + 1, Amount: money.Cents(sp.Amount), CategoryID: cat, Bucket: buckets[cat], Tags: sp.Tags, Note: sp.Note})
		}
		t.Month = s.resolveMonth(t)
		out = append(out, t)
	}
	return out, nil
}

func (s *Service) bucketsByCategory(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT c.id, g.bucket FROM categories c JOIN category_groups g ON g.id = c.group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, b string
		if err = rows.Scan(&id, &b); err != nil {
			return nil, err
		}
		out[id] = b
	}
	return out, rows.Err()
}
