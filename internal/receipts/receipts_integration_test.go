//go:build integration

package receipts_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/receipts"
	"github.com/alec-jensen/sofar/internal/rules"
	"github.com/alec-jensen/sofar/internal/testkit"
)

type env struct {
	t    *testing.T
	db   *sql.DB
	svc  *receipts.Service
	cat  *categorize.Service
	led  *ledger.Service
	acct string
}

var jpeg = func(tag string) []byte { return append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, []byte(tag)...) }

func setup(t *testing.T) *env {
	db := testkit.DB(t)
	reg := events.NewRegistry()
	led := ledger.New(db, reg)
	cat := categorize.New(db, led, reg)
	e := &env{t: t, db: db, led: led, cat: cat, acct: testkit.Account(t, db, "checking")}
	e.svc = receipts.New(db, led, cat, time.UTC)
	e.svc.Now = func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }
	return e
}

func (e *env) add(date string, cents int64, desc string) string {
	return testkit.RawTxn(e.t, e.db, e.acct, testkit.Raw{PostedOn: date, Amount: cents, Description: desc})
}

func (e *env) tx(fn func(tx *sql.Tx)) {
	e.t.Helper()
	tx, err := e.db.Begin()
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback()
	fn(tx)
	if err = tx.Commit(); err != nil {
		e.t.Fatal(err)
	}
}

func TestS19_6_UploadValidatesDedupesAndNeverTrustsTheName(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.svc.Upload(ctx, "evil.jpg", []byte("<script>alert(1)</script>")); err == nil {
		t.Fatal("a file is judged by its bytes")
	}
	if _, err := e.svc.Upload(ctx, "x.jpg", nil); err == nil {
		t.Fatal("empty")
	}
	a, err := e.svc.Upload(ctx, `C:\fakepath\..\..\receipt 1.jpg`, jpeg("a"))
	if err != nil || a.Mime != "image/jpeg" || a.Filename != "receipt 1.jpg" || a.MatchState != "unmatched" {
		t.Fatalf("%+v %v", a, err)
	}
	b, _ := e.svc.Upload(ctx, "again.jpg", jpeg("a"))
	if b.ID != a.ID {
		t.Fatal("the same file is the same receipt")
	}
	r, data, err := e.svc.File(ctx, a.ID)
	if err != nil || len(data) != len(jpeg("a")) || r.ID != a.ID {
		t.Fatal("the file comes back")
	}
}

func TestS19_6_ReceiptAutoMatch(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	want := e.add("2026-10-04", -4287, "TARGET #1234 MINNEAPOLIS")
	e.add("2026-10-04", -4287, "SHELL OIL 5512") // same amount and date, different place: never a candidate
	r, _ := e.svc.Upload(ctx, "t.jpg", jpeg("t"))
	r, err := e.svc.Update(ctx, r.ID, receipts.Entry{Merchant: "Target", Date: "2026-10-03", Total: 4287})
	if err != nil || r.MatchState != "suggested" || r.Suggested == nil || *r.Suggested != want {
		t.Fatalf("amount, date and merchant together make a suggestion, never a link: %+v %v", r, err)
	}
	if r.TxnID != nil {
		t.Fatal("a suggestion is not attached")
	}
	// the reported-bug rule applied to receipts: amount and date without a merchant say nothing
	r2, _ := e.svc.Upload(ctx, "u.jpg", jpeg("u"))
	r2, _ = e.svc.Update(ctx, r2.ID, receipts.Entry{Merchant: "", Date: "2026-10-04", Total: 4287})
	if r2.MatchState != "unmatched" {
		t.Fatalf("%+v", r2)
	}
	// two candidates a day apart that both fit the merchant: too close to call, so no suggestion
	e.add("2026-10-05", -999, "CORNER CAFE")
	e.add("2026-10-06", -999, "CORNER CAFE")
	r3, _ := e.svc.Upload(ctx, "v.jpg", jpeg("v"))
	r3, _ = e.svc.Update(ctx, r3.ID, receipts.Entry{Merchant: "Corner Cafe", Date: "2026-10-05", Total: 999})
	if r3.MatchState != "unmatched" {
		t.Fatalf("a day apart is a guess, and guesses are not suggested: %+v", r3)
	}
	cs, _ := e.svc.Candidates(ctx, r3.ID)
	if len(cs) != 2 {
		t.Fatalf("but both are offered to choose from: %+v", cs)
	}
	e.add("2026-10-05", -777, "DINER")
	e.add("2026-10-09", -777, "DINER")
	r4, _ := e.svc.Upload(ctx, "w.jpg", jpeg("w"))
	r4, _ = e.svc.Update(ctx, r4.ID, receipts.Entry{Merchant: "Diner", Date: "2026-10-05", Total: 777})
	if r4.MatchState != "suggested" {
		t.Fatalf("four days apart, the closer one is clearly the one: %+v", r4)
	}
	c, err := e.svc.Confirm(ctx, r.ID, want)
	if err != nil || c.MatchState != "confirmed" || c.TxnID == nil || *c.TxnID != want {
		t.Fatalf("%+v %v", c, err)
	}
	list, _ := e.svc.ForTxn(ctx, want)
	if len(list) != 1 {
		t.Fatal("it is attached to its transaction")
	}
	d, _ := e.svc.Detach(ctx, r.ID)
	if d.TxnID != nil {
		t.Fatal("detached")
	}
}

