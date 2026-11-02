package legacyimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/categories"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/importer"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/manual"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/normalize"
	"github.com/alec-jensen/sofar/internal/recurrence"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/rules"
)

// ErrNoLegacy means there is no legacy schema to import from.
var ErrNoLegacy = errors.New("legacyimport: no legacy data found")

// Importer holds the services the import writes through.
type Importer struct {
	DB        *sql.DB
	Ledger    *ledger.Service
	Cats      *categories.Service
	Rules     *rules.Store
	Links     *links.Service
	Recurring *recurring.Service
	Budget    *budgetcfg.Service
	Now       func() time.Time
}

// Report is what a dry run or an apply did.
type Report struct {
	Counts   map[string]int
	Accounts []string // the proposed kind per account, for the owner to confirm
	Mapping  map[string]int
	Skipped  []string
	Notes    []string
}

func (r *Report) count(k string) { r.Counts[k]++ }
func (r *Report) skip(f string, a ...any) {
	r.Skipped = append(r.Skipped, fmt.Sprintf(f, a...))
}

// String renders the report for the terminal. It holds counts and ids, never bank text.
func (r Report) String() string {
	var b strings.Builder
	keys := make([]string, 0, len(r.Counts))
	for k := range r.Counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%-28s %d\n", k, r.Counts[k])
	}
	b.WriteString("\naccount kinds (confirm these in onboarding):\n")
	for _, a := range r.Accounts {
		b.WriteString("  " + a + "\n")
	}
	b.WriteString("\ncategory mapping (new id: transactions):\n")
	mk := make([]string, 0, len(r.Mapping))
	for k := range r.Mapping {
		mk = append(mk, k)
	}
	sort.Strings(mk)
	for _, k := range mk {
		fmt.Fprintf(&b, "  %-24s %d\n", k, r.Mapping[k])
	}
	if len(r.Skipped) > 0 {
		b.WriteString("\nskipped:\n")
		for _, s := range r.Skipped {
			b.WriteString("  " + s + "\n")
		}
	}
	for _, n := range r.Notes {
		b.WriteString("\nnote: " + n + "\n")
	}
	return b.String()
}

// DryRun does everything apply does inside a transaction that is rolled back.
func (im *Importer) DryRun(ctx context.Context) (Report, error) { return im.run(ctx, false) }

// Apply runs the import in one transaction. A second apply changes nothing.
func (im *Importer) Apply(ctx context.Context) (Report, error) { return im.run(ctx, true) }

func (im *Importer) run(ctx context.Context, commit bool) (Report, error) {
	rep := Report{Counts: map[string]int{}, Mapping: map[string]int{}}
	var has bool
	if err := im.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema='legacy' AND table_name='transactions')`).Scan(&has); err != nil || !has {
		return rep, ErrNoLegacy
	}
	tx, err := im.DB.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(731894)`); err != nil {
		return rep, err
	}
	x := &run{im: im, tx: tx, ctx: ctx, rep: &rep, actor: events.ActorLegacyImport, accounts: map[string]string{}, txns: map[string]string{}}
	steps := []func() error{x.users, x.connection, x.accountsStep, x.pets, x.transactions, x.linksStep, x.rulesStep, x.recurringStep, x.goals, x.settings}
	for _, s := range steps {
		if err = s(); err != nil {
			return rep, err
		}
	}
	if commit {
		return rep, tx.Commit()
	}
	return rep, nil
}

type run struct {
	im       *Importer
	tx       *sql.Tx
	ctx      context.Context
	rep      *Report
	actor    events.Actor
	accounts map[string]string // legacy account id -> new id
	txns     map[string]string // legacy txn id -> new id
	conn     string
	sub      map[string]string // subcategory map for this run (pets is added)
}

// mapped returns the new id recorded for a legacy row, if it was imported before.
func (x *run) mapped(kind, id string) (string, bool) {
	var n string
	err := x.tx.QueryRowContext(x.ctx, `SELECT new_id FROM legacy_import_map WHERE kind=$1 AND legacy_id=$2`, kind, id).Scan(&n)
	return n, err == nil
}

