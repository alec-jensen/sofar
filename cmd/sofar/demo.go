package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"github.com/alec-jensen/sofar/internal/api"
	"github.com/alec-jensen/sofar/internal/auth"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/config"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/sim"
	"github.com/alec-jensen/sofar/internal/store"
)

// demoCmd is `sofar demo`: one simulated year in a throwaway database, served read-only, so the app can be looked at
// and tried without real data (M12.5, A-009). The database is made next to the one in DATABASE_URL and dropped on exit.
// Nothing in it can be changed through the app, and it never touches the real data.
func demoCmd(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8090", "where to serve the demo (use this exact address in the browser)")
	static := fs.String("static", "", "the built web app (default: web/dist, or dist)")
	seed := fs.Int64("seed", 7, "which simulated life")
	if err := fs.Parse(args); err != nil {
		return err
	}
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		return errors.New("DATABASE_URL is needed: the demo makes a throwaway database next to it")
	}
	if *static == "" {
		*static = "dist"
		if _, err := os.Stat("web/dist/index.html"); err == nil {
			*static = "web/dist"
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	name := "sofar_demo_" + randHex(4)
	admin, err := store.Open(ctx, base)
	if err != nil {
		return err
	}
	defer admin.Close()
	if _, err = admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		return fmt.Errorf("could not make the demo database: %w", err)
	}
	defer func() {
		admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	}()
	u, err := url.Parse(base)
	if err != nil {
		return err
	}
	u.Path = "/" + name
	db, err := store.Open(ctx, u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	if err = store.Migrate(ctx, db); err != nil {
		return err
	}

	key := make([]byte, 32)
	rand.Read(key)
	box, err := crypt.New(key)
	if err != nil {
		return err
	}
	setupKey := randHex(16)
	password := randHex(8)
	cfg := config.Config{Origin: "http://" + *addr, Bind: *addr, HomeTZ: time.Local, HomeTZName: time.Local.String(), StaticDir: *static, LogLevel: "warn", EncryptionKey: key, SetupKey: setupKey}
	deps := api.WithDomain(api.Deps{Cfg: cfg, DB: db, Auth: auth.New(db, box, setupKey), Box: box, Log: zerolog.Nop(),
		Ready: func(ctx context.Context) error { return db.PingContext(ctx) }})
	if _, err = deps.Auth.Setup(ctx, "demo", password, setupKey, auth.Meta{}); err != nil {
		return err
	}
	n, err := seedDemo(ctx, db, *seed)
	if err != nil {
		return err
	}
	if _, err = deps.Recompute.RecomputeAll(ctx); err != nil {
		return err
	}

	h := readOnly(api.New(deps))
	srv := &http.Server{Addr: *addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		srv.Shutdown(c)
	}()
	fmt.Printf("sofar demo: %d simulated transactions, read-only, in a throwaway database.\n", n)
	fmt.Printf("open http://%s and sign in as demo with the password %s\n", *addr, password)
	fmt.Println("stop it with ctrl+c; the demo database is removed when it stops.")
	if err = srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// readOnly lets everything be looked at and nothing be changed. Signing in and out are the only writes allowed.
func readOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.URL.Path != "/api/v1/auth/login" && r.URL.Path != "/api/v1/auth/logout" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "demo_readonly", "message": "this is a demo, so nothing can be changed."}})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// seedDemo writes one simulated year ending today: most of it reviewed, the last couple of weeks waiting in the queue.
func seedDemo(ctx context.Context, db *sql.DB, seed int64) (int, error) {
	now := time.Now()
	cfg := sim.DefaultConfig(seed)
	cfg.Months = 12
	cfg.Start = civil.DateOf(now).Month().AddMonths(-11).First()
	life := sim.Generate(cfg)
	var acct string
	if err := db.QueryRowContext(ctx, `INSERT INTO accounts (provider, provider_account_id, name, kind) VALUES ('demo','demo-checking','checking','budget') RETURNING id`).Scan(&acct); err != nil {
		return 0, err
	}
	cats := map[string]bool{}
	rs, err := db.QueryContext(ctx, `SELECT id FROM categories`)
	if err != nil {
		return 0, err
	}
	for rs.Next() {
		var id string
		rs.Scan(&id)
		cats[id] = true
	}
	rs.Close()
	today := civil.DateOf(now)
	type row struct {
		PID      string `json:"pid"`
		Posted   string `json:"posted"`
		Desc     string `json:"d"`
		Payee    string `json:"payee"`
		Category string `json:"category"`
		Amount   int64  `json:"amount"`
		Reviewed bool   `json:"reviewed"`
	}
	var rows []row
	for _, t := range life.Txns {
		if t.DuplicateOf != "" || t.Raw.Pending || t.Raw.Posted.After(today) {
			continue
		}
		cat := t.Truth.Category
		if !cats[cat] {
			cat = ""
		}
		rows = append(rows, row{t.Raw.ID, t.Raw.Posted.String(), t.Raw.Description, t.Raw.Payee, cat, int64(t.Raw.Amount), today.DaysSince(t.Raw.Posted) > 14})
	}
	for i := 0; i < len(rows); i += 2000 {
		end := min(i+2000, len(rows))
		raw, _ := json.Marshal(rows[i:end])
		if _, err = db.ExecContext(ctx, `INSERT INTO raw_transactions (account_id, provider_txn_id, posted_on, amount, description, payee, fingerprint)
			SELECT $2::uuid, pid, posted::date, amount, d, payee, md5(pid) FROM jsonb_to_recordset($1::jsonb) AS x(pid text, posted text, amount bigint, d text, payee text)`, string(raw), acct); err != nil {
			return 0, err
		}
		if _, err = db.ExecContext(ctx, `INSERT INTO transaction_overlays (raw_txn_id, category_id, reviewed_at)
			SELECT r.id, x.category, now() FROM jsonb_to_recordset($1::jsonb) AS x(pid text, category text, reviewed boolean)
			JOIN raw_transactions r ON r.account_id = $2::uuid AND r.provider_txn_id = x.pid WHERE x.reviewed AND x.category <> ''`, string(raw), acct); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}
