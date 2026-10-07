package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// What a backup holds is every table in the public schema except the ones named here. The excluded tables are either
// tied to this installation (the login, sessions, tokens, passkeys, the job queue, the device list), caches that are
// fetched again (fx rates), or derived from the rest (month snapshots and the dirty list), which a recompute rebuilds.
var excluded = map[string]bool{
	"users": true, "sessions": true, "recovery_codes": true, "api_tokens": true, "webhook_deliveries": true,
	"idempotency_keys": true, "jobs": true, "login_history": true, "trusted_devices": true, "passkeys": true,
	"push_subscriptions": true, "month_snapshots": true, "dirty_months": true, "fx_rates": true,
	"goose_db_version": true, "grove_state": true, "audit_log": true, "assistant_audit": true, "data_version": true,
}

// derived tables are emptied on restore and wipe so nothing stale survives, and rebuilt by a recompute.
var derived = []string{"month_snapshots", "dirty_months"}

// keepOnWipe tables hold the app's own starting content, not the owner's data.
var keepOnWipe = map[string]bool{"categories": true, "category_groups": true, "cancel_guides": true, "settings": true}

const batchRows = 400

// ErrNotEmpty means a restore was asked of an instance that already holds data. Restore never merges and never
// overwrites: the owner wipes first, deliberately.
var ErrNotEmpty = errors.New("backup: this instance already has data, so a restore is refused. wipe it first if that is what you want")

type header struct {
	Format  int       `json:"format"`
	Schema  int64     `json:"schema"`
	Created time.Time `json:"created"`
	Tables  []string  `json:"tables"`
}

type chunk struct {
	T    string          `json:"t,omitempty"`
	Rows json.RawMessage `json:"rows,omitempty"`
	Hash string          `json:"hash,omitempty"`
}

type column struct{ name, identity string }

// Tables lists the dumped tables in an order a restore can insert them (parents before children).
func Tables(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND table_type='BASE TABLE' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	var all []string
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		if !excluded[n] {
			all = append(all, n)
		}
	}
	rows.Close()
	set := map[string]bool{}
	for _, n := range all {
		set[n] = true
	}
	edges, err := q.QueryContext(ctx, `SELECT c.conrelid::regclass::text, c.confrelid::regclass::text FROM pg_constraint c JOIN pg_namespace n ON n.oid=c.connamespace WHERE c.contype='f' AND n.nspname='public'`)
	if err != nil {
		return nil, err
	}
	defer edges.Close()
	deps := map[string][]string{}
	for edges.Next() {
		var child, parent string
		if err = edges.Scan(&child, &parent); err != nil {
			return nil, err
		}
		child, parent = strings.Trim(child, `"`), strings.Trim(parent, `"`)
		if set[child] && excluded[parent] {
			return nil, fmt.Errorf("backup: table %s refers to %s, which is not backed up", child, parent)
		}
		if set[child] && set[parent] && child != parent {
			deps[child] = append(deps[child], parent)
		}
	}
	var out []string
	done := map[string]bool{}
	for len(out) < len(all) {
		progressed := false
		for _, n := range all {
			if done[n] {
				continue
			}
			ready := true
			for _, p := range deps[n] {
				if !done[p] {
					ready = false
					break
				}
			}
			if ready {
				done[n] = true
				out = append(out, n)
				progressed = true
			}
		}
		if !progressed {
			return nil, errors.New("backup: the tables refer to each other in a cycle")
		}
	}
	return out, nil
}