func (x *run) remember(kind, id, newID string) error {
	_, err := x.tx.ExecContext(x.ctx, `INSERT INTO legacy_import_map (kind, legacy_id, new_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, kind, id, newID)
	return err
}

func (x *run) users() error {
	res, err := x.tx.ExecContext(x.ctx, `INSERT INTO users (id, username, password_hash, totp_secret, totp_last_step)
		SELECT id, username, password_hash, totp_secret, totp_last_step FROM legacy.users ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	x.rep.Counts["users"] += int(n)
	res, err = x.tx.ExecContext(x.ctx, `INSERT INTO push_subscriptions (endpoint, user_id, keys, created_at)
		SELECT endpoint, user_id, keys, created_at FROM legacy.push_subscriptions WHERE EXISTS (SELECT 1 FROM users u WHERE u.id = user_id) ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	n, _ = res.RowsAffected()
	x.rep.Counts["push_subscriptions"] += int(n)
	return nil
}

// connection copies the encrypted access URL as-is: it is never decrypted here.
func (x *run) connection() error {
	var access sql.NullString
	err := x.tx.QueryRowContext(x.ctx, `SELECT access_url FROM legacy.simplefin WHERE id=1`).Scan(&access)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !access.Valid) {
		x.rep.Notes = append(x.rep.Notes, "there is no SimpleFIN connection to carry over; claim a setup token in the app")
		return nil
	}
	if err != nil {
		return err
	}
	if id, ok := x.mapped("connection", "1"); ok {
		x.conn = id
		return nil
	}
	// A SimpleFIN connection made in the new app is the live one. The legacy access URL is the same bank link
	// under an older claim; importing it too would sync every account twice.
	var live string
	if err = x.tx.QueryRowContext(x.ctx, `SELECT id FROM connections WHERE bridge_host <> 'imported' ORDER BY created_at LIMIT 1`).Scan(&live); err == nil {
		x.conn = live
		x.rep.Notes = append(x.rep.Notes, "a SimpleFIN connection already exists in the new app, so the legacy access URL was not imported; legacy accounts join the accounts it already synced")
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	h := sha256.Sum256([]byte(access.String))
	err = x.tx.QueryRowContext(x.ctx, `INSERT INTO connections (access_sealed, budget_key, bridge_host) VALUES ($1,$2,'imported') RETURNING id`,
		[]byte(access.String), hex.EncodeToString(h[:16])).Scan(&x.conn)
	if err != nil {
		return err
	}
	x.rep.count("connections")
	return x.remember("connection", "1", x.conn)
}

func kindOf(accType, subtype string, excluded bool) string {
	switch {
	case excluded:
		return "tracked"
	case accType == "investment":
		return "balance_only"
	case accType == "credit":
		return "budget"
	case subtype == "savings":
		return "tracked"
	}
	return "budget"
}

func subtypeOf(accType, subtype string) string {
	switch {
	case accType == "investment":
		return "investment"
	case accType == "credit":
		return "credit_card"
	case subtype == "savings":
		return "savings"
	}
	return "checking"
}

func (x *run) accountsStep() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT id, connection_id, external_id, institution_name, account_type, account_subtype, display_name, mask, nickname, excluded_from_safe, removed FROM legacy.accounts ORDER BY id`)
	if err != nil {
		return err
	}
	type acc struct {
		id, conn, ext, inst, typ, sub, name, mask string
		nick                                      sql.NullString
		excl, removed                             bool
	}
	var all []acc
	for rs.Next() {
		var a acc
		if err = rs.Scan(&a.id, &a.conn, &a.ext, &a.inst, &a.typ, &a.sub, &a.name, &a.mask, &a.nick, &a.excl, &a.removed); err != nil {
			rs.Close()
			return err
		}
		all = append(all, a)
	}
	rs.Close()
	for _, a := range all {
		kind := kindOf(a.typ, a.sub, a.excl)
		x.rep.Accounts = append(x.rep.Accounts, fmt.Sprintf("%s (%s %s): %s", a.id, a.typ, a.sub, kind))
		if id, ok := x.mapped("account", a.id); ok {
			x.accounts[a.id] = id
			continue
		}
		provider, pid, conn := "manual", a.id, ""
		if a.ext != "" && x.conn != "" {
			provider, pid, conn = "simplefin", a.ext, x.conn
			// the sync may already have created this bank account: reuse it, never make a second one
			var have string
			if err := x.tx.QueryRowContext(x.ctx, `SELECT id FROM accounts WHERE provider='simplefin' AND provider_account_id=$1 ORDER BY created_at LIMIT 1`, a.ext).Scan(&have); err == nil {
				x.accounts[a.id] = have
				x.rep.Notes = append(x.rep.Notes, fmt.Sprintf("account %s already exists from the live sync and was reused", a.id))
				if err = x.remember("account", a.id, have); err != nil {
					return err
				}
				continue
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var nick any
		if a.nick.Valid && a.nick.String != "" {
			nick = a.nick.String
		}
		var id string
		err := x.tx.QueryRowContext(x.ctx, `INSERT INTO accounts (provider, connection_id, provider_account_id, name, display_name_override, institution, mask, kind, subtype, active)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`, provider, conn, pid, a.name, nick, a.inst, a.mask, kind, subtypeOf(a.typ, a.sub), !a.removed).Scan(&id)
		if err != nil {
			return fmt.Errorf("account %s: %w", a.id, err)
		}
		x.accounts[a.id] = id
		x.rep.count("accounts")
		if err = x.remember("account", a.id, id); err != nil {
			return err
		}
	}
	return nil
}

// pets is the one custom category the legacy app had that the defaults do not.
func (x *run) pets() error {
	x.sub = map[string]string{}
	for k, v := range MapSub() {
		x.sub[k] = v
	}
	if id, ok := x.mapped("category", "pets"); ok {
		x.sub["pets"] = id
		return nil
	}
	var n int
	x.tx.QueryRowContext(x.ctx, `SELECT count(*) FROM legacy.transactions WHERE subcategory_id='pets'`).Scan(&n)
	if n == 0 {
		return nil
	}
	c, err := x.im.Cats.CreateCategory(x.ctx, x.tx, x.actor, "sp_shopping_home", "pets")
	if err != nil {
		return err
	}
	x.sub["pets"] = c.ID
	x.rep.count("custom_categories")
	return x.remember("category", "pets", c.ID)
}

func (x *run) category(direction, group, sub, stream, merchant string, ignored bool, reason string) Mapped {
	m := Category(direction, group, sub, stream, merchant, ignored, reason)
	if direction == "out" && !ignored && sub == "pets" {
		m.Category = x.sub["pets"]
	}
	return m
}

func (x *run) transactions() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT id, account_id, date, amount, raw_merchant, clean_merchant, coalesce(category_id,''), coalesce(subcategory_id,''), review_status, direction,
		coalesce(income_stream,''), bank_pending, note, ignored, ignore_reason, manual, description FROM legacy.transactions ORDER BY date, id`)
	if err != nil {
		return err
	}
	type tr struct {
		id, acct, raw, clean, group, sub, status, dir, stream, note, reason, desc string
		date                                                                      time.Time
		amount                                                                    int64
		pending, ignored, manual                                                  bool
	}
	var all []tr
	for rs.Next() {
		var t tr
		if err = rs.Scan(&t.id, &t.acct, &t.date, &t.amount, &t.raw, &t.clean, &t.group, &t.sub, &t.status, &t.dir, &t.stream, &t.pending, &t.note, &t.ignored, &t.reason, &t.manual, &t.desc); err != nil {
			rs.Close()
			return err
		}
		all = append(all, t)
	}
	rs.Close()
	for _, t := range all {
		acct, ok := x.accounts[t.acct]
		if !ok {
			x.rep.skip("transaction %s: its account %s was not imported", t.id, t.acct)
			continue
		}
		m := x.category(t.dir, t.group, t.sub, t.stream, t.clean, t.ignored, t.reason)
		if m.Category != "" {
			x.rep.Mapping[m.Category]++
		} else if t.status == "confirmed" {
			x.rep.skip("transaction %s: confirmed but no category maps from group %q sub %q; imported uncategorized", t.id, t.group, t.sub)
		}
		if id, ok := x.mapped("txn", t.id); ok {
			x.txns[t.id] = id
			continue
		}
		pid := t.id
		if i := strings.Index(t.id, ":"); i >= 0 {
			pid = t.id[i+1:]
		}
		if t.manual {
			pid = manual.IDPrefix + t.id
		}
		amount := t.amount
		if t.dir == "out" {
			amount = -amount
		}
		desc := t.desc
		if desc == "" {
			desc = t.raw
		}
		d := civil.DateOf(t.date)
		fp := importer.Fingerprint(acct, d, money.Cents(amount), desc)
		var id string
		err := x.tx.QueryRowContext(x.ctx, `INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, payee, pending, payload, fingerprint)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9)
			ON CONFLICT (account_id, provider_txn_id) DO UPDATE SET last_seen_at=raw_transactions.last_seen_at RETURNING id`,
			acct, pid, d.String(), amount, desc, t.raw, t.pending, `{"imported_from":"legacy"}`, fp).Scan(&id)
		if err != nil {
			return fmt.Errorf("transaction %s: %w", t.id, err)
		}
		x.txns[t.id] = id
		x.rep.count("transactions")
		if err = x.remember("txn", t.id, id); err != nil {
			return err
		}
		if err = x.overlay(id, acct, t.id, t.status, t.note, m, desc, amount); err != nil {
			return err
		}
	}
	return x.splits()
}

func (x *run) overlay(id, acct, legacyID, status, note string, m Mapped, desc string, amount int64) error {
	apply := func(kind string, payload any, key string) error {
		_, err := x.im.Ledger.Apply(x.ctx, x.tx, x.actor, id, kind, payload, "legacy:"+key+":"+legacyID)
		return err
	}
	if m.Category != "" {
		c := m.Category
		if err := apply(ledger.KindSetCategory, ledger.SetCategory{TxnID: id, CategoryID: &c}, "cat"); err != nil {
			return fmt.Errorf("category %s on %s: %w", c, legacyID, err)
		}
	}
	if note != "" {
		if err := apply(ledger.KindSetNote, ledger.SetNote{TxnID: id, Note: note}, "note"); err != nil {
			return err
		}
	}
	if m.Hidden {
		if err := apply(ledger.KindHide, ledger.Hide{TxnID: id, Reason: "legacy ignored"}, "hide"); err != nil {
			return err
		}
		x.rep.count("hidden")
	}
	if status == "confirmed" {
		if err := apply(ledger.KindSetReviewed, ledger.SetReviewed{TxnID: id, Reviewed: true}, "rev"); err != nil {
			return err
		}
		x.rep.count("reviews")
		if m.Category != "" && !m.Hidden {
			// a real user decision, so it may train the engine; the weight is the quick-confirm weight
			_, err := x.tx.ExecContext(x.ctx, `INSERT INTO label_events (txn_id, source, final, scope, weight, session_id, merchant_key, amount, account_id, label_source)
				VALUES ($1,'none',$2,'merchant',1,'legacy-import',$3,$4,$5,'legacy-import')`, id, m.Category, normalize.MerchantKey(desc), abs(amount), acct)
			if err != nil {
				return err
			}
			x.rep.count("labels")
		}
	}
	return nil
}

func abs(a int64) int64 {
	if a < 0 {
		return -a
	}
	return a
}

func (x *run) splits() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT s.transaction_id, coalesce(s.subcategory_id,''), s.category_id, s.amount, t.direction, t.amount FROM legacy.transaction_splits s JOIN legacy.transactions t ON t.id=s.transaction_id ORDER BY s.transaction_id, s.seq`)
	if err != nil {
		return err
	}
	type part struct {
		sub, group string
		amount     int64
	}
	by := map[string][]part{}
	total := map[string]int64{}
	var order []string
	for rs.Next() {
		var tid, sub, group, dir string
		var a, ta int64
		if err = rs.Scan(&tid, &sub, &group, &a, &dir, &ta); err != nil {
			rs.Close()
			return err
		}
		if _, ok := by[tid]; !ok {
			order = append(order, tid)
		}
		sign := int64(1)
		if dir == "out" {
			sign = -1
		}
		by[tid] = append(by[tid], part{sub, group, sign * a})
		total[tid] = sign * ta
	}
	rs.Close()
	for _, tid := range order {
		id, ok := x.txns[tid]
		if !ok {
			continue
		}
		var sum int64
		var parts []ledger.SplitPart
		for _, p := range by[tid] {
			c := x.category("out", p.group, p.sub, "", "", false, "").Category
			if c == "" {
				c = "other_spending"
			}
			sum += p.amount
			parts = append(parts, ledger.SplitPart{Amount: p.amount, CategoryID: c})
		}
		if len(parts) < 2 || sum != total[tid] {
			x.rep.skip("split on %s: parts do not add up to the transaction; left unsplit", tid)
			continue
		}
		if _, err = x.im.Ledger.Apply(x.ctx, x.tx, x.actor, id, ledger.KindSplit, ledger.Split{TxnID: id, Parts: parts}, "legacy:split:"+tid); err != nil {
			return err
		}
		x.rep.count("splits")
	}
	return nil
}

