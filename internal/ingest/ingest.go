// Package ingest turns provider data into the ledger without ever losing a user
// decision (S11, S13, S19.24). One database transaction per account batch:
// account identity, upsert by (account, bank id), bank edits that keep the
// overlay, id-rotation healing, possible duplicates, pending rows that become
// their posted rows, vanished rows kept and flagged, tombstones respected,
// coverage and balance snapshots. Running the same pull twice changes nothing.
package ingest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/importer"
	"github.com/alec-jensen/sofar/internal/manual"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/store"
)

// KindBankEdit records that the bank changed a posted transaction.
const KindBankEdit = "ingest.bank_edit"

// BankEdit is the payload: what the bank said before and now (untrusted text, never logged).
type BankEdit struct {
	Old Fields `json:"old"`
	New Fields `json:"new"`
}

// Fields are the bank-owned columns of a row.
type Fields struct {
	Posted      string `json:"posted"`
	Amount      int64  `json:"amount"`
	Description string `json:"description"`
	Payee       string `json:"payee"`
	Memo        string `json:"memo"`
	Pending     bool   `json:"pending"`
}

// Service ingests batches.
type Service struct {
	DB   *sql.DB
	Reg  *events.Registry
	Home *time.Location
	Now  func() time.Time
	// PendingDropDays is how long a pending row that never posts is kept (S19.24).
	PendingDropDays int
	// OnChange runs in each account's transaction after it changed something: the
	// hook for jobs that must be enqueued with the change (matching, suggestions).
	OnChange func(ctx context.Context, tx *sql.Tx) error
}

// New builds a Service and registers its event payload.
func New(db *sql.DB, reg *events.Registry, home *time.Location) *Service {
	reg.Register(KindBankEdit, 1, BankEdit{})
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Reg: reg, Home: home, Now: time.Now, PendingDropDays: 14}
}

// Options describes the request a batch answers.
type Options struct {
	// ConnectionID owns the accounts (a connections row id).
	ConnectionID string
	// Window is what was requested. When FullWindow is set the response is
	// complete for it, so a stored posted row missing from it is flagged.
	Window     provider.Window
	FullWindow bool
}

// Result counts what a batch did.
type Result struct {
	Inserted, Updated, BankEdits, Healed, Posted, Retired, Vanished, Returned, Duplicates, Skipped int
	Accounts                                                                                       int
	SkippedAccounts                                                                                []string
}

func (r *Result) add(o Result) {
	r.Inserted += o.Inserted
	r.Updated += o.Updated
	r.BankEdits += o.BankEdits
	r.Healed += o.Healed
	r.Posted += o.Posted
	r.Retired += o.Retired
	r.Vanished += o.Vanished
	r.Returned += o.Returned
	r.Duplicates += o.Duplicates
	r.Skipped += o.Skipped
	r.Accounts += o.Accounts
}

// Apply ingests one response. Accounts whose errors say they failed are left
// untouched (a partial failure keeps what succeeded, S15).
func (s *Service) Apply(ctx context.Context, b provider.Batch, o Options) (Result, error) {
	var res Result
	failed := map[string]bool{}
	connFailed := map[string]bool{}
	for _, e := range b.Errors {
		switch e.Kind {
		case provider.KindAccount:
			failed[e.AccountID] = true
		case provider.KindAuth:
			if e.ConnID != "" {
				connFailed[e.ConnID] = true
			}
		}
	}
	for _, ab := range b.Accounts {
		ab, dropped := cleanAccountBatch(ab)
		res.Skipped += dropped
		if failed[ab.Account.ProviderID] || connFailed[ab.Account.ConnID] {
			res.SkippedAccounts = append(res.SkippedAccounts, ab.Account.ProviderID)
			continue
		}
		r, err := s.applyAccount(ctx, ab, o)
		if err != nil {
			return res, fmt.Errorf("ingest account: %w", err)
		}
		res.add(r)
	}
	return res, nil
}