func TestS19_6_ReceiptProposesAndAppliesSplitAndLearnsItems(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.add("2026-10-04", -10800, "TARGET #1234")
	r, _ := e.svc.Upload(ctx, "t.jpg", jpeg("t2"))
	r, _ = e.svc.Update(ctx, r.ID, receipts.Entry{Merchant: "Target", Date: "2026-10-04", Total: 10800, Items: []receipts.Item{
		{Description: "Bananas 3 lb", Amount: 400}, {Description: "Whole milk", Amount: 500}, {Description: "Laundry detergent", Amount: 1500}, {Description: "Light bulbs", Amount: 8400}}})
	if _, err := e.svc.Propose(ctx, r.ID); err == nil {
		t.Fatal("propose needs the transaction attached first")
	}
	e.svc.Confirm(ctx, r.ID, id)
	// a rule says milk and bananas are groceries; nothing says what a light bulb is
	groc := "groceries"
	e.tx(func(tx *sql.Tx) {
		for _, w := range []string{"banana", "milk"} {
			if _, err := e.cat.Rules.Create(ctx, tx, rules.Rule{Name: w, Layer: rules.LayerUser, Conditions: rules.Condition{Field: "description", Op: "contains", Value: w}, Actions: rules.Actions{Category: &groc}, Enabled: true}, ""); err != nil {
				t.Fatal(err)
			}
		}
	})
	p, err := e.svc.Propose(ctx, r.ID)
	if err != nil || p.Missing != 2 || len(p.Parts) != 0 {
		t.Fatalf("two lines have no category yet, so no split is proposed: %+v %v", p, err)
	}
	if p.Items[0].Category != "groceries" || p.Items[1].Category != "groceries" || p.Extra != 0 {
		t.Fatalf("%+v", p)
	}
	// the owner decides the other two
	items := p.Items
	items[2].Category, items[3].Category = "home_household", "home_household"
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.Apply(ctx, tx, events.ActorUser, r.ID, items); err != nil {
			t.Fatal(err)
		}
	})
	got, _ := e.led.Get(ctx, id)
	if len(got.Splits) != 2 || got.Splits[0].CategoryID != "groceries" || int64(got.Splits[0].Amount) != -900 || int64(got.Splits[1].Amount) != -9900 {
		t.Fatalf("%+v", got.Splits)
	}
	// next time the detergent is remembered, because the owner said so
	id2 := e.add("2026-10-11", -2100, "TARGET #1234")
	r2, _ := e.svc.Upload(ctx, "t3.jpg", jpeg("t3"))
	r2, _ = e.svc.Update(ctx, r2.ID, receipts.Entry{Merchant: "Target", Date: "2026-10-11", Total: 2100, Items: []receipts.Item{{Description: "Laundry detergent 64oz", Amount: 1500}, {Description: "Whole milk", Amount: 500}}})
	e.svc.Confirm(ctx, r2.ID, id2)
	p2, _ := e.svc.Propose(ctx, r2.ID)
	if p2.Missing != 0 || len(p2.Parts) != 2 || p2.Extra != 100 {
		t.Fatalf("%+v", p2)
	}
	var sum int64
	for _, pt := range p2.Parts {
		sum += pt.Amount
	}
	if sum != -2100 {
		t.Fatalf("the parts add up to the whole transaction, tax included: %d", sum)
	}
	// one category for everything is not a split
	one := []receipts.Item{{Description: "a", Amount: 100, Category: "groceries"}, {Description: "b", Amount: 100, Category: "groceries"}}
	e.tx(func(tx *sql.Tx) {
		if _, err := e.svc.Apply(ctx, tx, events.ActorUser, r2.ID, one); err == nil {
			t.Fatal("nothing to split")
		}
	})
}

