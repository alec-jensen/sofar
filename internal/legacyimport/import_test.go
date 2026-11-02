//go:build integration

package legacyimport_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/categories"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/legacyimport"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/rules"
	"github.com/alec-jensen/sofar/internal/store"
	"github.com/alec-jensen/sofar/internal/testkit"
)

func fixture(t *testing.T) (*sql.DB, *legacyimport.Importer) {
	t.Helper()
	db, _ := testkit.Empty(t)
	ctx := context.Background()
	schema, err := os.ReadFile("../store/testdata/legacy_schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	subs := []string{"housing", "utilities", "phone", "insurance", "loans", "subscriptions", "fitness", "education", "groceries", "dining", "coffee", "gas", "transport",
		"shopping", "home", "entertainment", "health", "personal-care", "travel", "gifts", "fees", "pets", "savings-account", "investing"}
	for _, s := range subs {
		g := "spending"
		if _, err = db.ExecContext(ctx, `INSERT INTO subcategories (id, name, group_id) VALUES ($1,$1,$2) ON CONFLICT DO NOTHING`, s, g); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO users (id, username, password_hash, totp_secret, totp_last_step) VALUES (1,'alec','$2a$hash','TOTPSECRET',7)`,
		`INSERT INTO simplefin (id, access_url, bridge_url) VALUES (1,'v1:ENCRYPTEDCIPHERTEXT','https://bridge')`,
		`INSERT INTO accounts (id, connection_id, external_id, institution_name, account_type, account_subtype, display_name, mask, nickname) VALUES
		  ('sf-a','c1','ext-a','Credit Union','depository','checking','Checking','1111','daily'),
		  ('sf-b','c1','ext-b','Credit Union','depository','savings','Savings','2222',NULL),
		  ('sf-c','c1','ext-c','Brokerage','investment','','Individual (3333)','3333',NULL),
		  ('sf-d','c1','ext-d','Bank','credit','','Visa','4444',NULL),
		  ('cash','','','Cash','depository','checking','Cash','',NULL)`,
		`INSERT INTO push_subscriptions (endpoint, user_id, keys) VALUES ('https://push/e1', 1, '{"p256dh":"x","auth":"y"}')`,
		`INSERT INTO transactions (id, account_id, date, amount, raw_merchant, clean_merchant, category_id, subcategory_id, review_status, direction, income_stream, bank_pending, note, ignored, ignore_reason, description, manual) VALUES
		 ('sf-a:t1','sf-a','2026-09-02',4500,'KROGER 441','Kroger','spending','groceries','confirmed','out',NULL,false,'weekly shop',false,'','Withdrawal KROGER 441',false),
		 ('sf-a:t2','sf-a','2026-09-03',2240,'MCDONALDS','McDonalds','spending','dining','confirmed','out',NULL,false,'',false,'','',false),
		 ('sf-a:t3','sf-a','2026-09-04',1500,'COFFEE','Coffee','spending','coffee','pending','out',NULL,true,'',false,'','',false),
		 ('sf-a:t4','sf-a','2026-09-01',400000,'ACME','Acme','spending',NULL,'confirmed','in','salary',false,'',false,'','',false),
		 ('sf-a:t5','sf-a','2026-09-05',50000,'TRANSFER','Transfer','spending',NULL,'confirmed','out',NULL,false,'',true,'transfer','',false),
		 ('sf-a:t6','sf-a','2026-09-06',99900,'CARD PMT','Card','spending',NULL,'confirmed','out',NULL,false,'',true,'card payment','',false),
		 ('sf-a:t7','sf-a','2026-09-07',1200,'WEIRD','Weird','spending',NULL,'confirmed','out',NULL,false,'',true,'duplicate','',false),
		 ('sf-b:t8','sf-b','2026-09-08',105,'DIVIDEND','Dividend','spending',NULL,'confirmed','in','other',false,'',false,'','',false),
		 ('sf-a:t9','sf-a','2026-09-09',3200,'PETCO','Petco','spending','pets','confirmed','out',NULL,false,'',false,'','',false),
		 ('sf-a:t10','sf-a','2026-09-10',6000,'COSTCO','Costco','spending','groceries','confirmed','out',NULL,false,'',false,'','',false),
		 ('sf-a:t11','sf-a','2026-09-11',1100,'VENMO DAD','Dad','spending',NULL,'confirmed','in','other',false,'',false,'','',false),
		 ('11111111-1111-1111-1111-111111111111','cash','2026-09-12',2500,'moved to savings','moved','savings',NULL,'confirmed','out',NULL,false,'',false,'','',true),
		 ('sf-a:t12','sf-a','2026-09-13',8000,'MYSTERY','Mystery','expenses',NULL,'pending','out',NULL,false,'',false,'','',false)`,
		`INSERT INTO transaction_splits (transaction_id, category_id, subcategory_id, amount) VALUES ('sf-a:t10','spending','groceries',4000),('sf-a:t10','spending','home',2000)`,
		`INSERT INTO reimbursement_links (id, expense_transaction_id, reimbursement_transaction_id, amount_netted) VALUES ('rl1','sf-a:t2','sf-a:t11',1100)`,
		`INSERT INTO rules (merchant_pattern, category_id, subcategory_id, enabled) VALUES ('kroger','spending','groceries',true),('petco','spending','pets',false),('x','expenses',NULL,true)`,
		`INSERT INTO ignore_rules (merchant_pattern) VALUES ('internal move')`,
		`INSERT INTO recurring_groups (id, merchant_pattern, expected_amount, amount_tolerance_pct, cadence, type, occurrence_threshold_at_creation, category_id, confirmed, next_date, dismissed) VALUES
		 ('r1','netflix',1599,10,'monthly','bill',3,'expenses',true,'2026-10-14',false),
		 ('r2','acme',400000,5,'biweekly','income',3,NULL,true,'2026-10-02',false),
		 ('r3','gym',3000,10,'monthly','bill',3,'expenses',false,'2026-10-05',true),
		 ('r4','guess',100,10,'weekly','bill',3,'expenses',false,'2026-10-05',false)`,
		`UPDATE savings_goals SET target_amount=500000, target_monthly_contribution=20000`,
	} {
		if _, err = db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err = store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	cats := categories.New(db, led, reg)
	rec := recurring.New(db, reg, led, time.UTC)
	rec.Now = func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }
	im := &legacyimport.Importer{DB: db, Ledger: led, Cats: cats, Rules: &rules.Store{DB: db}, Links: links.New(db, reg), Recurring: rec,
		Budget: budgetcfg.New(db, reg, cats, time.UTC), Now: func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) }}
	im.Budget.Now = im.Now
	return db, im
}

func snapshot(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tbl := range []string{"accounts", "raw_transactions", "events", "label_events", "rules", "links", "recurring_items", "users", "push_subscriptions", "connections", "legacy_import_map", "transaction_overlays", "txn_splits", "categories"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM public.` + tbl).Scan(&n); err != nil {
			t.Fatalf("%s: %v", tbl, err)
		}
		out[tbl] = n
	}
	return out
}

