package api

import (
	"context"
	"github.com/alec-jensen/sofar/internal/accounts"
	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/assistant"
	"github.com/alec-jensen/sofar/internal/backup"
	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/cashflow"
	"github.com/alec-jensen/sofar/internal/categories"
	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/counterparties"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/health"
	"github.com/alec-jensen/sofar/internal/importer"
	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/manual"
	"github.com/alec-jensen/sofar/internal/matching"
	"github.com/alec-jensen/sofar/internal/networth"
	"github.com/alec-jensen/sofar/internal/oidcauth"
	"github.com/alec-jensen/sofar/internal/passkeys"
	"github.com/alec-jensen/sofar/internal/pending"
	"github.com/alec-jensen/sofar/internal/play"
	"github.com/alec-jensen/sofar/internal/play/pgrepo"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/recap"
	"github.com/alec-jensen/sofar/internal/receipts"
	"github.com/alec-jensen/sofar/internal/receivables"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/reimburse"
	"github.com/alec-jensen/sofar/internal/reminders"
	"github.com/alec-jensen/sofar/internal/reports"
	"github.com/alec-jensen/sofar/internal/search"
	"github.com/alec-jensen/sofar/internal/softtargets"
	"github.com/alec-jensen/sofar/internal/splits"
	"github.com/alec-jensen/sofar/internal/subs"
	"github.com/alec-jensen/sofar/internal/syncer"
	"github.com/alec-jensen/sofar/internal/tax"
	"github.com/alec-jensen/sofar/internal/tokens"
	"github.com/alec-jensen/sofar/internal/transfers"
	"github.com/alec-jensen/sofar/internal/trips"
	"github.com/alec-jensen/sofar/internal/webhooks"
)

