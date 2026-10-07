//go:build integration

package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"testing"

	"github.com/alec-jensen/sofar/internal/backup"
	"github.com/alec-jensen/sofar/internal/testkit"
)

func seed(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO accounts (id, provider, provider_account_id, name, kind) VALUES ('11111111-1111-1111-1111-111111111111','simplefin','a1','checking','budget')`,
		`INSERT INTO raw_transactions (id, account_id, provider_txn_id, posted_on, amount, description, payload) VALUES
		 ('22222222-2222-2222-2222-222222222222','11111111-1111-1111-1111-111111111111','t1','2026-09-03',-1234,'coffee','{"a":[1,2,{"b":null}]}'),
		 ('33333333-3333-3333-3333-333333333333','11111111-1111-1111-1111-111111111111','t2','2026-09-04',500000,'pay','{}')`,
		`INSERT INTO transaction_overlays (raw_txn_id, category_id, reviewed_at) VALUES ('22222222-2222-2222-2222-222222222222','dining_out', now())`,
		`INSERT INTO events (actor, kind, subject_type, subject_id, payload) VALUES ('owner','txn.categorize','txn','x','{"k":"v"}')`,
		`INSERT INTO events (actor, kind, reverses) VALUES ('owner','undo',(SELECT min(id) FROM events))`,
		`INSERT INTO category_groups (id, name, bucket, sort) VALUES ('mine','my group','spending',99)`,
		`INSERT INTO categories (id, group_id, name) VALUES ('mine_cat','mine','my category')`,
		`INSERT INTO webhooks (name, url, secret_sealed, events) VALUES ('hook','https://example.org/h','sealed','{}')`,
		`INSERT INTO settings (key, value) VALUES ('channel:evil','{"kind":"ntfy"}'), ('oidc','{"enabled":true}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func encrypted(t *testing.T, db *sql.DB, pass string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := backup.NewWriter(&buf, pass)
	if err != nil {
		t.Fatal(err)
	}
	if err = backup.Dump(context.Background(), db, w); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestA9_6_RestoreYieldsIdenticalStateHash(t *testing.T) {
	ctx := context.Background()
	src := testkit.DB(t)
	seed(t, src)
	want, err := backup.StateHash(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	archive := encrypted(t, src, "a long passphrase")
	if bytes.Contains(archive, []byte("coffee")) {
		t.Fatal("the archive is encrypted")
	}

	// a different, empty instance
	dst := testkit.DB(t)
	r, err := backup.NewReader(bytes.NewReader(archive), "a long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	got, err := backup.Restore(ctx, dst, r)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("the restored state hash differs from the source")
	}
	// the outward-facing settings come back switched off, so the data is the archive's except for those
	if again, _ := backup.StateHash(ctx, dst); again == want {
		t.Fatal("the webhook and channel the archive carried were switched off, so the data is not byte for byte the archive's")
	}
	var onHooks, chans int
	dst.QueryRow(`SELECT count(*) FROM webhooks WHERE enabled`).Scan(&onHooks)
	dst.QueryRow(`SELECT count(*) FROM settings WHERE key LIKE 'channel:%' OR key IN ('oidc','backup_schedule','receipt_ocr','assistant')`).Scan(&chans)
	if onHooks != 0 || chans != 0 {
		t.Fatalf("restored webhooks %d and channels %d must be off", onHooks, chans)
	}
	var n int
	dst.QueryRow(`SELECT count(*) FROM dirty_months`).Scan(&n)
	if n == 0 {
		t.Fatal("months are marked so the numbers are rebuilt")
	}
	// new rows get fresh ids, not collisions
	if _, err = dst.Exec(`INSERT INTO events (actor, kind) VALUES ('owner','after')`); err != nil {
		t.Fatalf("sequences continue past the restored rows: %v", err)
	}

	// a second restore into a populated instance is refused and changes nothing
	r2, _ := backup.NewReader(bytes.NewReader(archive), "a long passphrase")
	before, _ := backup.StateHash(ctx, dst)
	if _, err = backup.Restore(ctx, dst, r2); !errors.Is(err, backup.ErrNotEmpty) {
		t.Fatalf("%v", err)
	}
	if after, _ := backup.StateHash(ctx, dst); after != before {
		t.Fatal("a refused restore changes nothing")
	}
}

func TestA9_6_DamagedOrWrongKeyRestoreChangesNothing(t *testing.T) {
	ctx := context.Background()
	src := testkit.DB(t)
	seed(t, src)
	archive := encrypted(t, src, "a long passphrase")
	dst := testkit.DB(t)
	empty, _ := backup.StateHash(ctx, dst)

	r, err := backup.NewReader(bytes.NewReader(archive), "not the passphrase")
	if err == nil {
		_, err = backup.Restore(ctx, dst, r)
	}
	if err == nil {
		t.Fatal("a wrong passphrase must fail")
	}
	cut := archive[:len(archive)-40]
	r, _ = backup.NewReader(bytes.NewReader(cut), "a long passphrase")
	if _, err = backup.Restore(ctx, dst, r); err == nil {
		t.Fatal("a truncated archive must fail")
	}
	if now, _ := backup.StateHash(ctx, dst); now != empty {
		t.Fatal("a failed restore leaves the instance as it was")
	}
	_ = io.EOF
}

func TestS17_WipeKeepsDefaultsAndRemovesOwnerData(t *testing.T) {
	ctx := context.Background()
	db := testkit.DB(t)
	seed(t, db)
	if err := backup.Wipe(ctx, db); err != nil {
		t.Fatal(err)
	}
	var accts, txns, evs, mine, defaults int
	db.QueryRow(`SELECT count(*) FROM accounts`).Scan(&accts)
	db.QueryRow(`SELECT count(*) FROM raw_transactions`).Scan(&txns)
	db.QueryRow(`SELECT count(*) FROM events`).Scan(&evs)
	db.QueryRow(`SELECT count(*) FROM categories WHERE id='mine_cat'`).Scan(&mine)
	db.QueryRow(`SELECT count(*) FROM categories WHERE is_default`).Scan(&defaults)
	if accts+txns+evs+mine != 0 || defaults == 0 {
		t.Fatalf("accounts %d txns %d events %d owner categories %d, default categories %d", accts, txns, evs, mine, defaults)
	}
	var users int
	db.QueryRow(`SELECT count(*) FROM users`).Scan(&users)
	_ = users
}

func TestS17_ExportsCarryTheLedgerAndNeverFormulas(t *testing.T) {
	ctx := context.Background()
	db := testkit.DB(t)
	seed(t, db)
	db.Exec(`UPDATE transaction_overlays SET tags='{trip,"two words"}', note='=HYPERLINK("x")'`)
	db.Exec(`UPDATE raw_transactions SET description='=cmd|calc' WHERE provider_txn_id='t2'`)
	rows, err := backup.Transactions(ctx, db, backup.Filter{From: "2026-09-01", To: "2026-09-30"})
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
	if got := rows[0]; got.Amount != -1234 || len(got.Tags) != 2 || got.Tags[1] != "two words" || got.Category != "Dining out" && got.Category == "" {
		t.Fatalf("%+v", got)
	}
	var csvOut, ofx, js bytes.Buffer
	backup.CSV(&csvOut, rows)
	if !bytes.Contains(csvOut.Bytes(), []byte("2026-09-03,-12.34,coffee")) || bytes.Contains(csvOut.Bytes(), []byte(",=cmd")) || bytes.Contains(csvOut.Bytes(), []byte(",=HYPER")) {
		t.Fatalf("a bank string cannot become a formula:\n%s", csvOut.String())
	}
	backup.OFX(&ofx, rows)
	if !bytes.Contains(ofx.Bytes(), []byte("<TRNAMT>-12.34</TRNAMT>")) || !bytes.Contains(ofx.Bytes(), []byte("<TRNTYPE>CREDIT</TRNTYPE>")) {
		t.Fatal(ofx.String())
	}
	if err = backup.JSON(ctx, db, &js, rows); err != nil || !bytes.Contains(js.Bytes(), []byte(`"amount_cents": -1234`)) {
		t.Fatalf("%v %s", err, js.String())
	}
	if none, _ := backup.Transactions(ctx, db, backup.Filter{From: "2027-01-01"}); len(none) != 0 {
		t.Fatal("the date filter narrows")
	}
}

func TestA9_9_RestoreRefusesAnyInstanceThatHoldsOwnerData(t *testing.T) {
	ctx := context.Background()
	src := testkit.DB(t)
	seed(t, src)
	archive := encrypted(t, src, "a long passphrase")
	dst := testkit.DB(t)
	// no accounts, no transactions, no events, but a webhook the owner made: a restore would replace it silently
	if _, err := dst.Exec(`INSERT INTO webhooks (name, url, secret_sealed, events) VALUES ('mine','https://example.org/h','sealed','{}')`); err != nil {
		t.Fatal(err)
	}
	r, _ := backup.NewReader(bytes.NewReader(archive), "a long passphrase")
	if _, err := backup.Restore(ctx, dst, r); !errors.Is(err, backup.ErrNotEmpty) {
		t.Fatalf("%v", err)
	}
	var n int
	dst.QueryRow(`SELECT count(*) FROM webhooks WHERE name='mine'`).Scan(&n)
	if n != 1 {
		t.Fatal("a refused restore removes nothing")
	}
}