func TestLegacyImport_DryRunWritesNothing(t *testing.T) {
	db, im := fixture(t)
	before := snapshot(t, db)
	rep, err := im.DryRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Counts["transactions"] != 13 || rep.Counts["accounts"] != 5 {
		t.Fatalf("the report counts what apply would do: %+v", rep.Counts)
	}
	after := snapshot(t, db)
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("a dry run wrote to %s: %d -> %d", k, v, after[k])
		}
	}
	if s := rep.String(); !strings.Contains(s, "account kinds") || strings.Contains(s, "KROGER") || strings.Contains(s, "ENCRYPTED") {
		t.Fatalf("the report has counts, never bank text or secrets:\n%s", s)
	}
}

func TestLegacyImport_ApplyIsIdempotent(t *testing.T) {
	db, im := fixture(t)
	ctx := context.Background()
	if _, err := im.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	first := snapshot(t, db)
	rep, err := im.Apply(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second := snapshot(t, db)
	for k, v := range first {
		if second[k] != v {
			t.Fatalf("a second apply changed %s: %d -> %d", k, v, second[k])
		}
	}
	if rep.Counts["transactions"] != 0 || rep.Counts["accounts"] != 0 {
		t.Fatalf("%+v", rep.Counts)
	}
	var legacyTx int
	db.QueryRow(`SELECT count(*) FROM legacy.transactions`).Scan(&legacyTx)
	if legacyTx != 13 {
		t.Fatal("the legacy tables are untouched")
	}
}

func TestLegacyImport_CategoryMappingCoversEveryLegacyCategory(t *testing.T) {
	db, im := fixture(t)
	if _, err := im.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	for sub, id := range legacyimport.MapSub() {
		if sub == "pets" {
			continue
		}
		var n int
		db.QueryRow(`SELECT count(*) FROM categories WHERE id=$1`, id).Scan(&n)
		if n != 1 {
			t.Errorf("legacy %q maps to %q, which is not a category", sub, id)
		}
	}
	for _, id := range []string{"salary", "self_employment", "interest", "gift_other", "transfer", "credit_card_payment", "excluded", "other_bills", "other_spending", "general_savings"} {
		var n int
		db.QueryRow(`SELECT count(*) FROM categories WHERE id=$1`, id).Scan(&n)
		if n != 1 {
			t.Errorf("%q is not a category", id)
		}
	}
	cat := func(legacyID string) string {
		var c string
		db.QueryRow(`SELECT coalesce(o.category_id,'') FROM transaction_overlays o JOIN legacy_import_map m ON m.new_id=o.raw_txn_id::text AND m.kind='txn' WHERE m.legacy_id=$1`, legacyID).Scan(&c)
		return c
	}
	for legacyID, want := range map[string]string{
		"sf-a:t1": "groceries", "sf-a:t2": "dining_out", "sf-a:t4": "salary", "sf-a:t5": "transfer", "sf-a:t6": "credit_card_payment",
		"sf-a:t7": "excluded", "sf-b:t8": "interest", "sf-a:t11": "gift_other", "11111111-1111-1111-1111-111111111111": "general_savings", "sf-a:t12": "other_bills",
	} {
		if got := cat(legacyID); got != want {
			t.Errorf("%s -> %q want %q", legacyID, got, want)
		}
	}
	if got := cat("sf-a:t9"); got == "" || got == "shopping" {
		t.Errorf("pets is a custom category: %q", got)
	}
	var hidden int
	db.QueryRow(`SELECT count(*) FROM transaction_overlays WHERE hidden`).Scan(&hidden)
	if hidden != 1 {
		t.Fatalf("only the unexplained ignore is hidden: %d", hidden)
	}
}

func TestLegacyImport_ReviewedRowsBecomeUserLabels(t *testing.T) {
	db, im := fixture(t)
	if _, err := im.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	var reviewed, pendingRows, labels int
	db.QueryRow(`SELECT count(*) FROM transaction_overlays WHERE reviewed_at IS NOT NULL`).Scan(&reviewed)
	db.QueryRow(`SELECT count(*) FROM transaction_overlays o JOIN raw_transactions r ON r.id=o.raw_txn_id WHERE o.reviewed_at IS NULL`).Scan(&pendingRows)
	db.QueryRow(`SELECT count(*) FROM label_events WHERE label_source='legacy-import' AND weight=1 AND session_id='legacy-import'`).Scan(&labels)
	if reviewed != 11 || labels == 0 || labels > reviewed {
		t.Fatalf("confirmed rows are reviewed and become labels: reviewed %d labels %d", reviewed, labels)
	}
	var unreviewedCats int
	db.QueryRow(`SELECT count(*) FROM raw_transactions r LEFT JOIN transaction_overlays o ON o.raw_txn_id=r.id WHERE o.reviewed_at IS NULL`).Scan(&unreviewedCats)
	if unreviewedCats != 2 {
		t.Fatalf("the two pending legacy rows stay in the review queue: %d", unreviewedCats)
	}
	var actors int
	db.QueryRow(`SELECT count(*) FROM events WHERE actor <> 'legacy-import' AND kind LIKE 'overlay.%'`).Scan(&actors)
	if actors != 0 {
		t.Fatal("every imported decision is attributed to the import")
	}
}

func TestLegacyImport_AccessURLCopiedNotDecrypted(t *testing.T) {
	db, im := fixture(t)
	if _, err := im.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	db.QueryRow(`SELECT access_sealed FROM connections`).Scan(&sealed)
	if string(sealed) != "v1:ENCRYPTEDCIPHERTEXT" {
		t.Fatalf("the ciphertext is copied as-is: %q", sealed)
	}
	var provider, conn, pid string
	db.QueryRow(`SELECT provider, connection_id, provider_account_id FROM accounts WHERE name='Checking'`).Scan(&provider, &conn, &pid)
	var connID string
	db.QueryRow(`SELECT id FROM connections`).Scan(&connID)
	if provider != "simplefin" || conn != connID || pid != "ext-a" {
		t.Fatalf("accounts hang off the connection by their SimpleFIN id: %s %s %s", provider, conn, pid)
	}
}

func TestLegacyImport_AccountsKindsUsersAndEverythingElse(t *testing.T) {
	db, im := fixture(t)
	rep, err := im.Apply(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	rs, _ := db.Query(`SELECT name, kind FROM accounts`)
	for rs.Next() {
		var n, k string
		rs.Scan(&n, &k)
		kinds[n] = k
	}
	rs.Close()
	if kinds["Checking"] != "budget" || kinds["Savings"] != "tracked" || kinds["Individual (3333)"] != "balance_only" || kinds["Visa"] != "budget" {
		t.Fatalf("%v", kinds)
	}
	var nick string
	db.QueryRow(`SELECT display_name_override FROM accounts WHERE name='Checking'`).Scan(&nick)
	var user, totp string
	db.QueryRow(`SELECT username, totp_secret FROM users`).Scan(&user, &totp)
	var push int
	db.QueryRow(`SELECT count(*) FROM push_subscriptions`).Scan(&push)
	if nick != "daily" || user != "alec" || totp != "TOTPSECRET" || push != 1 {
		t.Fatal("nickname, credentials and push subscriptions carry over")
	}
	var sess int
	db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sess)
	if sess != 0 {
		t.Fatal("sessions do not carry over")
	}
	var splits, links2, rl, ign int
	db.QueryRow(`SELECT count(*) FROM txn_splits`).Scan(&splits)
	db.QueryRow(`SELECT count(*) FROM links WHERE state='confirmed' AND created_by='user' AND amount=1100`).Scan(&links2)
	db.QueryRow(`SELECT count(*) FROM rules WHERE layer='user' AND provenance='legacy-import'`).Scan(&rl)
	db.QueryRow(`SELECT count(*) FROM rules WHERE actions->>'hide'='true'`).Scan(&ign)
	if splits != 2 || links2 != 1 || rl < 3 || ign != 1 {
		t.Fatalf("splits %d links %d rules %d ignore rules %d; skipped %v", splits, links2, rl, ign, rep.Skipped)
	}
	var items, dismissed, goals int
	db.QueryRow(`SELECT count(*) FROM recurring_items WHERE deleted_at IS NULL`).Scan(&items)
	db.QueryRow(`SELECT count(*) FROM recurring_suppressions`).Scan(&dismissed)
	db.QueryRow(`SELECT count(*) FROM goals`).Scan(&goals)
	if items != 2 || dismissed != 1 || goals != 1 || rep.Counts["recurring_candidates_dropped"] != 1 {
		t.Fatalf("items %d dismissed %d goals %d %+v", items, dismissed, goals, rep.Counts)
	}
	var manual int
	db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE provider_txn_id LIKE 'manual:%'`).Scan(&manual)
	var pid string
	db.QueryRow(`SELECT provider_txn_id FROM raw_transactions WHERE description='Withdrawal KROGER 441'`).Scan(&pid)
	if manual != 1 || pid != "t1" {
		t.Fatalf("the provider id is the part after the first colon; manual rows are manual: %q %d", pid, manual)
	}
}

func TestLegacyImport_NoLegacySchemaIsAnError(t *testing.T) {
	db, _ := testkit.Empty(t)
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	im := &legacyimport.Importer{DB: db}
	if _, err := im.DryRun(context.Background()); err != legacyimport.ErrNoLegacy {
		t.Fatalf("%v", err)
	}
}

// The owner may connect SimpleFIN in the new app before running the importer. The legacy accounts are the same bank
// accounts under the same provider ids, so they must be matched to the accounts the sync already made (and the
// legacy access URL left alone): the old transactions then join the existing rows by bank id instead of arriving
// under a second set of accounts that would double every balance and sync twice.
func TestLegacyImport_ReusesAccountsTheLiveSyncAlreadyCreated(t *testing.T) {
	db, im := fixture(t)
	ctx := context.Background()
	var conn string
	if err := db.QueryRowContext(ctx, `INSERT INTO connections (access_sealed, budget_key, bridge_host) VALUES ('\x00','live','bridge.example') RETURNING id`).Scan(&conn); err != nil {
		t.Fatal(err)
	}
	var liveA string
	if err := db.QueryRowContext(ctx, `INSERT INTO accounts (provider, connection_id, provider_account_id, name, institution, kind, subtype) VALUES ('simplefin',$1,'ext-a','Checking (1111)','Credit Union','budget','checking') RETURNING id`, conn).Scan(&liveA); err != nil {
		t.Fatal(err)
	}
	// the same purchase the sync pulled, under the bank's id
	if _, err := db.ExecContext(ctx, `INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, payee, fingerprint) VALUES ($1,'t1','2026-09-02',-4500,'Withdrawal KROGER 441','KROGER','fp')`, liveA); err != nil {
		t.Fatal(err)
	}
	if _, err := im.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	var accts, conns, withExt int
	db.QueryRow(`SELECT count(*) FROM accounts WHERE provider='simplefin' AND provider_account_id='ext-a'`).Scan(&withExt)
	db.QueryRow(`SELECT count(*) FROM accounts`).Scan(&accts)
	db.QueryRow(`SELECT count(*) FROM connections`).Scan(&conns)
	if withExt != 1 {
		t.Fatalf("the legacy checking account was imported again next to the synced one: %d accounts with that bank id", withExt)
	}
	if conns != 1 {
		t.Fatalf("the legacy access URL was imported as a second connection next to the live one: %d connections", conns)
	}
	var rows int
	db.QueryRow(`SELECT count(*) FROM raw_transactions WHERE provider_txn_id='t1'`).Scan(&rows)
	if rows != 1 {
		t.Fatalf("the purchase exists once: %d rows", rows)
	}
	var cat string
	db.QueryRow(`SELECT coalesce(o.category_id,'') FROM raw_transactions r LEFT JOIN transaction_overlays o ON o.raw_txn_id=r.id WHERE r.provider_txn_id='t1'`).Scan(&cat)
	if cat != "groceries" {
		t.Fatalf("the legacy label lands on the synced row: %q", cat)
	}
	_ = accts
}
