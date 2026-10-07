package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/search"
)

func (s *server) searchTransactions(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Limit is 1 to 200.")
			return
		}
		limit = n
	}
	res, err := s.Search.Find(r.Context(), r.URL.Query().Get("q"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		s.searchFail(w, err)
		return
	}
	items := make([]txnDTO, 0, len(res.Items))
	for _, t := range res.Items {
		items = append(items, toTxnDTO(t))
	}
	warn := res.Warnings
	if warn == nil {
		warn = []string{}
	}
	out := map[string]any{"items": items, "count": res.Count, "spent": res.Spent, "received": res.Received, "warnings": warn}
	if res.Next != "" {
		out["next"] = res.Next
	}
	httpx.Respond(w, out)
}

func (s *server) searchFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, search.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, search.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	default:
		s.fail(w, err)
	}
}

type savedIn struct {
	Name        string `json:"name"`
	Query       string `json:"query"`
	Kind        string `json:"kind"`
	OnDashboard bool   `json:"on_dashboard"`
}

func (s *server) listSaved(w http.ResponseWriter, r *http.Request) {
	ls, err := s.Search.SavedList(r.Context(), r.URL.Query().Get("counts") == "true")
	if err != nil {
		s.fail(w, err)
		return
	}
	if ls == nil {
		ls = []search.Saved{}
	}
	httpx.Respond(w, map[string]any{"items": ls})
}

func (s *server) createSaved(w http.ResponseWriter, r *http.Request) {
	var in savedIn
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid saved search.")
		return
	}
	v, err := s.Search.SaveNew(r.Context(), search.SaveInput{Name: in.Name, Query: in.Query, Kind: in.Kind, OnDashboard: in.OnDashboard})
	if err != nil {
		s.searchFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, v)
}

func (s *server) editSaved(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
		return
	}
	var in savedIn
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid saved search.")
		return
	}
	v, err := s.Search.SaveEdit(r.Context(), id, search.SaveInput{Name: in.Name, Query: in.Query, Kind: in.Kind, OnDashboard: in.OnDashboard})
	if err != nil {
		s.searchFail(w, err)
		return
	}
	httpx.Respond(w, v)
}

func (s *server) deleteSaved(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
		return
	}
	if err := s.Search.SaveDelete(r.Context(), id); err != nil {
		s.searchFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

// bulkEdit applies one change to many transactions as a single undoable event.
// With dry_run it does everything, reports the counts, and rolls back.
func (s *server) bulkEdit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action    string   `json:"action"`
		IDs       []string `json:"ids"`
		Query     string   `json:"query"`
		Category  string   `json:"category"`
		Tags      []string `json:"tags"`
		Note      string   `json:"note"`
		Month     string   `json:"month"`
		PaymentID string   `json:"payment_id"`
		Parts     []struct {
			CategoryID string `json:"category_id"`
			Percent    int    `json:"percent"`
		} `json:"parts"`
		DryRun bool `json:"dry_run"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid bulk edit.")
		return
	}
	op := search.Op{Action: in.Action, IDs: in.IDs, Query: in.Query, Category: in.Category, Tags: in.Tags, Note: in.Note, Month: in.Month, PaymentID: in.PaymentID}
	for _, p := range in.Parts {
		op.Parts = append(op.Parts, search.SplitPart{CategoryID: p.CategoryID, Percent: p.Percent})
	}
	var res search.BulkResult
	if in.DryRun {
		tx, err := s.DB.BeginTx(r.Context(), nil)
		if err != nil {
			s.fail(w, err)
			return
		}
		res, err = s.Search.Apply(r.Context(), tx, events.ActorUser, op)
		tx.Rollback()
		if err != nil {
			s.searchFail(w, err)
			return
		}
		httpx.Respond(w, map[string]any{"changed": res.Count, "skipped": res.Skipped, "dry_run": true})
		return
	}
	var err error
	ok := s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) error {
		res, err = s.Search.Apply(ctx, tx, events.ActorUser, op)
		return err
	})
	if !ok {
		return
	}
	out := map[string]any{"changed": res.Count, "skipped": res.Skipped}
	if res.EventID != 0 {
		out["event_id"] = res.EventID
	}
	httpx.Respond(w, out)
}
