// Package receipts keeps receipt files, reads them (by hand, or through an
// optional OCR sidecar the owner runs), matches them to transactions, and
// proposes splits from their line items (S19.6). A match is only ever
// suggested; a split is only ever applied when the owner confirms it.
package receipts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/netguard"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/rules"
)

// Errors.
var (
	ErrNotFound = errors.New("receipts: not found")
	ErrInvalid  = errors.New("receipts: invalid request")
)

// MaxFile is the biggest file accepted.
const MaxFile = 10 << 20

// DefaultRetentionDays is how long a receipt file is kept before it is purged (the details stay).
const DefaultRetentionDays = 730

// Item is one line on a receipt.
type Item struct {
	Description string `json:"description"`
	Amount      int64  `json:"amount"` // cents, what the line cost
	Category    string `json:"category,omitempty"`
}

// Receipt is a stored receipt.
type Receipt struct {
	ID         string     `json:"id"`
	Filename   string     `json:"filename"`
	Mime       string     `json:"mime"`
	Size       int        `json:"size"`
	UploadedAt time.Time  `json:"uploaded_at"`
	Merchant   string     `json:"merchant"`
	Date       *string    `json:"date"`
	Total      *int64     `json:"total"`
	Items      []Item     `json:"items"`
	Source     string     `json:"source"`
	TxnID      *string    `json:"txn_id"`
	MatchState string     `json:"match_state"`
	Suggested  *string    `json:"suggested_txn_id"`
	FilePurged *time.Time `json:"file_purged_at"`
	OCRError   string     `json:"ocr_error,omitempty"`
}

// Service is the receipt store.
type Service struct {
	DB     *sql.DB
	Ledger *ledger.Service
	Cat    *categorize.Service
	Now    func() time.Time
	Home   *time.Location
	// Client reads receipts through the OCR sidecar. Tests replace it.
	Client func(allowPrivate bool) *http.Client
	// Box and EncryptFiles seal new receipt files at rest (SOFAR_ENCRYPT_FILES). Files stored plain still read.
	Box          *crypt.Box
	EncryptFiles bool
}

// New builds a Service.
func New(db *sql.DB, led *ledger.Service, cat *categorize.Service, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Ledger: led, Cat: cat, Now: time.Now, Home: home, Client: func(allow bool) *http.Client {
		if allow {
			return &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		}
		return netguard.NewOutboundClient()
	}}
}

// sniff checks the file's real type from its first bytes; the name and the claimed type are not trusted.
func sniff(b []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(b, []byte("%PDF-")):
		return "application/pdf", true
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg", true
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", true
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp", true
	case len(b) > 12 && string(b[4:8]) == "ftyp" && (strings.Contains(string(b[8:16]), "heic") || strings.Contains(string(b[8:16]), "heix") || strings.Contains(string(b[8:16]), "mif1")):
		return "image/heic", true
	}
	return "", false
}

func safeName(n string) string {
	n = normalize.Sanitize(n)
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	if n == "" {
		n = "receipt"
	}
	if len(n) > 120 {
		n = n[:120]
	}
	return n
}

const cols = `id, filename, mime, size, uploaded_at, merchant, to_char(receipt_date,'YYYY-MM-DD'), total, items, source, txn_id::text, match_state, suggested_txn_id::text, file_purged_at`

func scan(row interface{ Scan(...any) error }) (Receipt, error) {
	var r Receipt
	var date, txn, sug sql.NullString
	var total sql.NullInt64
	var purged sql.NullTime
	var items []byte
	if err := row.Scan(&r.ID, &r.Filename, &r.Mime, &r.Size, &r.UploadedAt, &r.Merchant, &date, &total, &items, &r.Source, &txn, &r.MatchState, &sug, &purged); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, ErrNotFound
		}
		return r, err
	}
	if date.Valid {
		r.Date = &date.String
	}
	if total.Valid {
		r.Total = &total.Int64
	}
	if txn.Valid {
		r.TxnID = &txn.String
	}
	if sug.Valid {
		r.Suggested = &sug.String
	}
	if purged.Valid {
		r.FilePurged = &purged.Time
	}
	if err := json.Unmarshal(items, &r.Items); err != nil {
		return r, err
	}
	if r.Items == nil {
		r.Items = []Item{}
	}
	return r, nil
}

