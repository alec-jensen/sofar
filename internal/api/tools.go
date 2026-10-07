package api

import (
	"context"
	"fmt"
	"strconv"

	"github.com/alec-jensen/sofar/internal/assistant"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/reports"
)

func argStr(a map[string]any, k string) string {
	if v, ok := a[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func argInt(a map[string]any, k string, def int) int {
	if v, ok := a[k]; ok {
		switch x := v.(type) {
		case float64:
			return int(x)
		case string:
			if n, err := strconv.Atoi(x); err == nil {
				return n
			}
		}
	}
	return def
}

func (s *server) monthArg(a map[string]any, k string) (civil.YearMonth, error) {
	if v := argStr(a, k); v != "" {
		return civil.ParseYearMonth(v)
	}
	return s.currentMonth(), nil
}

// tools is the read-only tool set shared by the assistant and the MCP server. Tools that return individual
// transactions are marked Detail; the one write tool is marked Write and is only reachable from a write-scoped MCP token.
func (s *server) tools() []assistant.Tool {
	return []assistant.Tool{
		{Name: "spending_query", Description: "total spending, income, saved or net grouped by category, group, bucket, tag or month over a range of months", Params: `{"metric":"spend|income|net|saved","group_by":"category|group|bucket|tag|month|none","from":"2026-01","to":"2026-10"}`,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				g := argStr(a, "group_by")
				if g == "merchant" || g == "account" {
					return nil, fmt.Errorf("group by category, group, bucket, tag or month")
				}
				res, err := s.Reports.Run(ctx, reports.Spec{Metric: argStr(a, "metric"), GroupBy: g, From: argStr(a, "from"), To: argStr(a, "to"), Limit: 15})
				if err != nil {
					return nil, err
				}
				return map[string]any{"months": res.Months, "total": res.Total, "income": res.Income, "spent": res.Spent, "rows": res.Rows}, nil
			}},
		{Name: "explain_number", Description: "why a month's safe-to-spend number is what it is: the plan, fixed costs, spend base, the uncategorized pot and what changed it", Params: `{"month":"2026-10"}`,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				ym, err := s.monthArg(a, "month")
				if err != nil {
					return nil, err
				}
				snap, err := s.Recompute.GetSnapshot(ctx, s.DB, ym)
				if err != nil {
					return nil, fmt.Errorf("no numbers for that month yet")
				}
				st := snap.State
				abs := []map[string]any{}
				for _, x := range st.Absorption {
					abs = append(abs, map[string]any{"amount": x.Amount, "spend_base_before": x.From, "spend_base_after": x.To})
				}
				return map[string]any{"month": ym.String(), "plan": st.Plan, "fixed_costs": st.Fixed, "spend_base": st.SpendBase, "pot": st.Pot, "pot_unallocated": st.PotUnallocated,
					"overcommitted": st.Overcommitted, "deductions_from_last_month": st.Deductions, "spend_pool": st.SpendPool, "safe_to_spend": st.SpendLeft, "per_day": st.PerDay,
					"overspend_open": st.OverspendOpen, "absorbed": abs}, nil
			}},
		{Name: "compare_months", Description: "two months side by side: plan, spent, income, savings, and the categories that moved most", Params: `{"a":"2026-09","b":"2026-10"}`,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				ma, err1 := civil.ParseYearMonth(argStr(a, "a"))
				mb, err2 := civil.ParseYearMonth(argStr(a, "b"))
				if err1 != nil || err2 != nil {
					return nil, fmt.Errorf("give two months like 2026-09")
				}
				ra, err := s.Recap.Month(ctx, ma)
				if err != nil {
					return nil, err
				}
				rb, err := s.Recap.Month(ctx, mb)
				if err != nil {
					return nil, err
				}
				cats := []map[string]any{}
				for _, c := range rb.Categories {
					cats = append(cats, map[string]any{"category": c.CategoryID, "this": c.This, "last": c.Last})
				}
				return map[string]any{"a": map[string]any{"month": ma.String(), "plan": ra.Plan, "spent": ra.Spent, "income": ra.Income}, "b": map[string]any{"month": mb.String(), "plan": rb.Plan, "spent": rb.Spent, "income": rb.Income},
					"category_moves_b_vs_before": cats, "spent_change": rb.Spent - ra.Spent}, nil
			}},
		{Name: "run_scenario", Description: "what-if over the next months without changing anything: lose_income, raise, new_bill, big_purchase, extra_paycheck", Params: `{"kind":"new_bill","amount":30000,"offset":0,"months":6}`,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				res, err := s.Recompute.Scenarios(ctx, argInt(a, "months", 6), []recompute.Scenario{{Name: argStr(a, "kind"), Kind: argStr(a, "kind"), Amount: money.Cents(argInt(a, "amount", 0)), Offset: argInt(a, "offset", 0)}})
				if err != nil {
					return nil, err
				}
				return res, nil
			}},
		{Name: "glance", Description: "the current month's safe-to-spend number, per day figure and how many transactions wait for review", Params: `{}`,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				ym := s.currentMonth()
				st, ok, err := s.freshState(ctx, ym)
				if err != nil || !ok {
					return map[string]any{"has_data": false}, err
				}
				return map[string]any{"month": ym.String(), "safe_to_spend": st.SpendLeft, "per_day": st.PerDay, "last_day_extra": st.LastDayExtra}, nil
			}},
		{Name: "search_transactions", Description: "find individual transactions with the search language (text, amount:>50, date:lastmonth, category:, tag:, is:unreviewed); returns descriptions", Params: `{"q":"kroger amount:>50","limit":20}`, Detail: true,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				res, err := s.Search.Find(ctx, argStr(a, "q"), "", min(argInt(a, "limit", 20), 50))
				if err != nil {
					return nil, err
				}
				items := []map[string]any{}
				for _, t := range res.Items {
					items = append(items, map[string]any{"id": t.ID, "date": t.PostedOn.String(), "description": t.Description, "amount": t.Amount, "category": t.CategoryID})
				}
				return map[string]any{"count": res.Count, "spent": res.Spent, "received": res.Received, "items": items}, nil
			}},
		{Name: "spending_by_merchant", Description: "spending grouped by merchant over a range of months", Params: `{"from":"2026-01","to":"2026-10"}`, Detail: true,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				res, err := s.Reports.Run(ctx, reports.Spec{Metric: "spend", GroupBy: "merchant", From: argStr(a, "from"), To: argStr(a, "to"), Limit: 15})
				if err != nil {
					return nil, err
				}
				return map[string]any{"total": res.Total, "rows": res.Rows}, nil
			}},
		{Name: "categorize_transaction", Description: "set a transaction's category (undoable); needs confirm true", Params: `{"id":"...","category_id":"groceries","confirm":true}`, Write: true,
			Run: func(ctx context.Context, a map[string]any) (any, error) {
				if a["confirm"] != true {
					return nil, fmt.Errorf("a write needs confirm: true")
				}
				id, cat := argStr(a, "id"), argStr(a, "category_id")
				if !uuidRe.MatchString(id) || cat == "" {
					return nil, fmt.Errorf("give a transaction id and a category id")
				}
				var e events.Event
				tx, err := s.DB.BeginTx(ctx, nil)
				if err != nil {
					return nil, err
				}
				defer tx.Rollback()
				if e, err = s.Ledger.Apply(ctx, tx, events.ActorUser, id, ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &cat}, ""); err != nil {
					return nil, err
				}
				if err = tx.Commit(); err != nil {
					return nil, err
				}
				return map[string]any{"event_id": e.ID, "undo": fmt.Sprintf("POST /api/v1/events/%d/undo", e.ID)}, nil
			}},
	}
}