// Bank strings are untrusted input (CLAUDE.md 9). One bad row must never stop an account from syncing, and
// the bank keeps sending it, so a poison pill would block every later pull. The database refuses NUL bytes and
// invalid UTF-8 in text, and dates far outside any real statement.
const (
	earliestBankYear = 1970
	latestBankYear   = 2200
)

// cleanText removes what a text column cannot hold. Everything else is kept as the bank sent it.
func cleanText(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, string(rune(0)), "")
	}
	return strings.ToValidUTF8(s, "")
}

// cleanTime turns an instant no statement could carry into "absent".
func cleanTime(t time.Time) time.Time {
	if y := t.Year(); y < earliestBankYear || y > latestBankYear {
		return time.Time{}
	}
	return t
}

// cleanAccountBatch sanitizes one account's strings and dates and collapses a repeated provider id in one
// response into a single row: the posted copy wins over a pending one, otherwise the first. A row with no
// provider id cannot be told from another or recognised on the next pull, so it is left out. Rows left out are
// counted in the second result so a sync that dropped something says so.
func cleanAccountBatch(ab provider.AccountBatch) (provider.AccountBatch, int) {
	dropped := 0
	a := &ab.Account
	a.ProviderID, a.ConnID, a.Name, a.Institution, a.Mask, a.Currency = cleanText(a.ProviderID), cleanText(a.ConnID), cleanText(a.Name), cleanText(a.Institution), cleanText(a.Mask), cleanText(a.Currency)
	if a.BalanceDate != nil {
		if t := cleanTime(*a.BalanceDate); t.IsZero() {
			a.BalanceDate = nil
		} else {
			a.BalanceDate = &t
		}
	}
	at := map[string]int{}
	out := make([]provider.Txn, 0, len(ab.Txns))
	for _, t := range ab.Txns {
		t.ProviderID, t.Description, t.Payee, t.Memo, t.MCC = cleanText(t.ProviderID), cleanText(t.Description), cleanText(t.Payee), cleanText(t.Memo), cleanText(t.MCC)
		t.Posted, t.TransactedAt = cleanTime(t.Posted), cleanTime(t.TransactedAt)
		if t.ProviderID == "" {
			dropped++
			continue
		}
		if i, seen := at[t.ProviderID]; seen {
			dropped++
			if out[i].Pending && !t.Pending {
				out[i] = t
			}
			continue
		}
		at[t.ProviderID] = len(out)
		out = append(out, t)
	}
	ab.Txns = out
	return ab, dropped
}

var maskRe = regexp.MustCompile(`(\d{4})\)?\s*$`)

// mask pulls trailing digits out of an account name such as "Individual (1234)".
func mask(name string) string {
	if m := maskRe.FindStringSubmatch(strings.TrimSpace(name)); m != nil {
		return m[1]
	}
	return ""
}

// subtype guesses what an account is from its name; the owner confirms it (S19.7).
func subtype(name, institution string) string {
	n := " " + strings.ToLower(name) + " "
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(n, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("brokerage", "invest", " ira", "401k", "401(k)", "roth", "retire", " hsa", "529", "stock", "crypto", "trading"):
		return "investment"
	case has("credit", " card", "visa", "mastercard", "amex", "american express", "discover"):
		return "credit_card"
	case has("sav", "money market", " cd ", "share"):
		return "savings"
	case has("loan", "mortgage"):
		return "loan"
	}
	_ = institution
	return "checking"
}