// Upload stores a file. The same file twice is the same receipt. If an OCR sidecar is set up, it
// reads the file now; if that fails the receipt is kept for entry by hand and the error is returned in OCRError.
func (s *Service) Upload(ctx context.Context, filename string, data []byte) (Receipt, error) {
	if len(data) == 0 || len(data) > MaxFile {
		return Receipt{}, fmt.Errorf("%w: a receipt file is up to 10 MB", ErrInvalid)
	}
	mime, ok := sniff(data)
	if !ok {
		return Receipt{}, fmt.Errorf("%w: use a photo (jpeg, png, webp, heic) or a pdf", ErrInvalid)
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM receipts WHERE sha256=$1`, hash).Scan(&id)
	if err == nil {
		return s.Get(ctx, id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `INSERT INTO receipts (filename, mime, size, sha256, uploaded_at) VALUES ($1,$2,$3,$4,$5) RETURNING id`, safeName(filename), mime, len(data), hash, s.Now()).Scan(&id); err != nil {
		return Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO receipt_files (receipt_id, data) VALUES ($1,$2)`, id, s.atRest(data)); err != nil {
		return Receipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return Receipt{}, err
	}
	var ocrErr string
	if cfg, on := s.ocrConfig(ctx); on {
		if err = s.read(ctx, cfg, id, mime, data); err != nil {
			ocrErr = "the receipt reader did not work on this one. you can type it in."
		}
	}
	if err = s.Match(ctx, id); err != nil {
		return Receipt{}, err
	}
	r, err := s.Get(ctx, id)
	r.OCRError = ocrErr
	return r, err
}

// Get returns one receipt.
func (s *Service) Get(ctx context.Context, id string) (Receipt, error) {
	return scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM receipts WHERE id=$1`, id))
}

// List returns receipts, newest first; state filters by match state when given.
func (s *Service) List(ctx context.Context, state string) ([]Receipt, error) {
	q := `SELECT ` + cols + ` FROM receipts`
	var args []any
	if state != "" {
		q += ` WHERE match_state=$1`
		args = append(args, state)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY uploaded_at DESC, id LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Receipt{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// File returns the stored file, or ErrNotFound when it was purged.
func (s *Service) File(ctx context.Context, id string) (Receipt, []byte, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return r, nil, err
	}
	var data []byte
	if err = s.DB.QueryRowContext(ctx, `SELECT data FROM receipt_files WHERE receipt_id=$1`, id).Scan(&data); err != nil {
		return r, nil, ErrNotFound
	}
	if crypt.IsSealedFile(data) {
		if s.Box == nil {
			return r, nil, errors.New("receipts: this file is sealed and there is no key to open it")
		}
		if data, err = s.Box.OpenFile(data); err != nil {
			return r, nil, errors.New("receipts: this file could not be opened with the current key")
		}
	}
	return r, data, nil
}

// atRest is what goes into the database: sealed when the owner turned that on.
func (s *Service) atRest(data []byte) []byte {
	if s.EncryptFiles && s.Box != nil {
		return s.Box.SealFile(data)
	}
	return data
}

// Entry is what the owner types in (or the reader found).
type Entry struct {
	Merchant string
	Date     string // 2026-10-02, or empty
	Total    int64  // cents, positive, or 0 for unknown
	Items    []Item
}

func validEntry(e Entry) error {
	if len(e.Merchant) > 120 || len(e.Items) > 300 || e.Total < 0 {
		return fmt.Errorf("%w: that receipt is not in a shape i can keep", ErrInvalid)
	}
	if e.Date != "" {
		if _, err := civil.ParseDate(e.Date); err != nil {
			return fmt.Errorf("%w: the date looks like 2026-10-02", ErrInvalid)
		}
	}
	for _, it := range e.Items {
		if it.Amount < 0 || len(it.Description) > 200 {
			return fmt.Errorf("%w: each line has a description and an amount", ErrInvalid)
		}
	}
	return nil
}

// Update replaces what is known about a receipt (entering it by hand), then looks for its transaction again.
func (s *Service) Update(ctx context.Context, id string, e Entry) (Receipt, error) {
	if err := validEntry(e); err != nil {
		return Receipt{}, err
	}
	return s.save(ctx, id, e, "manual")
}

func (s *Service) save(ctx context.Context, id string, e Entry, source string) (Receipt, error) {
	for i := range e.Items {
		e.Items[i].Description = normalize.Sanitize(e.Items[i].Description)
	}
	items, _ := json.Marshal(e.Items)
	if e.Items == nil {
		items = []byte("[]")
	}
	var date, total any
	if e.Date != "" {
		date = e.Date
	}
	if e.Total > 0 {
		total = e.Total
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE receipts SET merchant=$2, receipt_date=$3::date, total=$4, items=$5, source=$6 WHERE id=$1`, id, normalize.Sanitize(e.Merchant), date, total, items, source)
	if err != nil {
		return Receipt{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Receipt{}, ErrNotFound
	}
	if err = s.Match(ctx, id); err != nil {
		return Receipt{}, err
	}
	return s.Get(ctx, id)
}