func (x *run) linksStep() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT id, expense_transaction_id, reimbursement_transaction_id, amount_netted FROM legacy.reimbursement_links ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	type lk struct {
		id, exp, pay string
		amt          int64
	}
	var all []lk
	for rs.Next() {
		var l lk
		if err = rs.Scan(&l.id, &l.exp, &l.pay, &l.amt); err != nil {
			rs.Close()
			return err
		}
		all = append(all, l)
	}
	rs.Close()
	for _, l := range all {
		if _, ok := x.mapped("link", l.id); ok {
			continue
		}
		e, p := x.txns[l.exp], x.txns[l.pay]
		if e == "" || p == "" {
			x.rep.skip("reimbursement link %s: one side was not imported", l.id)
			continue
		}
		made, err := x.im.Links.Create(x.ctx, x.tx, x.actor, links.Params{PaymentID: p, ExpenseID: e, Amount: l.amt, State: links.Confirmed, CreatedBy: links.ByUser, Override: true})
		if err != nil {
			x.rep.skip("reimbursement link %s: %v", l.id, err)
			continue
		}
		x.rep.count("links")
		if err = x.remember("link", l.id, fmt.Sprint(made.ID)); err != nil {
			return err
		}
	}
	return nil
}

func (x *run) addRule(kind, pattern string, act rules.Actions, enabled bool) error {
	if _, ok := x.mapped(kind, pattern); ok {
		return nil
	}
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" {
		return nil
	}
	r, err := x.im.Rules.Create(x.ctx, x.tx, rules.Rule{Name: p, Layer: rules.LayerUser, Stage: rules.StageDefault, Conditions: rules.Condition{Op: "contains", Field: "merchant", Value: p},
		Actions: act, Enabled: enabled, Provenance: "legacy-import"}, "")
	if err != nil {
		x.rep.skip("rule %q: %v", pattern, err)
		return nil
	}
	x.rep.count(kind)
	return x.remember(kind, pattern, r.ID)
}

