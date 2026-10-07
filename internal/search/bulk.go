package search

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Actions a bulk edit can take.
var Actions = []string{"category", "add_tags", "remove_tags", "set_tags", "note", "hide", "unhide", "reviewed", "unreviewed", "month", "clear_month", "split", "link"}

// SplitPart is one share of a percentage split.
type SplitPart struct {
	CategoryID string `json:"category_id"`
	Percent    int    `json:"percent"`
}

// Op describes one bulk edit: which transactions, and what to do to them.
type Op struct {
	Action string
	IDs    []string // explicit selection, or
	Query  string   // everything a query matches

	Category  string      // category
	Tags      []string    // add_tags, remove_tags, set_tags
	Note      string      // note
	Month     string      // month, as 2026-10
	Parts     []SplitPart // split: percentages summing to 100
	PaymentID string      // link: the payment that covers these expenses
}

// BulkResult says what a bulk edit did.
type BulkResult struct {
	EventID int64
	Count   int // changed
	Skipped int // already as asked, or not eligible
}

// Apply runs a bulk edit inside the caller's transaction and writes one parent
// event. Undo it with UndoBulk; the caller may also roll the transaction back to preview.
func (s *Service) Apply(ctx context.Context, tx *sql.Tx, actor events.Actor, op Op) (BulkResult, error) {
	if !contains(Actions, op.Action) {
		return BulkResult{}, fmt.Errorf("%w: unknown action", ErrInvalid)
	}
	ids, err := s.selection(ctx, op)
	if err != nil {
		return BulkResult{}, err
	}
	if len(ids) == 0 {
		return BulkResult{}, fmt.Errorf("%w: nothing is selected", ErrInvalid)
	}
	if err := validateOp(op); err != nil {
		return BulkResult{}, err
	}
	page, err := s.Ledger.View(ctx, ledger.Filter{IDs: ids, IncludeHidden: true})
	if err != nil {
		return BulkResult{}, err
	}
	if len(page.Items) != len(ids) {
		return BulkResult{}, ErrNotFound
	}
	var children []Child
	res := BulkResult{}
	emit := func(kind string, t ledger.Txn, payload any) error {
		e, err := s.Ledger.Apply(ctx, tx, actor, t.ID, kind, payload, "")
		if err != nil {
			return err
		}
		children = append(children, Child{ID: e.ID, Kind: kind})
		return nil
	}
	var payLeft int64
	if op.Action == "link" {
		if payLeft, err = s.Links.PaymentRemaining(ctx, tx, op.PaymentID); err != nil {
			return BulkResult{}, err
		}
	}
	for _, t := range page.Items {
		changed := false
		switch op.Action {
		case "category":
			if t.CategoryID != op.Category && len(t.Splits) == 0 {
				cat := op.Category
				if err = emit(ledger.KindSetCategory, t, ledger.SetCategory{TxnID: t.ID, CategoryID: &cat}); err != nil {
					return res, err
				}
				changed = true
			}
		case "add_tags", "remove_tags", "set_tags":
			next := mergeTags(t.Tags, op)
			if !sameSet(next, t.Tags) {
				if err = emit(ledger.KindSetTags, t, ledger.SetTags{TxnID: t.ID, Tags: next}); err != nil {
					return res, err
				}
				changed = true
			}
		case "note":
			if t.Note != op.Note {
				if err = emit(ledger.KindSetNote, t, ledger.SetNote{TxnID: t.ID, Note: op.Note}); err != nil {
					return res, err
				}
				changed = true
			}
		case "hide":
			if !t.Hidden {
				if err = emit(ledger.KindHide, t, ledger.Hide{TxnID: t.ID, Reason: "bulk"}); err != nil {
					return res, err
				}
				changed = true
			}
		case "unhide":
			if t.Hidden {
				if err = emit(ledger.KindUnhide, t, ledger.Unhide{TxnID: t.ID}); err != nil {
					return res, err
				}
				changed = true
			}
		case "reviewed", "unreviewed":
			want := op.Action == "reviewed"
			if (t.ReviewedAt != nil) != want {
				if err = emit(ledger.KindSetReviewed, t, ledger.SetReviewed{TxnID: t.ID, Reviewed: want}); err != nil {
					return res, err
				}
				changed = true
			}
		case "month", "clear_month":
			var m *string
			if op.Action == "month" {
				v := op.Month
				m = &v
			}
			cur := ""
			if t.MonthOverride != nil {
				cur = t.MonthOverride.String()
			}
			if (m == nil && cur != "") || (m != nil && *m != cur) {
				if err = emit(ledger.KindSetMonth, t, ledger.SetMonth{TxnID: t.ID, Month: m}); err != nil {
					return res, err
				}
				changed = true
			}
		case "split":
			parts := splitParts(int64(t.Amount), op.Parts)
			if err = emit(ledger.KindSplit, t, ledger.Split{TxnID: t.ID, Parts: parts}); err != nil {
				return res, err
			}
			changed = true
		case "link":
			if t.Amount >= 0 || payLeft <= 0 {
				break
			}
			l, lerr := s.Links.Create(ctx, tx, actor, links.Params{PaymentID: op.PaymentID, ExpenseID: t.ID})
			if lerr != nil {
				if errors.Is(lerr, links.ErrInvalid) || errors.Is(lerr, links.ErrExceeds) {
					break
				}
				return res, lerr
			}
			var eid int64
			if err = tx.QueryRowContext(ctx, `SELECT id FROM events WHERE kind=$1 AND subject_type=$2 AND subject_id=$3 ORDER BY id DESC LIMIT 1`, links.KindCreate, links.Subject, fmt.Sprint(l.ID)).Scan(&eid); err != nil {
				return res, err
			}
			children = append(children, Child{ID: eid, Kind: links.KindCreate})
			payLeft -= l.Amount
			changed = true
		}
		if changed {
			res.Count++
		} else {
			res.Skipped++
		}
	}
	if res.Count == 0 {
		return res, nil // nothing changed, so there is nothing to undo and no event
	}
	e, err := events.Append(ctx, tx, s.Reg, events.New{Actor: actor, Kind: KindBulk, SubjectType: SubjectBulk, SubjectID: newID(),
		Payload: Bulk{Action: op.Action, Count: res.Count, Skipped: res.Skipped, Children: children}})
	if err != nil {
		return res, err
	}
	res.EventID = e.ID
	return res, nil
}