// Delete removes a receipt and its file. Nothing about the transaction changes.
func (s *Service) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM receipts WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Purge drops the files of receipts older than the retention, keeping what was read from them.
// Receipts still waiting to be matched are not purged. Zero days keeps everything.
func (s *Service) Purge(ctx context.Context, days int) (int, error) {
	if days <= 0 {
		return 0, nil
	}
	rows, err := s.DB.QueryContext(ctx, `DELETE FROM receipt_files f USING receipts r WHERE r.id=f.receipt_id AND r.uploaded_at < $1 AND r.match_state='confirmed' RETURNING r.id`, s.Now().AddDate(0, 0, -days))
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		s.DB.ExecContext(ctx, `UPDATE receipts SET file_purged_at=$2 WHERE id=$1`, id, s.Now())
	}
	return len(ids), nil
}

// RetentionDays reads the setting.
func (s *Service) RetentionDays(ctx context.Context) int {
	var raw []byte
	d := DefaultRetentionDays
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='receipt_retention_days'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &d)
	}
	return d
}

// SetRetentionDays stores it (0 keeps files forever).
func (s *Service) SetRetentionDays(ctx context.Context, d int) error {
	if d < 0 || d > 3650 {
		return fmt.Errorf("%w: keep files for 0 to 3650 days", ErrInvalid)
	}
	raw, _ := json.Marshal(d)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('receipt_retention_days',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// ---- matching ----

// Candidate is a transaction a receipt might belong to.
type Candidate struct {
	TxnID       string  `json:"txn_id"`
	Date        string  `json:"date"`
	Amount      int64   `json:"amount"`
	Description string  `json:"description"`
	Score       float64 `json:"score"`
}

// merchantSimilar is true when two merchant names plausibly name the same place.
func merchantSimilar(a, b string) bool {
	a, b = normalize.Normalize(a), normalize.Normalize(b)
	if a == "" || b == "" {
		return false
	}
	if strings.Contains(a, b) || strings.Contains(b, a) {
		return true
	}
	return normalize.Similarity(a, b) >= 0.45
}

// Candidates lists transactions with the receipt's exact total, near its date, whose merchant
// reads the same. An amount and a date alone are not enough, because many purchases share them.
func (s *Service) Candidates(ctx context.Context, id string) ([]Candidate, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Total == nil || *r.Total <= 0 || r.Merchant == "" {
		return nil, nil
	}
	lo, hi := "0001-01-01", "9999-12-31"
	var center civil.Date
	if r.Date != nil {
		center, _ = civil.ParseDate(*r.Date)
		lo, hi = center.AddDays(-5).String(), center.AddDays(5).String()
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT x.id, to_char(coalesce(x.transacted_on, x.posted_on),'YYYY-MM-DD'), x.amount, x.description
		FROM raw_transactions x LEFT JOIN transaction_overlays o ON o.raw_txn_id=x.id
		WHERE x.amount = $1 AND x.retired_at IS NULL AND coalesce(o.hidden,false)=false AND coalesce(x.transacted_on, x.posted_on) BETWEEN $2::date AND $3::date
		  AND NOT EXISTS (SELECT 1 FROM receipts rc WHERE rc.txn_id=x.id AND rc.id<>$4)
		ORDER BY coalesce(x.transacted_on, x.posted_on) DESC LIMIT 20`, -*r.Total, lo, hi, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Candidate
	for rows.Next() {
		var c Candidate
		if err = rows.Scan(&c.TxnID, &c.Date, &c.Amount, &c.Description); err != nil {
			return nil, err
		}
		if !merchantSimilar(normalize.MerchantKey(c.Description), r.Merchant) {
			continue
		}
		c.Score = 1
		if r.Date != nil {
			d, _ := civil.ParseDate(c.Date)
			gap := d.DaysSince(center)
			if gap < 0 {
				gap = -gap
			}
			c.Score = 1 - float64(gap)/10
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Match looks for the receipt's transaction. It records a suggestion only when exactly one
// candidate fits (or one is clearly closest in date); the owner confirms it. It never links on its own.
func (s *Service) Match(ctx context.Context, id string) error {
	r, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if r.MatchState == "confirmed" {
		return nil
	}
	cs, err := s.Candidates(ctx, id)
	if err != nil {
		return err
	}
	var pick *Candidate
	switch {
	case len(cs) == 1:
		pick = &cs[0]
	case len(cs) > 1:
		best, second := 0, -1
		for i := range cs {
			if cs[i].Score > cs[best].Score {
				second, best = best, i
			} else if i != best && (second < 0 || cs[i].Score > cs[second].Score) {
				second = i
			}
		}
		if second >= 0 && cs[best].Score-cs[second].Score >= 0.2 {
			pick = &cs[best]
		}
	}
	if pick == nil {
		_, err = s.DB.ExecContext(ctx, `UPDATE receipts SET match_state='unmatched', suggested_txn_id=NULL WHERE id=$1`, id)
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE receipts SET match_state='suggested', suggested_txn_id=$2 WHERE id=$1`, id, pick.TxnID)
	return err
}

// Confirm attaches a receipt to a transaction the owner chose (or accepted as suggested).
func (s *Service) Confirm(ctx context.Context, id, txnID string) (Receipt, error) {
	if _, err := s.Ledger.Get(ctx, txnID); err != nil {
		return Receipt{}, ErrNotFound
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE receipts SET txn_id=$2, match_state='confirmed', suggested_txn_id=NULL WHERE id=$1`, id, txnID)
	if err != nil {
		return Receipt{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Receipt{}, ErrNotFound
	}
	return s.Get(ctx, id)
}

// Detach drops the attachment.
func (s *Service) Detach(ctx context.Context, id string) (Receipt, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE receipts SET txn_id=NULL, match_state='unmatched', suggested_txn_id=NULL WHERE id=$1`, id)
	if err != nil {
		return Receipt{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Receipt{}, ErrNotFound
	}
	if err = s.Match(ctx, id); err != nil {
		return Receipt{}, err
	}
	return s.Get(ctx, id)
}

// ForTxn lists the receipts attached to a transaction.
func (s *Service) ForTxn(ctx context.Context, txnID string) ([]Receipt, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM receipts WHERE txn_id=$1 ORDER BY uploaded_at`, txnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Receipt{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- proposing and applying splits ----

// ItemKey is how an item is remembered: lower case words, no numbers or sizes.
func ItemKey(desc string) string {
	var words []string
	for _, w := range strings.Fields(strings.ToLower(normalize.Sanitize(desc))) {
		w = strings.Trim(w, ".,;:!?()[]{}\"'*#-/")
		if len(w) < 3 || strings.IndexFunc(w, func(r rune) bool { return r >= '0' && r <= '9' }) >= 0 {
			continue
		}
		words = append(words, w)
		if len(words) == 4 {
			break
		}
	}
	return strings.Join(words, " ")
}

// Proposal is a suggested split of a transaction by a receipt's lines.
type Proposal struct {
	TxnID   string `json:"txn_id"`
	Items   []Item `json:"items"` // each with the category suggested for it, or empty
	Parts   []Part `json:"parts"` // only when every line has a category
	Missing int    `json:"missing"`
	Extra   int64  `json:"extra"` // tax, tip or fees: the transaction's total minus the lines
}

// Part is one category's share.
type Part struct {
	CategoryID string `json:"category_id"`
	Amount     int64  `json:"amount"` // signed like the transaction
}

// Propose suggests categories for a receipt's lines (what the owner chose before, then the category
// rules) and the split they make. It writes nothing.
func (s *Service) Propose(ctx context.Context, id string) (Proposal, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	if r.TxnID == nil {
		return Proposal{}, fmt.Errorf("%w: attach the receipt to its transaction first", ErrInvalid)
	}
	t, err := s.Ledger.Get(ctx, *r.TxnID)
	if err != nil {
		return Proposal{}, ErrNotFound
	}
	return s.ProposeItems(ctx, t, r.Items)
}

// ProposeItems suggests categories for lines paid by one transaction. It writes nothing.
func (s *Service) ProposeItems(ctx context.Context, t ledger.Txn, items []Item) (Proposal, error) {
	if len(items) == 0 {
		return Proposal{TxnID: t.ID, Items: []Item{}}, nil
	}
	rs, err := s.Cat.Rules.List(ctx, s.DB)
	if err != nil {
		return Proposal{}, err
	}
	var kind string
	s.DB.QueryRowContext(ctx, `SELECT kind FROM accounts WHERE id=$1`, t.AccountID).Scan(&kind)
	p := Proposal{TxnID: t.ID, Items: []Item{}}
	for _, it := range items {
		it.Category = s.categoryFor(ctx, rs, kind, t, it)
		if it.Category == "" {
			p.Missing++
		}
		p.Items = append(p.Items, it)
	}
	p.Extra = int64(t.Amount.Abs())
	for _, it := range p.Items {
		p.Extra -= it.Amount
	}
	if p.Missing == 0 {
		if p.Parts, err = parts(t.Amount, p.Items); err != nil {
			return p, nil
		}
	}
	return p, nil
}

func (s *Service) categoryFor(ctx context.Context, rs []rules.Rule, kind string, t ledger.Txn, it Item) string {
	if it.Category != "" {
		return it.Category
	}
	var cat string
	if k := ItemKey(it.Description); k != "" && s.DB.QueryRowContext(ctx, `SELECT category_id FROM item_categories WHERE item_key=$1`, k).Scan(&cat) == nil {
		return cat
	}
	rt := rules.FromBank("", it.Description, "", "", t.AccountID, kind, -it.Amount, t.PostedOn)
	if res, _ := rules.Evaluate(rt, rs); res.Category != "" {
		return res.Category
	}
	return ""
}

// parts groups items by category and spreads the transaction's whole amount over the groups
// in proportion to what each group's lines cost, so tax and tip land where the money went.
func parts(total money.Cents, items []Item) ([]Part, error) {
	var order []string
	sums := map[string]int64{}
	for _, it := range items {
		if it.Category == "" {
			return nil, fmt.Errorf("%w: every line needs a category", ErrInvalid)
		}
		if _, ok := sums[it.Category]; !ok {
			order = append(order, it.Category)
		}
		sums[it.Category] += it.Amount
	}
	w := make([]int64, len(order))
	for i, c := range order {
		w[i] = sums[c]
	}
	var out []Part
	for i, a := range money.Apportion(total, w) {
		if a != 0 {
			out = append(out, Part{CategoryID: order[i], Amount: int64(a)})
		}
	}
	return out, nil
}

// Apply splits the receipt's transaction by the lines the owner confirmed.
func (s *Service) Apply(ctx context.Context, tx *sql.Tx, actor events.Actor, id string, items []Item) (events.Event, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return events.Event{}, err
	}
	if r.TxnID == nil {
		return events.Event{}, fmt.Errorf("%w: attach the receipt to its transaction first", ErrInvalid)
	}
	return s.ApplyItems(ctx, tx, actor, *r.TxnID, items)
}

// ApplyItems splits a transaction by lines the owner confirmed, as one overlay event, and remembers
// each line's category for next time (only what the owner confirmed here is learned).
func (s *Service) ApplyItems(ctx context.Context, tx *sql.Tx, actor events.Actor, txnID string, items []Item) (events.Event, error) {
	t, err := s.Ledger.Get(ctx, txnID)
	if err != nil {
		return events.Event{}, ErrNotFound
	}
	if len(items) == 0 {
		return events.Event{}, fmt.Errorf("%w: there are no lines to split by", ErrInvalid)
	}
	ps, err := parts(t.Amount, items)
	if err != nil {
		return events.Event{}, err
	}
	if len(ps) < 2 {
		return events.Event{}, fmt.Errorf("%w: those lines all belong to one category, so there is nothing to split", ErrInvalid)
	}
	lp := make([]ledger.SplitPart, len(ps))
	for i, p := range ps {
		lp[i] = ledger.SplitPart{Amount: p.Amount, CategoryID: p.CategoryID}
	}
	e, err := s.Ledger.Apply(ctx, tx, actor, t.ID, ledger.KindSplit, ledger.Split{TxnID: t.ID, Parts: lp}, "")
	if err != nil {
		return e, err
	}
	for _, it := range items {
		if k := ItemKey(it.Description); k != "" && it.Category != "" {
			if _, err = tx.ExecContext(ctx, `INSERT INTO item_categories (item_key, category_id) VALUES ($1,$2)
				ON CONFLICT (item_key) DO UPDATE SET n = CASE WHEN item_categories.category_id = EXCLUDED.category_id THEN item_categories.n + 1 ELSE 1 END,
				category_id = EXCLUDED.category_id, updated_at = now()`, k, it.Category); err != nil {
				return e, err
			}
		}
	}
	return e, nil
}

// ---- the optional OCR sidecar ----

type ocrConfig struct {
	URL          string `json:"url"`
	AllowPrivate bool   `json:"allow_private"`
}

// SetOCR stores the sidecar's address ("" turns it off).
func (s *Service) SetOCR(ctx context.Context, url string, allowPrivate bool) error {
	if url != "" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("%w: the reader's address starts with http:// or https://", ErrInvalid)
	}
	raw, _ := json.Marshal(ocrConfig{URL: url, AllowPrivate: allowPrivate})
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('receipt_ocr',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// OCR reports whether a reader is set up and where (the address is the owner's own).
func (s *Service) OCR(ctx context.Context) (url string, allowPrivate, on bool) {
	c, on := s.ocrConfig(ctx)
	return c.URL, c.AllowPrivate, on
}

func (s *Service) ocrConfig(ctx context.Context) (ocrConfig, bool) {
	var raw []byte
	var c ocrConfig
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='receipt_ocr'`).Scan(&raw) != nil || json.Unmarshal(raw, &c) != nil || c.URL == "" {
		return c, false
	}
	return c, true
}

// read sends the file to the sidecar and keeps what it found. The contract is small: POST the
// file bytes with its content type; answer JSON {merchant, date, total_cents, items:[{description, amount_cents}]}.
func (s *Service) read(ctx context.Context, cfg ocrConfig, id, mime string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mime)
	resp, err := s.Client(cfg.AllowPrivate).Do(req)
	if err != nil {
		return errors.New("receipts: the reader could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("receipts: the reader answered HTTP %d", resp.StatusCode)
	}
	var out struct {
		Merchant string `json:"merchant"`
		Date     string `json:"date"`
		Total    int64  `json:"total_cents"`
		Items    []struct {
			Description string `json:"description"`
			Amount      int64  `json:"amount_cents"`
		} `json:"items"`
	}
	if err = json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&out); err != nil {
		return errors.New("receipts: the reader's answer could not be read")
	}
	e := Entry{Merchant: out.Merchant, Date: out.Date, Total: out.Total}
	for _, it := range out.Items {
		if it.Amount >= 0 {
			e.Items = append(e.Items, Item{Description: it.Description, Amount: it.Amount})
		}
	}
	if len(e.Items) > 300 {
		e.Items = e.Items[:300]
	}
	if _, derr := civil.ParseDate(e.Date); derr != nil {
		e.Date = ""
	}
	if e.Total < 0 {
		e.Total = 0
	}
	_, err = s.saveNoMatch(ctx, id, e)
	return err
}

func (s *Service) saveNoMatch(ctx context.Context, id string, e Entry) (int64, error) {
	items, _ := json.Marshal(e.Items)
	if e.Items == nil {
		items = []byte("[]")
	}
	var date, total any
	if e.Date != "" {
		date = e.Date
	}
	if e.Total > 0 {
		total = e.Total
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE receipts SET merchant=$2, receipt_date=$3::date, total=$4, items=$5, source='ocr' WHERE id=$1`, id, normalize.Sanitize(e.Merchant), date, total, items)
	return 0, err
}