func (x *run) rulesStep() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT merchant_pattern, category_id, coalesce(subcategory_id,''), enabled FROM legacy.rules ORDER BY merchant_pattern`)
	if err != nil {
		return err
	}
	type rl struct {
		p, g, s string
		en      bool
	}
	var rls []rl
	for rs.Next() {
		var r rl
		rs.Scan(&r.p, &r.g, &r.s, &r.en)
		rls = append(rls, r)
	}
	rs.Close()
	for _, r := range rls {
		c := x.category("out", r.g, r.s, "", "", false, "").Category
		if c == "" {
			x.rep.skip("rule %q: no category maps from group %q sub %q", r.p, r.g, r.s)
			continue
		}
		if err = x.addRule("rule", r.p, rules.Actions{Category: &c}, r.en); err != nil {
			return err
		}
	}
	is, err := x.tx.QueryContext(x.ctx, `SELECT merchant_pattern FROM legacy.ignore_rules ORDER BY 1`)
	if err != nil {
		return err
	}
	var ig []string
	for is.Next() {
		var p string
		is.Scan(&p)
		ig = append(ig, p)
	}
	is.Close()
	yes := true
	for _, p := range ig {
		if err = x.addRule("ignore_rule", p, rules.Actions{Hide: &yes}, true); err != nil {
			return err
		}
	}
	return nil
}

func (x *run) recurringStep() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT id, merchant_pattern, expected_amount, amount_tolerance_pct, cadence, type, coalesce(category_id,''), confirmed, next_date, dismissed FROM legacy.recurring_groups ORDER BY id`)
	if err != nil {
		return err
	}
	type rg struct {
		id, pat, cad, typ, cat string
		amt                    int64
		tol                    float64
		conf, dismissed        bool
		next                   time.Time
	}
	var all []rg
	for rs.Next() {
		var g rg
		if err = rs.Scan(&g.id, &g.pat, &g.amt, &g.tol, &g.cad, &g.typ, &g.cat, &g.conf, &g.next, &g.dismissed); err != nil {
			rs.Close()
			return err
		}
		all = append(all, g)
	}
	rs.Close()
	for _, g := range all {
		if _, ok := x.mapped("recurring", g.id); ok {
			continue
		}
		dir := "out"
		if g.typ == "income" {
			dir = "in"
		}
		key := normalize.MerchantKey(g.pat)
		switch {
		case g.dismissed:
			if _, err := x.im.Recurring.Dismiss(x.ctx, x.tx, x.actor, key, dir); err != nil {
				x.rep.skip("dismissed recurring %q: %v", g.pat, err)
			} else {
				x.rep.count("recurring_dismissed")
			}
		case !g.conf:
			x.rep.count("recurring_candidates_dropped")
		default:
			next := civil.DateOf(g.next)
			var sch recurrence.Schedule
			switch g.cad {
			case "weekly":
				sch = recurrence.Schedule{Kind: recurrence.KindInterval, IntervalDays: 7, Anchor: next}
			case "biweekly":
				sch = recurrence.Schedule{Kind: recurrence.KindInterval, IntervalDays: 14, Anchor: next}
			case "annual":
				sch = recurrence.Schedule{Kind: recurrence.KindCalendar, Calendar: recurrence.CalendarRule{Kind: recurrence.Monthly, Day: next.D, EveryMonths: 12}, Anchor: next}
			default:
				sch = recurrence.Schedule{Kind: recurrence.KindCalendar, Calendar: recurrence.CalendarRule{Kind: recurrence.Monthly, Day: next.D}, Anchor: next}
			}
			kind, cat := recurrence.ItemBill, x.category("out", g.cat, "", "", "", false, "").Category
			if g.typ == "income" {
				kind, cat = recurrence.ItemIncome, "salary"
			}
			if cat == "" {
				cat = "other_bills"
			}
			item, err := x.im.Recurring.Create(x.ctx, x.tx, x.actor, recurring.Params{Kind: kind, Name: g.pat, Key: key, CategoryID: cat, Amount: money.Cents(g.amt), ToleranceBP: int(g.tol * 100), Schedule: sch, ActiveFrom: next.AddDays(-400)})
			if err != nil {
				x.rep.skip("recurring %q: %v", g.pat, err)
				continue
			}
			x.rep.count("recurring")
			if err = x.remember("recurring", g.id, item.ID); err != nil {
				return err
			}
			continue
		}
		if err = x.remember("recurring", g.id, "handled"); err != nil {
			return err
		}
	}
	return nil
}