// WithDomain builds the domain services over d.DB and one shared event
// registry, and returns d with them filled in.
func WithDomain(d Deps) Deps {
	reg := events.NewRegistry()
	d.Ledger = ledger.New(d.DB, reg)
	d.Accounts = accounts.New(d.DB, reg)
	d.Categories = categories.New(d.DB, d.Ledger, reg)
	d.Importer = importer.New(d.DB, reg)
	d.Manual = manual.New(d.DB, reg, d.Ledger)
	d.Recompute = recompute.New(d.DB, reg, d.Ledger, d.Cfg.HomeTZ)
	d.Recurring = recurring.New(d.DB, reg, d.Ledger, d.Cfg.HomeTZ)
	d.Recurring.Now = d.Recompute.Now
	d.Budget = budgetcfg.New(d.DB, reg, d.Categories, d.Cfg.HomeTZ)
	d.Budget.Now = d.Recompute.Now
	d.Links = links.New(d.DB, reg)
	d.Counterparties = counterparties.New(d.DB, reg)
	d.Receivables = receivables.New(d.DB, reg, d.Links, d.Counterparties, d.Manual)
	d.Receivables.Now, d.Receivables.Home = d.Recompute.Now, d.Recompute.Home
	d.Reimburse = reimburse.New(d.DB, reg, d.Links, d.Counterparties, d.Receivables)
	d.Reimburse.Now, d.Reimburse.Home = d.Recompute.Now, d.Recompute.Home
	d.Transfers = transfers.New(d.DB, d.Ledger)
	d.Transfers.Now = d.Recompute.Now
	d.Matching = matching.New(d.DB, d.Transfers, d.Reimburse)
	d.Matching.Now = d.Recompute.Now
	d.Cash = cashflow.New(d.DB, d.Recompute.Home)
	d.Cash.Now = d.Recompute.Now
	d.Health = health.New(d.DB, d.Recompute, d.Manual, d.Recompute.Home)
	d.Health.Now = d.Recompute.Now
	d.Reminders = reminders.New(d.DB, d.Recompute, nil, d.Recompute.Home)
	d.Reminders.Now = d.Recompute.Now
	d.Search = search.New(d.DB, reg, d.Ledger, d.Links, d.Recompute.Home)
	d.Search.Now = d.Recompute.Now
	d.Splits = splits.New(d.DB, d.Ledger, d.Links)
	d.Splits.Now = d.Recompute.Now
	d.Recap = recap.New(d.DB, d.Recompute, d.Ledger)
	d.Subs = subs.New(d.DB, d.Recurring, d.Recompute.Home)
	d.Subs.Now = d.Recompute.Now
	d.Reports = reports.New(d.DB, d.Recompute, d.Recompute.Home)
	d.Reports.Now = d.Recompute.Now
	d.Play = play.New(&pgrepo.Repo{DB: d.DB, Drift: func(ctx context.Context) (int, error) {
		ds, err := d.Health.Drifts(ctx)
		return len(ds), err
	}}, d.DB, d.Recompute.Home)
	d.Play.Now = d.Recompute.Now
	d.FX = fx.New(d.DB, nil, d.Recompute.Home)
	d.FX.Now = d.Recompute.Now
	d.Networth = networth.New(d.DB, d.FX, d.Recompute.Home)
	d.Networth.Now = d.Recompute.Now
	d.Trips = trips.New(d.DB, d.Reports, d.Search, d.Recompute.Home)
	d.Trips.Now = d.Recompute.Now
	d.Tax = tax.New(d.DB, d.Recompute.Home)
	d.Tax.Now = d.Recompute.Now
	d.SoftTargets = softtargets.New(d.DB, d.Reports, d.Recompute.Home)
	d.SoftTargets.Now = d.Recompute.Now
	d.Pending = pending.New(d.DB, d.Recompute.Home)
	d.Pending.Now = d.Recompute.Now
	d.Tokens = tokens.New(d.DB)
	d.Tokens.Now = d.Recompute.Now
	d.Webhooks = webhooks.New(d.DB, d.Box)
	d.Webhooks.Now = d.Recompute.Now
	d.Backup = backup.New(d.DB, d.Box)
	d.Backup.Now = d.Recompute.Now
	d.Assistant = assistant.New(d.DB, d.Box)
	d.Assistant.Now = d.Recompute.Now
	if pk, err := passkeys.New(d.DB, d.Cfg.Origin); err == nil {
		pk.Now = d.Recompute.Now
		d.Passkeys = pk
	}
	d.OIDC = oidcauth.New(d.DB, d.Box, d.Cfg.Origin)
	d.Alerts = alerts.New(d.DB, d.Box, d.Recompute.Home)
	d.Alerts.Now = d.Recompute.Now
	d.Alerts.Load = (&alerts.Loader{DB: d.DB, Rec: d.Recompute, Cash: d.Cash, Recurring: d.Recurring, Receiv: d.Receivables, Reimburse: d.Reimburse,
		Now: d.Recompute.Now, Home: d.Recompute.Home,
		Tax: func(ctx context.Context) []civil.Date {
			st, err := d.Tax.Get(ctx)
			if err != nil || !st.Enabled {
				return nil
			}
			var out []civil.Date
			for _, s := range st.ReminderDates {
				if day, err := civil.ParseDate(s); err == nil {
					out = append(out, day)
				}
			}
			return out
		},
		Targets: func(ctx context.Context) []alerts.SoftState {
			ps, err := d.SoftTargets.List(ctx)
			if err != nil {
				return nil
			}
			var out []alerts.SoftState
			for _, p := range ps {
				out = append(out, alerts.SoftState{ID: p.ID, Name: p.Name, Pct: p.Pct, AlertPct: p.AlertPct})
			}
			return out
		}}).Load
	d.Ingest = ingest.New(d.DB, reg, d.Recompute.Home)
	d.Ingest.Now = d.Recompute.Now
	d.Ingest.OnChange = d.Matching.Enqueue
	if d.Box != nil {
		d.Syncer = syncer.New(d.DB, d.Ingest, provider.NewBudget(d.DB), d.Box, d.Cfg.BridgeHosts, d.Recompute.Home)
		d.Syncer.Now = d.Recompute.Now
		d.Syncer.Budget.Now = d.Recompute.Now
		d.Syncer.Log = d.Log
	}
	d.Categorize = categorize.New(d.DB, d.Ledger, reg)
	d.Categorize.Now = d.Recompute.Now
	d.Receipts = receipts.New(d.DB, d.Ledger, d.Categorize, d.Recompute.Home)
	d.Receipts.Box, d.Receipts.EncryptFiles = d.Box, d.Cfg.EncryptFiles
	d.Receipts.Now = d.Recompute.Now
	d.Events = reg
	return d
}