// accountID finds or creates the account (S13). A provider account id match wins;
// on a re-link (new ids) the account is found by institution, name and mask and
// its ids are updated, so history is merged rather than duplicated.
func (s *Service) accountID(ctx context.Context, tx *sql.Tx, a provider.Account, o Options) (string, bool, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE provider='simplefin' AND connection_id=$1 AND provider_account_id=$2`, o.ConnectionID, a.ProviderID).Scan(&id)
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET disconnected_at=NULL WHERE id=$1 AND disconnected_at IS NOT NULL`, id)
		return id, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	mk := mask(a.Name)
	err = tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE provider='simplefin' AND lower(institution)=lower($1) AND lower(name)=lower($2) AND mask=$3 AND (connection_id <> $4 OR provider_account_id <> $5) ORDER BY created_at LIMIT 1`,
		a.Institution, a.Name, mk, o.ConnectionID, a.ProviderID).Scan(&id)
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET connection_id=$2, provider_account_id=$3, active=true, disconnected_at=NULL WHERE id=$1`, id, o.ConnectionID, a.ProviderID)
		return id, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	cur := a.Currency
	if cur == "" {
		cur = "USD"
	}
	// a new account starts as tracked: its transactions are visible but do not count until the owner says it is a budget account
	err = tx.QueryRowContext(ctx, `INSERT INTO accounts (provider, connection_id, provider_account_id, name, institution, mask, currency, kind, subtype)
		VALUES ('simplefin',$1,$2,$3,$4,$5,$6,'tracked',$7) RETURNING id`, o.ConnectionID, a.ProviderID, a.Name, a.Institution, mk, cur, subtype(a.Name, a.Institution)).Scan(&id)
	return id, true, err
}

func (s *Service) date(t time.Time) civil.Date { return civil.DateOf(t.In(s.Home)) }

// twinKey is what identical purchases share.
type twinKey struct {
	posted      civil.Date
	amount      int64
	description string
	payee       string
}

type stored struct {
	ID          string
	ProviderID  string
	Posted      civil.Date
	Amount      int64
	Description string
	Payee       string
	Memo        string
	Pending     bool
	Missing     bool
	FirstSeen   time.Time
	Manual      bool
	Imported    bool
}

func (s *Service) loadStored(ctx context.Context, tx *sql.Tx, account string) (map[string]*stored, error) {
	rs, err := tx.QueryContext(ctx, `SELECT id, provider_txn_id, posted_on, amount, description, payee, memo, pending, missing_from_bank_at IS NOT NULL, first_seen_at, import_batch_id IS NOT NULL
		FROM raw_transactions WHERE account_id=$1 AND retired_at IS NULL`, account)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]*stored{}
	for rs.Next() {
		var x stored
		var d time.Time
		if err = rs.Scan(&x.ID, &x.ProviderID, &d, &x.Amount, &x.Description, &x.Payee, &x.Memo, &x.Pending, &x.Missing, &x.FirstSeen, &x.Imported); err != nil {
			return nil, err
		}
		x.Posted = civil.DateOf(d)
		x.Manual = strings.HasPrefix(x.ProviderID, manual.IDPrefix)
		out[x.ProviderID] = &x
	}
	return out, rs.Err()
}

func rowDates(s *Service, t provider.Txn) (posted civil.Date, transacted *civil.Date) {
	if !t.TransactedAt.IsZero() {
		d := s.date(t.TransactedAt)
		transacted = &d
	}
	switch {
	case !t.Posted.IsZero():
		posted = s.date(t.Posted)
	case transacted != nil:
		posted = *transacted // a pending item has no posted date yet
	default:
		posted = s.date(s.Now())
	}
	return
}