func columnsOf(ctx context.Context, tx *sql.Tx, table string) ([]column, error) {
	rows, err := tx.QueryContext(ctx, `SELECT column_name, coalesce(identity_generation,'') FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND is_generated='NEVER' ORDER BY ordinal_position`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []column
	for rows.Next() {
		var c column
		if err = rows.Scan(&c.name, &c.identity); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// StateHash is a fingerprint of everything a backup holds. It is computed inside the database, so two instances with
// the same data have the same hash whatever order the rows were written in.
func StateHash(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	tables, err := Tables(ctx, q)
	if err != nil {
		return "", err
	}
	sort.Strings(tables)
	h := sha256.New()
	for _, t := range tables {
		var d string
		err = q.QueryRowContext(ctx, `SELECT encode(sha256(convert_to(coalesce(string_agg(r, E'\n' ORDER BY r),''),'UTF8')),'hex') FROM (SELECT to_jsonb(x)::text AS r FROM `+quote(t)+` x) s`).Scan(&d)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s=%s\n", t, d)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Dump writes one consistent snapshot of the data as lines of JSON.
func Dump(ctx context.Context, db *sql.DB, w io.Writer) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tables, err := Tables(ctx, tx)
	if err != nil {
		return err
	}
	var schema int64
	tx.QueryRowContext(ctx, `SELECT coalesce(max(version_id),0) FROM goose_db_version WHERE is_applied`).Scan(&schema)
	enc := json.NewEncoder(w)
	if err = enc.Encode(map[string]any{"header": header{Format: 1, Schema: schema, Created: time.Now().UTC(), Tables: tables}}); err != nil {
		return err
	}
	for _, t := range tables {
		rows, err := tx.QueryContext(ctx, `SELECT to_jsonb(x)::text FROM `+quote(t)+` x`)
		if err != nil {
			return fmt.Errorf("backup: reading %s: %w", t, err)
		}
		var batch []json.RawMessage
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			b, _ := json.Marshal(batch)
			batch = batch[:0]
			return enc.Encode(chunk{T: t, Rows: b})
		}
		for rows.Next() {
			var s string
			if err = rows.Scan(&s); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, json.RawMessage(s))
			if len(batch) >= batchRows {
				if err = flush(); err != nil {
					rows.Close()
					return err
				}
			}
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		if err = flush(); err != nil {
			return err
		}
	}
	hash, err := StateHash(ctx, tx)
	if err != nil {
		return err
	}
	return enc.Encode(chunk{Hash: hash})
}

// isEmpty is true when nothing the owner entered exists: every dumped table is empty except the app's own starting
// content. A restore replaces whole tables, so it must not run where it would silently remove rules, goals or webhooks.
func isEmpty(ctx context.Context, tx *sql.Tx, tables []string) (bool, error) {
	for _, t := range tables {
		if keepOnWipe[t] {
			continue
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+quote(t)).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 {
			return false, nil
		}
	}
	return true, nil
}

// quiet turns off everything in a restored archive that sends data somewhere or lets someone in. The archive's content
// is restored as it was, but a backup that was tampered with, or restored by mistake, must not start talking to a new
// address or open a new way to sign in on its own: the owner turns each of these on again on purpose.
func quiet(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{
		`UPDATE webhooks SET enabled=false`,
		`DELETE FROM settings WHERE key LIKE 'channel:%' OR key IN ('oidc','backup_schedule','receipt_ocr','assistant')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// QuietedAfterRestore names what a restore leaves switched off, for the owner to turn back on if it is theirs.
var QuietedAfterRestore = []string{"webhooks", "alert channels", "single sign-on", "scheduled backup", "receipt reader", "assistant"}

// clear empties the given tables plus every excluded table that refers to one of them, in one statement.
func clear(ctx context.Context, tx *sql.Tx, tables []string) error {
	set := map[string]bool{}
	for _, t := range tables {
		set[t] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.conrelid::regclass::text, c.confrelid::regclass::text FROM pg_constraint c JOIN pg_namespace n ON n.oid=c.connamespace WHERE c.contype='f' AND n.nspname='public'`)
	if err != nil {
		return err
	}
	var extra []string
	for rows.Next() {
		var child, parent string
		rows.Scan(&child, &parent)
		child, parent = strings.Trim(child, `"`), strings.Trim(parent, `"`)
		if set[parent] && !set[child] {
			extra = append(extra, child)
		}
	}
	rows.Close()
	for _, d := range derived {
		extra = append(extra, d)
	}
	var names []string
	for _, t := range append(append([]string{}, tables...), extra...) {
		if !contains(names, t) {
			names = append(names, quote(t))
		}
	}
	if len(names) == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `TRUNCATE `+strings.Join(names, ", "))
	return err
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == quote(s) || x == s {
			return true
		}
	}
	return false
}

// Restore reads a dump into an empty instance, inside one transaction, and checks the result against the hash the
// dump carries. If anything differs, nothing is kept.
func Restore(ctx context.Context, db *sql.DB, r io.Reader) (string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	tables, err := Tables(ctx, tx)
	if err != nil {
		return "", err
	}
	empty, err := isEmpty(ctx, tx, tables)
	if err != nil {
		return "", err
	}
	if !empty {
		return "", ErrNotEmpty
	}
	sc := bufio.NewReaderSize(r, 1<<20)
	line, err := sc.ReadBytes('\n')
	if err != nil {
		return "", errors.New("backup: the backup is empty or damaged")
	}
	var hd struct {
		Header header `json:"header"`
	}
	if err = json.Unmarshal(line, &hd); err != nil || hd.Header.Format != 1 {
		return "", errors.New("backup: that backup is in a format this version does not read")
	}
	var schema int64
	tx.QueryRowContext(ctx, `SELECT coalesce(max(version_id),0) FROM goose_db_version WHERE is_applied`).Scan(&schema)
	if hd.Header.Schema != schema {
		return "", fmt.Errorf("backup: this backup was made at schema %d and this instance is at %d. restore it into the same version, then upgrade", hd.Header.Schema, schema)
	}
	known := map[string]bool{}
	for _, t := range tables {
		known[t] = true
	}
	for _, t := range hd.Header.Tables {
		if !known[t] {
			return "", fmt.Errorf("backup: the backup has a table (%s) this version does not know", t)
		}
	}
	if err = clear(ctx, tx, tables); err != nil {
		return "", err
	}
	cols := map[string][]column{}
	var want string
	for {
		line, err = sc.ReadBytes('\n')
		if len(line) > 0 {
			var c chunk
			if jerr := json.Unmarshal(line, &c); jerr != nil {
				return "", errors.New("backup: the backup is damaged")
			}
			if c.Hash != "" {
				want = c.Hash
			} else {
				if !known[c.T] {
					return "", fmt.Errorf("backup: the backup has a table (%s) this version does not know", c.T)
				}
				cs, ok := cols[c.T]
				if !ok {
					if cs, err = columnsOf(ctx, tx, c.T); err != nil {
						return "", err
					}
					cols[c.T] = cs
				}
				if err = insertRows(ctx, tx, c.T, cs, c.Rows); err != nil {
					return "", fmt.Errorf("backup: restoring %s: %w", c.T, err)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if want == "" {
		return "", errors.New("backup: the backup has no closing hash, so it is incomplete")
	}
	if err = resetSequences(ctx, tx, tables); err != nil {
		return "", err
	}
	got, err := StateHash(ctx, tx)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", errors.New("backup: the restored data does not match the backup's fingerprint, so nothing was kept")
	}
	if err = quiet(ctx, tx); err != nil {
		return "", err
	}
	// every month is marked so the numbers are rebuilt from the restored data
	if _, err = tx.ExecContext(ctx, `INSERT INTO dirty_months (month, reason)
		SELECT DISTINCT date_trunc('month', d)::date, 'restore' FROM (SELECT posted_on AS d FROM raw_transactions) s ON CONFLICT DO NOTHING`); err != nil {
		return "", err
	}
	return got, tx.Commit()
}

func insertRows(ctx context.Context, tx *sql.Tx, table string, cs []column, rows json.RawMessage) error {
	names := make([]string, len(cs))
	override := ""
	for i, c := range cs {
		names[i] = quote(c.name)
		if c.identity == "ALWAYS" {
			override = " OVERRIDING SYSTEM VALUE"
		}
	}
	l := strings.Join(names, ", ")
	_, err := tx.ExecContext(ctx, `INSERT INTO `+quote(table)+` (`+l+`)`+override+` SELECT `+l+` FROM jsonb_populate_recordset(NULL::`+quote(table)+`, $1::jsonb)`, string(rows))
	return err
}

func resetSequences(ctx context.Context, tx *sql.Tx, tables []string) error {
	for _, t := range tables {
		rows, err := tx.QueryContext(ctx, `SELECT column_name, pg_get_serial_sequence(quote_ident(table_name), column_name) FROM information_schema.columns WHERE table_schema='public' AND table_name=$1`, t)
		if err != nil {
			return err
		}
		type seq struct{ col, name string }
		var seqs []seq
		for rows.Next() {
			var c string
			var s sql.NullString
			rows.Scan(&c, &s)
			if s.Valid {
				seqs = append(seqs, seq{c, s.String})
			}
		}
		rows.Close()
		for _, s := range seqs {
			if _, err = tx.ExecContext(ctx, `SELECT setval($1, coalesce((SELECT max(`+quote(s.col)+`) FROM `+quote(t)+`),0)+1, false)`, s.name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Wipe removes everything the owner has put in: all dumped tables except the app's starting content, then any
// category the owner added. The login, sessions and settings of the installation stay.
func Wipe(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tables, err := Tables(ctx, tx)
	if err != nil {
		return err
	}
	var gone []string
	for _, t := range tables {
		if !keepOnWipe[t] {
			gone = append(gone, t)
		}
	}
	if err = clear(ctx, tx, gone); err != nil {
		return err
	}
	for _, q := range []string{`UPDATE categories SET soft_target=NULL`, `DELETE FROM categories WHERE NOT is_default`, `UPDATE category_groups SET soft_target=NULL`, `DELETE FROM category_groups WHERE NOT is_default`} {
		if _, err = tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return tx.Commit()
}
