package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/receipts"
	"github.com/alec-jensen/sofar/internal/splits"
)

// maxReceiptBody is the request size for a receipt upload (a file up to receipts.MaxFile, as base64).
const maxReceiptBody = receipts.MaxFile*4/3 + 64<<10

func (s *server) rcptFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, receipts.ErrNotFound), errors.Is(err, splits.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, receipts.ErrInvalid), errors.Is(err, splits.ErrInvalid):
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
	default:
		s.fail(w, err)
	}
}

func validID(w http.ResponseWriter, id string) bool {
	if !uuidRe.MatchString(id) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Not found.")
		return false
	}
	return true
}

// ---- splits and tags ----

func (s *server) splitSuggestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	sug, err := s.Splits.Suggest(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	if sug == nil {
		httpx.Respond(w, map[string]any{"suggestion": nil})
		return
	}
	t, _ := s.Ledger.Get(r.Context(), id)
	httpx.Respond(w, map[string]any{"suggestion": map[string]any{"merchant": sug.Merchant, "shares": sug.Shares, "evidence": sug.Evidence, "parts": splits.Parts(t.Amount, sug.Shares)}})
}

func (s *server) allocateRefund(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		ExpenseID string `json:"expense_id"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil || !uuidRe.MatchString(in.ExpenseID) {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the expense this refund is for.")
		return
	}
	var out []splits.Allocation
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) (err error) {
		out, err = s.Splits.AllocateRefund(ctx, tx, events.ActorUser, id, in.ExpenseID)
		return
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"allocations": out})
}

func (s *server) listTags(w http.ResponseWriter, r *http.Request) {
	ts, err := s.Splits.Tags(r.Context())
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	if ts == nil {
		ts = []splits.Tag{}
	}
	httpx.Respond(w, map[string]any{"tags": ts, "kinds": splits.TagKinds})
}

func (s *server) putTag(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind string `json:"kind"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid tag.")
		return
	}
	if err := s.Splits.SetTagKind(r.Context(), r.PathValue("name"), in.Kind); err != nil {
		s.rcptFail(w, err)
		return
	}
	s.listTags(w, r)
}

func (s *server) tagSuggestions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	sug, err := s.Splits.SuggestTags(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	if sug == nil {
		sug = []splits.TagSuggestion{}
	}
	httpx.Respond(w, map[string]any{"suggestions": sug})
}

// ---- receipts ----

func (s *server) uploadReceipt(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Filename string `json:"filename"`
		Content  string `json:"content_base64"`
	}
	if httpx.Decode(r, &in) != nil || in.Content == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send a file name and the file as base64.")
		return
	}
	data, err := base64.StdEncoding.DecodeString(in.Content)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "The file is not valid base64.")
		return
	}
	rc, err := s.Receipts.Upload(r.Context(), in.Filename, data)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.RespondStatus(w, http.StatusCreated, rc)
}

func (s *server) listReceipts(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	switch state {
	case "", "unmatched", "suggested", "confirmed":
	default:
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "State is unmatched, suggested or confirmed.")
		return
	}
	l, err := s.Receipts.List(r.Context(), state)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) getReceipt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	rc, err := s.Receipts.Get(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	cands, _ := s.Receipts.Candidates(r.Context(), id)
	if cands == nil {
		cands = []receipts.Candidate{}
	}
	httpx.Respond(w, map[string]any{"receipt": rc, "candidates": cands})
}

func (s *server) receiptFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	rc, data, err := s.Receipts.File(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	w.Header().Set("Content-Type", rc.Mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Disposition", `inline; filename="`+strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(rc.Filename)+`"`)
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

type entryIn struct {
	Merchant string          `json:"merchant"`
	Date     string          `json:"date"`
	Total    int64           `json:"total"`
	Items    []receipts.Item `json:"items"`
}

func (s *server) updateReceipt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in entryIn
	if !validID(w, id) || httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid receipt details.")
		return
	}
	for i := range in.Items {
		in.Items[i].Category = "" // categories are chosen when the split is confirmed
	}
	rc, err := s.Receipts.Update(r.Context(), id, receipts.Entry{Merchant: in.Merchant, Date: in.Date, Total: in.Total, Items: in.Items})
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, rc)
}