func nullDate(d *civil.Date) any {
	if d == nil {
		return nil
	}
	return d.String()
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func fieldsOf(x *stored) Fields {
	return Fields{x.Posted.String(), x.Amount, x.Description, x.Payee, x.Memo, x.Pending}
}

func (s *Service) applyAccount(ctx context.Context, ab provider.AccountBatch, o Options) (Result, error) {
	var res Result
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(731893)`); err != nil { // one ingest at a time
		return res, err
	}
	account, _, err := s.accountID(ctx, tx, ab.Account, o)
	if err != nil {
		return res, err
	}
	res.Accounts = 1
	have, err := s.loadStored(ctx, tx, account)
	if err != nil {
		return res, err
	}
	returned := map[string]bool{}
	ids := make([]string, 0, len(ab.Txns))
	for _, t := range ab.Txns {
		returned[t.ProviderID] = true
		ids = append(ids, t.ProviderID)
	}
	tomb := map[string]bool{}
	ts, err := tx.QueryContext(ctx, `SELECT provider_txn_id FROM hidden_tombstones WHERE account_id=$1 AND provider_txn_id = ANY($2::text[])`, account, store.TextArray(ids))
	if err != nil {
		return res, err
	}
	for ts.Next() {
		var id string
		ts.Scan(&id)
		tomb[id] = true
	}
	ts.Close()
	aliased := map[string]string{} // old id -> new id, so a rotated id seen again is not a new row
	as, err := tx.QueryContext(ctx, `SELECT old_id, new_id FROM txn_id_aliases WHERE account_id=$1`, account)
	if err != nil {
		return res, err
	}
	for as.Next() {
		var a, b string
		as.Scan(&a, &b)
		aliased[a] = b
	}
	as.Close()

	// Identical purchases (same day, amount and text) whose ids all rotate in one response cannot be told
	// apart, but they can be counted. When as many unknown incoming rows share the key as stored rows do,
	// each is paired with one stored row, so the label is kept on a live row (S11).
	twins := map[twinKey]int{}
	for _, t := range ab.Txns {
		if t.Pending || tomb[t.ProviderID] {
			continue
		}
		if _, known := have[t.ProviderID]; known {
			continue
		}
		if _, known := aliased[t.ProviderID]; known {
			continue
		}
		posted, _ := rowDates(s, t)
		twins[twinKey{posted, int64(t.Amount), t.Description, t.Payee}]++
	}

	var earliest *civil.Date
	for _, t := range ab.Txns {
		posted, transacted := rowDates(s, t)
		if !t.Pending && (earliest == nil || posted.Before(*earliest)) {
			p := posted
			earliest = &p
		}
		if tomb[t.ProviderID] {
			res.Skipped++ // hidden transactions are never re-imported
			continue
		}
		pid := t.ProviderID
		if to, ok := aliased[pid]; ok {
			pid = to // an old id that was healed onto a new one
		}
		if x, ok := have[pid]; ok {
			changed, edit, err := s.update(ctx, tx, x, t, posted, transacted)
			if err != nil {
				return res, err
			}
			if x.Missing {
				if _, err = tx.ExecContext(ctx, `UPDATE raw_transactions SET missing_from_bank_at=NULL WHERE id=$1`, x.ID); err != nil {
					return res, err
				}
				res.Returned++
			}
			if changed {
				res.Updated++
			}
			if edit {
				res.BankEdits++
			}
			continue
		}
		if healed, err := s.heal(ctx, tx, account, have, returned, twins, t, posted); err != nil {
			return res, err
		} else if healed {
			res.Healed++
			continue
		}
		if !t.Pending {
			if ok, err := s.postPending(ctx, tx, account, have, returned, t, posted, transacted); err != nil {
				return res, err
			} else if ok {
				res.Posted++
				continue
			}
		}
		dup, err := s.insert(ctx, tx, account, t, posted, transacted)
		if err != nil {
			return res, err
		}
		res.Inserted++
		if dup {
			res.Duplicates++
		}
	}

	// vanished rows and pending rows that never posted
	cutoff := s.date(s.Now()).AddDays(-s.PendingDropDays)
	for _, x := range have {
		if returned[x.ProviderID] || x.Manual {
			continue
		}
		switch {
		case x.Pending:
			if civil.DateOf(x.FirstSeen.In(s.Home)).Before(cutoff) {
				if _, err = tx.ExecContext(ctx, `UPDATE raw_transactions SET retired_at=now(), retired_reason='never_posted' WHERE id=$1 AND retired_at IS NULL`, x.ID); err != nil {
					return res, err
				}
				res.Retired++
			}
		case o.FullWindow && !x.Imported && !x.Missing && !x.Posted.Before(s.date(o.Window.Start)) && x.Posted.Before(s.date(o.Window.End)):
			if _, err = tx.ExecContext(ctx, `UPDATE raw_transactions SET missing_from_bank_at=now() WHERE id=$1`, x.ID); err != nil {
				return res, err
			}
			res.Vanished++
		}
	}

	// coverage and balance snapshot
	if _, err = tx.ExecContext(ctx, `INSERT INTO account_coverage (account_id, earliest_date, last_success_at) VALUES ($1,$2,now())
		ON CONFLICT (account_id) DO UPDATE SET earliest_date = LEAST(account_coverage.earliest_date, EXCLUDED.earliest_date), last_success_at=now()`, account, nullDate(earliest)); err != nil {
		return res, err
	}
	if a := ab.Account; a.Balance != nil || a.Available != nil {
		var bal, avail any
		if a.Balance != nil {
			bal = int64(*a.Balance)
		}
		if a.Available != nil {
			avail = int64(*a.Available)
		}
		var bd any
		if a.BalanceDate != nil {
			bd = *a.BalanceDate
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO balance_snapshots (account_id, balance, available, balance_date) VALUES ($1,$2,$3,$4)`, account, bal, avail, bd); err != nil {
			return res, err
		}
	}
	if s.OnChange != nil && (res.Inserted+res.Updated+res.Healed+res.Posted+res.Retired+res.Vanished+res.Returned) > 0 {
		if err = s.OnChange(ctx, tx); err != nil {
			return res, err
		}
	}
	return res, tx.Commit()
}