func (x *run) goals() error {
	rs, err := x.tx.QueryContext(x.ctx, `SELECT id, name, coalesce(target_amount,0), target_monthly_contribution FROM legacy.savings_goals WHERE is_active`)
	if err != nil {
		return err
	}
	type g struct {
		id, name      string
		target, month int64
	}
	var all []g
	for rs.Next() {
		var v g
		rs.Scan(&v.id, &v.name, &v.target, &v.month)
		all = append(all, v)
	}
	rs.Close()
	for _, v := range all {
		if _, ok := x.mapped("goal", v.id); ok {
			continue
		}
		if v.target <= 0 {
			x.rep.skip("goal %q has no target amount", v.name)
			continue
		}
		p := budgetcfg.GoalParams{Name: v.name, Target: money.Cents(v.target), Monthly: money.Cents(v.month), Priority: 1}
		if v.month == 0 {
			d := civil.DateOf(x.im.Now()).Month().AddMonths(24)
			p.TargetDate = &d
			x.rep.Notes = append(x.rep.Notes, fmt.Sprintf("goal %q had no monthly amount: a target date 24 months out was chosen, change it in settings", v.name))
		}
		goal, err := x.im.Budget.CreateGoal(x.ctx, x.tx, x.actor, p)
		if err != nil {
			x.rep.skip("goal %q: %v", v.name, err)
			continue
		}
		x.rep.count("goals")
		if err = x.remember("goal", v.id, goal.ID); err != nil {
			return err
		}
	}
	if len(all) > 0 {
		x.rep.Notes = append(x.rep.Notes, "the legacy app kept no saved figure for the goal, so its balance starts at 0; add an opening balance if some is already saved")
	}
	return nil
}

func (x *run) settings() error {
	var v sql.NullString
	if err := x.tx.QueryRowContext(x.ctx, `SELECT value FROM legacy.settings WHERE key='recurring_occurrence_threshold'`).Scan(&v); err == nil && v.Valid {
		if _, err = x.tx.ExecContext(x.ctx, `INSERT INTO settings (key, value) VALUES ('recurring_occurrence_threshold', to_jsonb($1::int)) ON CONFLICT DO NOTHING`, v.String); err != nil {
			return err
		}
		x.rep.count("settings")
	}
	return nil
}
