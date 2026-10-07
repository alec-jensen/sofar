package api

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/httpx"
)

func dateStr(d interface{ String() string }, ok bool) *string {
	if !ok {
		return nil
	}
	s := d.String()
	return &s
}

// dataHealth is the data health page (S19.2): read-only.
func (s *server) dataHealth(w http.ResponseWriter, r *http.Request) {
	rep, err := s.Health.Build(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	accts := []map[string]any{}
	for _, a := range rep.Accounts {
		m := map[string]any{"account_id": a.AccountID, "name": a.Name, "kind": a.Kind, "stale": a.Stale, "negative": a.Negative, "hidden_pending": int64(a.HiddenPending),
			"earliest": nil, "gap_from": nil, "gap_to": nil, "balance": nil, "balance_at": nil}
		if a.Earliest != nil {
			m["earliest"] = a.Earliest.String()
		}
		if a.GapFrom != nil {
			m["gap_from"], m["gap_to"] = a.GapFrom.String(), a.GapTo.String()
		}
		if a.LastBalance != nil {
			m["balance"] = int64(*a.LastBalance)
		}
		if a.BalanceAt != nil {
			m["balance_at"] = a.BalanceAt.UTC().Format(time.RFC3339)
		}
		accts = append(accts, m)
	}
	drift := []map[string]any{}
	for _, d := range rep.Drift {
		drift = append(drift, map[string]any{"account_id": d.AccountID, "name": d.Name, "reported": int64(d.Reported), "implied": int64(d.Implied), "difference": int64(d.Difference), "cause": d.Cause, "cause_detail": d.CauseDetail})
	}
	dup := rep.DuplicateConns
	if dup == nil {
		dup = [][]string{}
	}
	neg := rep.NegativeAccounts
	if neg == nil {
		neg = []string{}
	}
	httpx.Respond(w, map[string]any{
		"accounts": accts, "drift": drift,
		"assigned":   map[string]any{"month": rep.Assigned.Month.String(), "assigned": int64(rep.Assigned.Assigned), "held": int64(rep.Assigned.Held), "gap": int64(rep.Assigned.Gap), "known": rep.Assigned.Known},
		"duplicates": rep.Duplicates, "healed_ids": rep.HealedIDs, "review_backlog": rep.ReviewBacklog, "failing_connections": rep.FailingConns,
		"stale_accounts": rep.StaleAccounts, "duplicate_connections": dup, "negative_accounts": neg,
	})
}

func (s *server) reconcile(w http.ResponseWriter, r *http.Request) {
	var empty struct{}
	if httpx.Decode(r, &empty) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid request.")
		return
	}
	var id string
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) (err error) {
		id, err = s.Health.Reconcile(ctx, tx, events.ActorUser, r.PathValue("id"), s.Ledger)
		return
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"transaction_id": id})
}