// update applies the bank's current view of a row we already have. A change to
// a posted row is a bank edit: the columns update in place, the overlay is
// untouched, and an event records old and new (S11).
func (s *Service) update(ctx context.Context, tx *sql.Tx, x *stored, t provider.Txn, posted civil.Date, transacted *civil.Date) (changed, edit bool, err error) {
	if x.Manual {
		return false, false, nil
	}
	if !t.Pending && t.Posted.IsZero() && transacted == nil {
		posted = x.Posted // the bank sent no usable date for a settled row: keep the day it was first filed under
	}
	if x.Posted == posted && x.Amount == int64(t.Amount) && x.Description == t.Description && x.Payee == t.Payee && x.Memo == t.Memo && x.Pending == t.Pending {
		_, err = tx.ExecContext(ctx, `UPDATE raw_transactions SET last_seen_at=now() WHERE id=$1`, x.ID)
		return false, false, err
	}
	if x.Pending == false && t.Pending {
		return false, false, nil // a posted row never goes back to pending
	}
	old := fieldsOf(x)
	if _, err = tx.ExecContext(ctx, `UPDATE raw_transactions SET posted_on=$2, posted_instant=$3, transacted_on=coalesce($4, transacted_on), transacted_instant=coalesce($5, transacted_instant),
		amount=$6, description=$7, payee=$8, memo=$9, mcc=$10, pending=$11, fingerprint=$12, last_seen_at=now() WHERE id=$1`,
		x.ID, posted.String(), nullTime(t.Posted), nullDate(transacted), nullTime(t.TransactedAt), int64(t.Amount), t.Description, t.Payee, t.Memo, t.MCC, t.Pending,
		importer.Fingerprint(accountOf(ctx, tx, x.ID), posted, t.Amount, t.Description)); err != nil {
		return false, false, err
	}
	if err = capLinks(ctx, tx, x.ID); err != nil {
		return false, false, err
	}
	if x.Pending && !t.Pending {
		return true, false, nil // pending became posted under the same id: not an edit
	}
	nw := Fields{posted.String(), int64(t.Amount), t.Description, t.Payee, t.Memo, t.Pending}
	if _, err = events.Append(ctx, tx, s.Reg, events.New{Actor: events.ActorSystem, Kind: KindBankEdit, SubjectType: "txn", SubjectID: x.ID, Payload: BankEdit{Old: old, New: nw}}); err != nil {
		return false, false, err
	}
	return true, true, nil
}

