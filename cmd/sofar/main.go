// Command sofar is the single binary: web/API server, background worker,
// migrations and small admin tools.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/backup"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/playjob"
	"github.com/alec-jensen/sofar/internal/receipts"
	"github.com/alec-jensen/sofar/internal/subs"
	"github.com/alec-jensen/sofar/internal/webhooks"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"
	_ "time/tzdata" // zone data even where the OS has none (scratch containers, Windows)

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/alec-jensen/sofar/internal/api"
	"github.com/alec-jensen/sofar/internal/auth"
	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/config"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/jobs"
	"github.com/alec-jensen/sofar/internal/legacyimport"
	"github.com/alec-jensen/sofar/internal/logging"
	"github.com/alec-jensen/sofar/internal/matching"
	"github.com/alec-jensen/sofar/internal/metrics"
	"github.com/alec-jensen/sofar/internal/netguard"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/reminders"
	"github.com/alec-jensen/sofar/internal/rollover"
	"github.com/alec-jensen/sofar/internal/store"
	"github.com/alec-jensen/sofar/internal/syncer"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: sofar <command>

  serve [--api=true] [--worker=true]   run the web/API server and/or background worker
  migrate up|status                    apply or list database migrations
  recompute [--all | --from YYYY-MM]   rebuild month snapshots (default: whatever is dirty)
  import-legacy --dry-run|--apply      carry the pre-rebuild data into the new schema
  api METHOD /api/v1/path [--data JSON|-]  call a running sofar with an API token (SOFAR_TOKEN, SOFAR_URL)
  demo [--addr 127.0.0.1:8090]         one simulated year, read-only, in a throwaway database
  vapid                                print a new pair of Web Push keys`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "vapid":
		err = vapid()
	case "serve":
		err = serve(os.Args[2:])
	case "migrate":
		err = migrate(os.Args[2:])
	case "recompute":
		err = recomputeCmd(os.Args[2:])
	case "demo":
		err = demoCmd(os.Args[2:])
	case "api":
		err = apiCmd(os.Args[2:])
	case "import-legacy":
		err = importLegacyCmd(os.Args[2:])
	case "help", "-h", "--help":
		fmt.Println(usage)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sofar:", err)
		os.Exit(1)
	}
}

func vapid() error {
	private, public, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return err
	}
	fmt.Printf("VAPID_PUBLIC_KEY=%s\nVAPID_PRIVATE_KEY=%s\n", public, private)
	return nil
}

func load() (config.Config, error) {
	return config.Load(os.Getenv, os.ReadFile)
}

func migrate(args []string) error {
	if len(args) != 1 || (args[0] != "up" && args[0] != "status") {
		return errors.New("usage: sofar migrate up|status")
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	if args[0] == "up" {
		if err = store.Migrate(ctx, db); err != nil {
			return err
		}
	}
	st, err := store.MigrationStatus(ctx, db)
	if err != nil {
		return err
	}
	sort.Slice(st, func(i, j int) bool { return st[i].Version < st[j].Version })
	for _, s := range st {
		mark := "pending"
		if s.Applied {
			mark = "applied"
		}
		fmt.Printf("%05d  %-8s %s\n", s.Version, mark, s.Source)
	}
	return nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	runAPI := fs.Bool("api", true, "serve the web app and API")
	runWorker := fs.Bool("worker", true, "run background jobs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*runAPI && !*runWorker {
		return errors.New("nothing to run: enable --api and/or --worker")
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	log := logging.New(os.Stderr, cfg.LogLevel)
	for _, w := range cfg.Warnings() {
		log.Warn().Msg(w)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startup, cancel := context.WithTimeout(ctx, time.Minute)
	db, err := store.Open(startup, cfg.DatabaseURL)
	if err == nil {
		err = store.Migrate(startup, db)
	}
	cancel()
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer db.Close()

	m := metrics.New(version)
	box, err := crypt.New(cfg.EncryptionKey)
	if err != nil {
		return err
	}
	push := &notify.Sender{DB: db, Client: netguard.NewOutboundClient(), Public: cfg.VAPIDPublic, Private: cfg.VAPIDPrivate, Subject: orDefault(cfg.VAPIDSubject, "mailto:admin@example.com"), Log: log}
	m.Registry.MustRegister(&metrics.DBCollector{DB: db})
	newDevice := func(ctx context.Context, meta auth.Meta) {
		if push != nil && push.Configured() {
			push.Send(ctx, notify.Payload{Title: "a new device signed in", Body: "if that was not you, open settings and lock every session.", URL: "/#/settings", Tag: "sofar-login"}, 86400)
		}
	}
	deps := api.WithDomain(api.Deps{
		Cfg:     cfg,
		DB:      db,
		Auth:    auth.New(db, box, cfg.SetupKey),
		Box:     box,
		Push:    push,
		Log:     log,
		Metrics: m.Handler(),
		Ready: func(ctx context.Context) error {
			if err := db.PingContext(ctx); err != nil {
				return err
			}
			ok, err := store.Current(ctx, db)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("migrations pending")
			}
			return nil
		},
	})
	deps.Auth.OnNewDevice = newDevice
	if *runWorker {
		q := jobs.NewQueue(db, log)
		q.OnResult = m.JobDone
		q.OnDuration = m.JobTook
		q.Register(rollover.Kind, rollover.Handler(deps.Recompute, func(ctx context.Context, title, body string) error {
			if !push.Configured() {
				return nil
			}
			_, err := push.Send(ctx, notify.Payload{Title: title, Body: body, URL: "/", Tag: "sofar-rollover"}, 86400)
			return err
		}))
		q.Register(categorize.NightlyKind, categorize.NightlyHandler(deps.Categorize, log))
		deps.Syncer.Notify = func(ctx context.Context, title, body string) {
			if push.Configured() {
				push.Send(ctx, notify.Payload{Title: title, Body: body, URL: "/", Tag: "sofar-sync"}, 86400)
			}
		}
		deps.Syncer.HTTP = nil
		q.Register(syncer.ScheduledKind, syncer.Handler(deps.Syncer))
		q.Register(syncer.ManualKind, syncer.Handler(deps.Syncer))
		deps.Reminders.Send = func(ctx context.Context, p notify.Payload) error {
			if !push.Configured() {
				return nil
			}
			_, err := push.Send(ctx, p, 86400)
			return err
		}
		q.Register(reminders.Kind, reminders.Handler(deps.Reminders))
		deps.Alerts.Push = func(ctx context.Context, p notify.Payload) error {
			if !push.Configured() {
				return nil
			}
			_, err := push.Send(ctx, p, 86400)
			return err
		}
		deps.FX.Source = fx.NewFrankfurter()
		q.Register(fx.Kind, fx.Handler(deps.FX))
		q.Register(alerts.Kind, alerts.Handler(deps.Alerts))
		q.Register(webhooks.Kind, webhooks.Handler(deps.Webhooks))
		q.Register(backup.Kind, backup.Handler(deps.Backup, cfg.HomeTZ))
		q.Register(playjob.Kind, playjob.Handler(&playjob.Notifier{DB: db, Play: deps.Play, Alerts: deps.Alerts, Now: deps.Recompute.Now, Home: cfg.HomeTZ,
			Push: func(ctx context.Context, p notify.Payload) error {
				if !push.Configured() {
					return nil
				}
				_, err := push.Send(ctx, p, 86400)
				return err
			}}))
		q.Register(subs.Kind, subs.Handler(deps.Subs))
		q.Register(receipts.PurgeKind, receipts.PurgeHandler(deps.Receipts, log))
		q.Register(matching.RunKind, matching.Handler(deps.Matching, log))
		q.Register(matching.NightlyKind, matching.Handler(deps.Matching, log))
		sched := jobs.NewScheduler(db, log, cfg.HomeTZ)
		sched.Add(categorize.NightlyPeriodic())
		sched.Add(matching.NightlyPeriodic())
		sched.Add(reminders.Periodic())
		sched.Add(alerts.Periodic())
		sched.Add(webhooks.Periodic())
		sched.Add(backup.Periodic())
		sched.Add(fx.Periodic())
		sched.Add(playjob.Periodic())
		sched.Add(subs.Periodic())
		sched.Add(receipts.PurgePeriodic())
		sched.Add(syncer.Periodic())
		sched.Add(rollover.Periodic())
		go q.Run(ctx, 5*time.Second)
		go sched.Run(ctx, time.Minute)
		log.Info().Msg("worker started")
	}
	if !*runAPI {
		<-ctx.Done()
		return nil
	}
	h := api.New(deps)
	srv := &http.Server{Addr: cfg.Bind, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	go func() {
		<-ctx.Done()
		c, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		srv.Shutdown(c)
	}()
	log.Info().Str("address", srv.Addr).Msg("sofar is ready")
	if err = srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func orDefault(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

func recomputeCmd(args []string) error {
	fs := flag.NewFlagSet("recompute", flag.ContinueOnError)
	all := fs.Bool("all", false, "recompute every month from the first with data")
	from := fs.String("from", "", "recompute from this month (YYYY-MM) forward")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = store.Migrate(ctx, db); err != nil {
		return err
	}
	svc := api.WithDomain(api.Deps{Cfg: cfg, DB: db}).Recompute
	var res recompute.Result
	var report []recompute.MonthReport
	switch {
	case *all:
		res, report, err = svc.RecomputeAllReport(ctx)
	case *from != "":
		ym, perr := civil.ParseYearMonth(*from)
		if perr != nil {
			return perr
		}
		res, err = svc.RecomputeFrom(ctx, ym)
	default:
		res, err = svc.Recompute(ctx)
	}
	if err != nil {
		return err
	}
	fmt.Println("recomputed", len(res.Computed), "month(s)")
	printReport(os.Stdout, report)
	return nil
}

// importLegacyCmd carries the pre-rebuild data into the new schema. The dry run
// writes nothing; apply runs in one transaction and can be run again safely.
func importLegacyCmd(args []string) error {
	fs := flag.NewFlagSet("import-legacy", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "report what would be imported and write nothing")
	apply := fs.Bool("apply", false, "import, in one transaction")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dry == *apply {
		return fmt.Errorf("choose exactly one of --dry-run and --apply")
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = store.Migrate(ctx, db); err != nil {
		return err
	}
	d := api.WithDomain(api.Deps{Cfg: cfg, DB: db})
	im := &legacyimport.Importer{DB: db, Ledger: d.Ledger, Cats: d.Categories, Rules: d.Categorize.Rules, Links: d.Links, Recurring: d.Recurring, Budget: d.Budget, Now: time.Now}
	var rep legacyimport.Report
	if *dry {
		rep, err = im.DryRun(ctx)
	} else {
		rep, err = im.Apply(ctx)
	}
	if err != nil {
		return err
	}
	fmt.Print(rep.String())
	if *dry {
		fmt.Println()
		fmt.Println("dry run: nothing was written")
	} else {
		fmt.Println()
		fmt.Println("applied. run: sofar recompute --all")
	}
	return nil
}