// UndoBulk reverses a bulk edit and everything it did.
func (s *Service) UndoBulk(ctx context.Context, tx *sql.Tx, actor events.Actor, eventID int64) (events.Event, error) {
	target, err := events.Get(ctx, tx, eventID)
	if err != nil {
		return events.Event{}, err
	}
	p, err := s.Reg.Decode(target)
	b, ok := p.(*Bulk)
	if err != nil || !ok {
		return events.Event{}, ErrInvalid
	}
	u, err := events.Undo(ctx, tx, actor, eventID, "")
	if err != nil {
		return u, err
	}
	// newest first, so a link made for a tagged expense comes off before anything it depends on
	for i := len(b.Children) - 1; i >= 0; i-- {
		c := b.Children[i]
		if c.Kind == links.KindCreate {
			_, err = s.Links.Undo(ctx, tx, actor, c.ID)
		} else {
			_, err = s.Ledger.Undo(ctx, tx, actor, c.ID, "")
		}
		if err != nil && !errors.Is(err, events.ErrAlreadyUndone) {
			return u, err
		}
	}
	return u, nil
}

func (s *Service) selection(ctx context.Context, op Op) ([]string, error) {
	var ids []string
	switch {
	case len(op.IDs) > 0:
		seen := map[string]bool{}
		for _, id := range op.IDs {
			id = strings.ToLower(id)
			if !uuidRe.MatchString(id) {
				return nil, fmt.Errorf("%w: a selected id is not valid", ErrInvalid)
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	case strings.TrimSpace(op.Query) != "":
		var err error
		if ids, err = s.MatchIDs(ctx, op.Query); err != nil {
			return nil, err
		}
	}
	if len(ids) > MaxBulk {
		return nil, fmt.Errorf("%w: that is more than %d transactions; narrow it first", ErrInvalid, MaxBulk)
	}
	return ids, nil
}

func validateOp(op Op) error {
	switch op.Action {
	case "category":
		if op.Category == "" {
			return fmt.Errorf("%w: pick a category", ErrInvalid)
		}
	case "add_tags", "remove_tags":
		if len(op.Tags) == 0 {
			return fmt.Errorf("%w: give at least one tag", ErrInvalid)
		}
		fallthrough
	case "set_tags":
		if len(op.Tags) > 50 {
			return fmt.Errorf("%w: at most 50 tags", ErrInvalid)
		}
		for _, t := range op.Tags {
			if strings.TrimSpace(t) == "" || len(t) > 40 {
				return fmt.Errorf("%w: a tag is 1 to 40 characters", ErrInvalid)
			}
		}
	case "note":
		if len(op.Note) > 2000 {
			return fmt.Errorf("%w: a note is at most 2000 characters", ErrInvalid)
		}
	case "month":
		if len(op.Month) != 7 || op.Month[4] != '-' {
			return fmt.Errorf("%w: month looks like 2026-10", ErrInvalid)
		}
	case "split":
		sum := 0
		if len(op.Parts) < 2 {
			return fmt.Errorf("%w: a split has at least two parts", ErrInvalid)
		}
		for _, p := range op.Parts {
			if p.CategoryID == "" || p.Percent < 1 {
				return fmt.Errorf("%w: each part needs a category and a percent", ErrInvalid)
			}
			sum += p.Percent
		}
		if sum != 100 {
			return fmt.Errorf("%w: the parts add up to %d percent, not 100", ErrInvalid, sum)
		}
	case "link":
		if !uuidRe.MatchString(op.PaymentID) {
			return fmt.Errorf("%w: pick the payment", ErrInvalid)
		}
	}
	return nil
}

// splitParts divides a signed total by percent; the rounding remainder goes to the first part.
func splitParts(total int64, shares []SplitPart) []ledger.SplitPart {
	out := make([]ledger.SplitPart, len(shares))
	var sum int64
	for i, sh := range shares {
		out[i] = ledger.SplitPart{Amount: total * int64(sh.Percent) / 100, CategoryID: sh.CategoryID}
		sum += out[i].Amount
	}
	out[0].Amount += total - sum
	return out
}

func mergeTags(cur []string, op Op) []string {
	norm := func(t string) string { return strings.ToLower(strings.TrimSpace(t)) }
	switch op.Action {
	case "set_tags":
		var out []string
		seen := map[string]bool{}
		for _, t := range op.Tags {
			if n := norm(t); n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		return out
	case "add_tags":
		out := append([]string(nil), cur...)
		have := map[string]bool{}
		for _, t := range cur {
			have[norm(t)] = true
		}
		for _, t := range op.Tags {
			if n := norm(t); n != "" && !have[n] {
				have[n] = true
				out = append(out, n)
			}
		}
		return out
	default: // remove_tags
		drop := map[string]bool{}
		for _, t := range op.Tags {
			drop[norm(t)] = true
		}
		var out []string
		for _, t := range cur {
			if !drop[norm(t)] {
				out = append(out, t)
			}
		}
		return out
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]int{}
	for _, x := range a {
		m[strings.ToLower(x)]++
	}
	for _, x := range b {
		m[strings.ToLower(x)]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