func accountOf(ctx context.Context, tx *sql.Tx, txn string) string {
	var a string
	tx.QueryRowContext(ctx, `SELECT account_id::text FROM raw_transactions WHERE id=$1`, txn).Scan(&a)
	return a
}

// capLinks shrinks links on a row whose amount changed so that none exceeds it
// (a tip that changed the posted amount, S12a).
func capLinks(ctx context.Context, tx *sql.Tx, id string) error {
	var capacity int64
	if err := tx.QueryRowContext(ctx, `SELECT abs(amount) FROM raw_transactions WHERE id=$1`, id).Scan(&capacity); err != nil {
		return err
	}
	rs, err := tx.QueryContext(ctx, `SELECT id, amount FROM links WHERE expense_txn_id=$1 AND state IN ('tentative','confirmed') ORDER BY id`, id)
	if err != nil {
		return err
	}
	type lk struct{ id, amount int64 }
	var all []lk
	for rs.Next() {
		var l lk
		rs.Scan(&l.id, &l.amount)
		all = append(all, l)
	}
	rs.Close()
	left := capacity
	for _, l := range all {
		switch {
		case l.amount <= left:
			left -= l.amount
		case left > 0:
			if _, err = tx.ExecContext(ctx, `UPDATE links SET amount=$2, updated_at=now() WHERE id=$1`, l.id, left); err != nil {
				return err
			}
			left = 0
		default:
			if _, err = tx.ExecContext(ctx, `UPDATE links SET state='removed', updated_at=now() WHERE id=$1`, l.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// heal re-keys a stored row whose bank id rotated (S11): the unknown incoming id
// matches a stored row on posted date, amount, description and payee, and the
// stored id was not returned in this response.
func (s *Service) heal(ctx context.Context, tx *sql.Tx, account string, have map[string]*stored, returned map[string]bool, twins map[twinKey]int, t provider.Txn, posted civil.Date) (bool, error) {
	if t.Pending {
		return false, nil
	}
	key := twinKey{posted, int64(t.Amount), t.Description, t.Payee}
	var cand *stored
	n := 0
	for _, x := range have {
		if x.Manual || x.Imported || x.Pending || returned[x.ProviderID] {
			continue
		}
		if x.Posted == posted && x.Amount == int64(t.Amount) && x.Description == t.Description && x.Payee == t.Payee {
			// among identical twins the oldest stored row goes first, so the pairing is repeatable
			if cand == nil || x.FirstSeen.Before(cand.FirstSeen) || (x.FirstSeen.Equal(cand.FirstSeen) && x.ID < cand.ID) {
				cand = x
			}
			n++
		}
	}
	if n == 0 || (n > 1 && n != twins[key]) {
		return false, nil // none, or ambiguous and not matched one to one: never guess
	}
	twins[key]--
	if _, err := tx.ExecContext(ctx, `UPDATE raw_transactions SET provider_txn_id=$2, last_seen_at=now() WHERE id=$1`, cand.ID, t.ProviderID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO txn_id_aliases (account_id, old_id, new_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, account, cand.ProviderID, t.ProviderID); err != nil {
		return false, err
	}
	delete(have, cand.ProviderID)
	cand.ProviderID = t.ProviderID
	have[t.ProviderID] = cand
	return true, nil
}

// postPending turns a pending row into the posted row that replaced it under a
// new id (S19.24): same account, same merchant, a close date and an amount
// within tip tolerance. The row is re-keyed in place, so its suggestion,
// labels and links carry over untouched; an alias remembers the old id.
func (s *Service) postPending(ctx context.Context, tx *sql.Tx, account string, have map[string]*stored, returned map[string]bool, t provider.Txn, posted civil.Date, transacted *civil.Date) (bool, error) {
	key := normalize.MerchantKey(t.Description)
	var best *stored
	bestScore := 1 << 30
	ties := 0
	for _, x := range have {
		if !x.Pending || returned[x.ProviderID] || x.Manual {
			continue
		}
		if (x.Amount < 0) != (t.Amount < 0) {
			continue
		}
		xk := normalize.MerchantKey(x.Description)
		if key == "" || xk == "" || !(key == xk || strings.Contains(key, xk) || strings.Contains(xk, key)) {
			continue
		}
		gap := posted.DaysSince(x.Posted)
		if gap < -1 || gap > 7 {
			continue
		}
		a, b := abs(int64(t.Amount)), abs(x.Amount)
		if a < b*85/100 || a > b*16/10+1 {
			continue // a tip can raise the amount; nothing else is this close
		}
		score := gap*1000 + int(abs(a-b))
		switch {
		case score < bestScore:
			best, bestScore, ties = x, score, 1
		case score == bestScore:
			ties++
		}
	}
	if best == nil || ties > 1 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE raw_transactions SET provider_txn_id=$2, posted_on=$3, posted_instant=$4, transacted_on=coalesce($5, transacted_on), transacted_instant=coalesce($6, transacted_instant),
		amount=$7, description=$8, payee=$9, memo=$10, mcc=$11, pending=false, fingerprint=$12, last_seen_at=now() WHERE id=$1`,
		best.ID, t.ProviderID, posted.String(), nullTime(t.Posted), nullDate(transacted), nullTime(t.TransactedAt), int64(t.Amount), t.Description, t.Payee, t.Memo, t.MCC,
		importer.Fingerprint(account, posted, t.Amount, t.Description)); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO txn_id_aliases (account_id, old_id, new_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, account, best.ProviderID, t.ProviderID); err != nil {
		return false, err
	}
	if err := capLinks(ctx, tx, best.ID); err != nil {
		return false, err
	}
	delete(have, best.ProviderID)
	best.ProviderID, best.Pending = t.ProviderID, false
	have[t.ProviderID] = best
	return true, nil
}

func abs(a int64) int64 {
	if a < 0 {
		return -a
	}
	return a
}

// insert adds a new row. A row with the same fingerprint as another row of a
// different id is flagged "possible duplicate" and never merged (S11).
func (s *Service) insert(ctx context.Context, tx *sql.Tx, account string, t provider.Txn, posted civil.Date, transacted *civil.Date) (dup bool, err error) {
	fp := importer.Fingerprint(account, posted, t.Amount, t.Description)
	var other sql.NullString
	if err = tx.QueryRowContext(ctx, `SELECT id::text FROM raw_transactions WHERE account_id=$1 AND fingerprint=$2 AND retired_at IS NULL ORDER BY first_seen_at LIMIT 1`, account, fp).Scan(&other); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var dupOf any
	if other.Valid {
		dupOf, dup = other.String, true
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, posted_instant, transacted_on, transacted_instant, amount, description, payee, memo, mcc, pending, fingerprint, possible_duplicate_of)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		account, t.ProviderID, posted.String(), nullTime(t.Posted), nullDate(transacted), nullTime(t.TransactedAt), int64(t.Amount), t.Description, t.Payee, t.Memo, t.MCC, t.Pending, fp, dupOf)
	return dup, err
}

// DropExpiredPending retires pending rows older than the drop period that never
// posted, across all accounts (used when a pull cannot see them at all).
func (s *Service) DropExpiredPending(ctx context.Context, tx *sql.Tx) (int, error) {
	res, err := tx.ExecContext(ctx, `UPDATE raw_transactions SET retired_at=now(), retired_reason='never_posted'
		WHERE pending AND retired_at IS NULL AND first_seen_at < $1 AND provider_txn_id NOT LIKE 'manual:%'`, s.Now().AddDate(0, 0, -s.PendingDropDays))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