func (s *server) deleteReceipt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	if err := s.Receipts.Delete(r.Context(), id); err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) confirmReceipt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		TxnID string `json:"txn_id"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil || !uuidRe.MatchString(in.TxnID) {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Which transaction is it for?")
		return
	}
	rc, err := s.Receipts.Confirm(r.Context(), id, in.TxnID)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, rc)
}

func (s *server) detachReceipt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	rc, err := s.Receipts.Detach(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, rc)
}

func (s *server) receiptProposal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	p, err := s.Receipts.Propose(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, p)
}

func (s *server) applyReceipt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Items []receipts.Item `json:"items"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil || len(in.Items) > 300 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the lines with a category each.")
		return
	}
	var e events.Event
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) (err error) {
		e, err = s.Receipts.Apply(ctx, tx, events.ActorUser, id, in.Items)
		return
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"event_id": e.ID})
}

func (s *server) txnReceipts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(w, id) {
		return
	}
	l, err := s.Receipts.ForTxn(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"items": l})
}

func (s *server) getReceiptSettings(w http.ResponseWriter, r *http.Request) {
	url, allow, on := s.Receipts.OCR(r.Context())
	httpx.Respond(w, map[string]any{"retention_days": s.Receipts.RetentionDays(r.Context()), "ocr": map[string]any{"enabled": on, "url": url, "allow_private": allow}})
}

func (s *server) putReceiptSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RetentionDays *int `json:"retention_days"`
		OCR           *struct {
			URL          string `json:"url"`
			AllowPrivate bool   `json:"allow_private"`
		} `json:"ocr"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid settings.")
		return
	}
	if in.RetentionDays != nil {
		if err := s.Receipts.SetRetentionDays(r.Context(), *in.RetentionDays); err != nil {
			s.rcptFail(w, err)
			return
		}
	}
	if in.OCR != nil {
		if err := s.Receipts.SetOCR(r.Context(), in.OCR.URL, in.OCR.AllowPrivate); err != nil {
			s.rcptFail(w, err)
			return
		}
	}
	s.getReceiptSettings(w, r)
}

// ---- order history ----

func (s *server) importOrders(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Content string `json:"content"`
	}
	if httpx.Decode(r, &in) != nil || in.Content == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the order history file contents.")
		return
	}
	lines, err := receipts.ParseOrders(strings.NewReader(in.Content))
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	n, err := s.Receipts.ImportOrders(r.Context(), lines)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"lines": len(lines), "new": n})
}

func (s *server) matchOrders(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Words []string `json:"words"`
	}
	if httpx.Decode(r, &in) != nil || len(in.Words) > 10 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid request.")
		return
	}
	ms, err := s.Receipts.MatchCharges(r.Context(), in.Words)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	if ms == nil {
		ms = []receipts.ChargeMatch{}
	}
	httpx.Respond(w, map[string]any{"matches": ms})
}

func (s *server) chargeProposal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("txn")
	if !validID(w, id) {
		return
	}
	p, err := s.Receipts.ProposeCharge(r.Context(), id)
	if err != nil {
		s.rcptFail(w, err)
		return
	}
	httpx.Respond(w, p)
}

func (s *server) chooseCharge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("txn")
	var in struct {
		LineIDs []int64 `json:"line_ids"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil || len(in.LineIDs) == 0 || len(in.LineIDs) > 200 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Pick the order lines for this charge.")
		return
	}
	if err := s.Receipts.ChooseCharge(r.Context(), id, in.LineIDs); err != nil {
		s.rcptFail(w, err)
		return
	}
	s.chargeProposal(w, r)
}

func (s *server) applyCharge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("txn")
	var in struct {
		Items []receipts.Item `json:"items"`
	}
	if !validID(w, id) || httpx.Decode(r, &in) != nil || len(in.Items) > 300 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the lines with a category each.")
		return
	}
	var e events.Event
	if !s.withTx(w, r, func(ctx context.Context, tx *sql.Tx) (err error) {
		if e, err = s.Receipts.ApplyItems(ctx, tx, events.ActorUser, id, in.Items); err != nil {
			return err
		}
		return s.Receipts.MarkItemized(ctx, tx, id)
	}) {
		return
	}
	httpx.Respond(w, map[string]any{"event_id": e.ID})
}