func TestS19_6_RetentionPurgesFilesKeepsDetails(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.add("2026-01-04", -500, "CAFE")
	old, _ := e.svc.Upload(ctx, "old.jpg", jpeg("old"))
	old, _ = e.svc.Update(ctx, old.ID, receipts.Entry{Merchant: "Cafe", Date: "2026-01-04", Total: 500})
	e.svc.Confirm(ctx, old.ID, id)
	waiting, _ := e.svc.Upload(ctx, "w.jpg", jpeg("waiting"))
	e.db.Exec(`UPDATE receipts SET uploaded_at = '2024-01-01'`)
	n, err := e.svc.Purge(ctx, 730)
	if err != nil || n != 1 {
		t.Fatalf("only the confirmed old one: %d %v", n, err)
	}
	if _, _, err := e.svc.File(ctx, old.ID); err == nil {
		t.Fatal("the file is gone")
	}
	if g, _ := e.svc.Get(ctx, old.ID); g.FilePurged == nil || g.Merchant != "Cafe" || *g.Total != 500 {
		t.Fatalf("what was read from it stays: %+v", g)
	}
	if _, _, err := e.svc.File(ctx, waiting.ID); err != nil {
		t.Fatal("an unmatched receipt is kept")
	}
	if n, _ = e.svc.Purge(ctx, 0); n != 0 {
		t.Fatal("zero keeps everything")
	}
	if e.svc.RetentionDays(ctx) != receipts.DefaultRetentionDays || e.svc.SetRetentionDays(ctx, -1) == nil || e.svc.SetRetentionDays(ctx, 365) != nil || e.svc.RetentionDays(ctx) != 365 {
		t.Fatal("retention setting")
	}
}

func TestS19_6_OptionalOCRSidecar(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	var gotType string
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotType = r.Header.Get("Content-Type")
		json.NewEncoder(w).Encode(map[string]any{"merchant": "Trader Joes", "date": "2026-10-04", "total_cents": 2350, "items": []map[string]any{{"description": "Bananas", "amount_cents": 200}, {"description": "bad", "amount_cents": -5}}})
	}))
	defer srv.Close()
	// without a reader nothing is ever called
	r0, _ := e.svc.Upload(ctx, "n.jpg", jpeg("none"))
	if r0.Source != "manual" || calls != 0 {
		t.Fatal("no reader, no network")
	}
	if err := e.svc.SetOCR(ctx, "ftp://nope", true); err == nil {
		t.Fatal("http or https only")
	}
	e.svc.SetOCR(ctx, srv.URL, true)
	id := e.add("2026-10-04", -2350, "TRADER JOE S #55")
	r, err := e.svc.Upload(ctx, "tj.jpg", jpeg("tj"))
	if err != nil || r.Source != "ocr" || r.Merchant != "Trader Joes" || r.Total == nil || *r.Total != 2350 || len(r.Items) != 1 || gotType != "image/jpeg" {
		t.Fatalf("%+v %v", r, err)
	}
	if r.MatchState != "suggested" || r.Suggested == nil || *r.Suggested != id {
		t.Fatalf("reading it also finds its transaction: %+v", r)
	}
	// a private address is refused unless the owner allowed it
	e.svc.SetOCR(ctx, srv.URL, false)
	r2, _ := e.svc.Upload(ctx, "tj2.jpg", jpeg("tj2"))
	if r2.OCRError == "" || r2.Source != "manual" || strings.Contains(r2.OCRError, srv.URL) {
		t.Fatalf("a failing reader leaves the receipt for typing in, and does not echo the address: %+v", r2)
	}
}

func TestS19_19_ReceiptFilesSealedAtRestWhenAskedAndPlainOnesStillRead(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	box, _ := crypt.New(make([]byte, 32))
	plain, err := e.svc.Upload(ctx, "plain.jpg", jpeg("plain-file"))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Box, e.svc.EncryptFiles = box, true
	sealed, err := e.svc.Upload(ctx, "sealed.jpg", jpeg("secret-receipt-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	e.db.QueryRow(`SELECT data FROM receipt_files WHERE receipt_id=$1`, sealed.ID).Scan(&stored)
	if bytes.Contains(stored, []byte("secret-receipt-bytes")) || !crypt.IsSealedFile(stored) {
		t.Fatal("the stored file is sealed")
	}
	if _, got, err := e.svc.File(ctx, sealed.ID); err != nil || !bytes.Equal(got, jpeg("secret-receipt-bytes")) {
		t.Fatalf("%v", err)
	}
	if _, got, err := e.svc.File(ctx, plain.ID); err != nil || !bytes.Equal(got, jpeg("plain-file")) {
		t.Fatalf("a file stored before the option was on still reads: %v", err)
	}
	// without the key a sealed file is an error, never garbage
	e.svc.Box = nil
	if _, _, err := e.svc.File(ctx, sealed.ID); err == nil {
		t.Fatal("no key, no file")
	}
	other, _ := crypt.New(bytes.Repeat([]byte{1}, 32))
	e.svc.Box = other
	if _, _, err := e.svc.File(ctx, sealed.ID); err == nil {
		t.Fatal("the wrong key does not open it")
	}
}
