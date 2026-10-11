// Package api is sofar's HTTP surface: the versioned JSON API under /api/v1,
// health endpoints, and the static web app.
package api

import (
	"context"
	"database/sql"
	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/assistant"
	"github.com/alec-jensen/sofar/internal/backup"
	"github.com/alec-jensen/sofar/internal/fx"
	"github.com/alec-jensen/sofar/internal/networth"
	"github.com/alec-jensen/sofar/internal/oidcauth"
	"github.com/alec-jensen/sofar/internal/passkeys"
	"github.com/alec-jensen/sofar/internal/pending"
	"github.com/alec-jensen/sofar/internal/play"
	"github.com/alec-jensen/sofar/internal/recap"
	"github.com/alec-jensen/sofar/internal/receipts"
	"github.com/alec-jensen/sofar/internal/reports"
	"github.com/alec-jensen/sofar/internal/search"
	"github.com/alec-jensen/sofar/internal/softtargets"
	"github.com/alec-jensen/sofar/internal/splits"
	"github.com/alec-jensen/sofar/internal/subs"
	"github.com/alec-jensen/sofar/internal/tax"
	"github.com/alec-jensen/sofar/internal/tokens"
	"github.com/alec-jensen/sofar/internal/trips"
	"github.com/alec-jensen/sofar/internal/webhooks"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/alec-jensen/sofar/internal/accounts"
	"github.com/alec-jensen/sofar/internal/auth"
	"github.com/alec-jensen/sofar/internal/budgetcfg"
	"github.com/alec-jensen/sofar/internal/cashflow"
	"github.com/alec-jensen/sofar/internal/categories"
	"github.com/alec-jensen/sofar/internal/categorize"
	"github.com/alec-jensen/sofar/internal/config"
	"github.com/alec-jensen/sofar/internal/counterparties"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/events"
	"github.com/alec-jensen/sofar/internal/health"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/importer"
	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/ledger"
	"github.com/alec-jensen/sofar/internal/links"
	"github.com/alec-jensen/sofar/internal/manual"
	"github.com/alec-jensen/sofar/internal/matching"
	"github.com/alec-jensen/sofar/internal/netguard"
	"github.com/alec-jensen/sofar/internal/notify"
	"github.com/alec-jensen/sofar/internal/receivables"
	"github.com/alec-jensen/sofar/internal/recompute"
	"github.com/alec-jensen/sofar/internal/recurring"
	"github.com/alec-jensen/sofar/internal/reimburse"
	"github.com/alec-jensen/sofar/internal/reminders"
	"github.com/alec-jensen/sofar/internal/syncer"
	"github.com/alec-jensen/sofar/internal/transfers"
)

// Deps is everything the HTTP layer needs.
type Deps struct {
	Cfg      config.Config
	DB       *sql.DB
	Auth     *auth.Service
	Throttle *auth.Throttle
	Push     *notify.Sender

	// Domain services (nil in tests that do not need them).
	Accounts       *accounts.Service
	Ledger         *ledger.Service
	Categories     *categories.Service
	Importer       *importer.Service
	Manual         *manual.Service
	Recompute      *recompute.Service
	Recurring      *recurring.Service
	Budget         *budgetcfg.Service
	Categorize     *categorize.Service
	Links          *links.Service
	Counterparties *counterparties.Service
	Receivables    *receivables.Service
	Reimburse      *reimburse.Service
	Transfers      *transfers.Service
	Matching       *matching.Service
	Reminders      *reminders.Service
	Cash           *cashflow.Service
	Health         *health.Service
	Alerts         *alerts.Service
	Search         *search.Service
	Splits         *splits.Service
	Recap          *recap.Service
	Subs           *subs.Service
	Reports        *reports.Service
	Play           *play.Service
	FX             *fx.Service
	Networth       *networth.Service
	Trips          *trips.Service
	Tax            *tax.Service
	SoftTargets    *softtargets.Service
	Pending        *pending.Service
	Tokens         *tokens.Service
	Webhooks       *webhooks.Service
	Backup         *backup.Service
	Assistant      *assistant.Service
	Passkeys       *passkeys.Service
	OIDC           *oidcauth.Service
	Receipts       *receipts.Service
	// StreamPoll is how often the event stream checks for changes (3s by default).
	StreamPoll time.Duration
	Ingest     *ingest.Service
	Syncer     *syncer.Service
	// Box seals the bank access URL; sync is off without it.
	Box    *crypt.Box
	Events *events.Registry
	Log    zerolog.Logger
	// Metrics, when set, is served at /metrics to loopback callers and signed-in users.
	Metrics http.Handler
	// Ready reports whether the database is reachable and migrations are current.
	Ready func(ctx context.Context) error
}

type server struct {
	Deps
	mux *http.ServeMux
}

// New builds the full HTTP handler.
func New(d Deps) http.Handler {
	if d.Throttle == nil {
		d.Throttle = auth.NewThrottle()
	}
	s := &server{Deps: d, mux: http.NewServeMux()}
	if d.Assistant != nil {
		d.Assistant.Tools = s.tools()
	}
	s.routes()
	return s.middleware(s.mux)
}

func (s *server) routes() {
	m := s.mux
	m.HandleFunc("GET /healthz", s.healthz)
	m.HandleFunc("GET /readyz", s.readyz)
	m.HandleFunc("GET /metrics", s.metrics)

	// auth (public)
	m.HandleFunc("GET /api/v1/auth/status", s.authStatus)
	m.HandleFunc("POST /api/v1/auth/setup", s.setup)
	m.HandleFunc("POST /api/v1/auth/login", s.login)
	// auth (signed in)
	m.Handle("POST /api/v1/auth/logout", s.protect(s.logout))
	m.Handle("POST /api/v1/auth/totp/setup", s.protect(s.totpSetup))
	m.Handle("POST /api/v1/auth/totp/confirm", s.protect(s.totpConfirm))
	m.Handle("POST /api/v1/auth/totp/disable", s.protect(s.totpDisable))
	m.Handle("POST /api/v1/auth/password", s.protect(s.changePassword))
	m.Handle("POST /api/v1/auth/recovery-codes", s.protect(s.recoveryCodes))

	// push
	m.Handle("GET /api/v1/push/config", s.protect(s.pushConfig))
	m.Handle("POST /api/v1/push/subscribe", s.protect(s.idempotent(s.pushSubscribe)))
	m.Handle("POST /api/v1/push/unsubscribe", s.protect(s.idempotent(s.pushUnsubscribe)))
	m.Handle("GET /api/v1/push/devices", s.protect(s.pushDevices))
	m.Handle("POST /api/v1/push/revoke-all", s.protect(s.idempotent(s.pushRevokeAll)))

	// ledger
	m.Handle("GET /api/v1/accounts", s.protect(s.listAccounts))
	m.Handle("POST /api/v1/accounts", s.protect(s.idempotent(s.createAccount)))
	m.Handle("PATCH /api/v1/accounts/{id}", s.protect(s.idempotent(s.patchAccount)))
	m.Handle("GET /api/v1/transactions", s.protect(s.listTransactions))
	m.Handle("POST /api/v1/transactions", s.protect(s.idempotent(s.createTransaction)))
	m.Handle("GET /api/v1/transactions/{id}", s.protect(s.getTransaction))
	m.Handle("PATCH /api/v1/transactions/{id}", s.protect(s.idempotent(s.patchTransaction)))
	m.Handle("POST /api/v1/transactions/{id}/split", s.protect(s.idempotent(s.splitTransaction)))
	m.Handle("POST /api/v1/transactions/{id}/hide", s.protect(s.idempotent(s.hideTransaction(false))))
	m.Handle("POST /api/v1/transactions/{id}/unhide", s.protect(s.idempotent(s.hideTransaction(true))))
	m.Handle("GET /api/v1/categories", s.protect(s.listCategories))
	m.Handle("POST /api/v1/categories", s.protect(s.idempotent(s.createCategory)))
	m.Handle("PATCH /api/v1/categories/{id}", s.protect(s.idempotent(s.renameCategory)))
	m.Handle("POST /api/v1/categories/{id}/merge", s.protect(s.idempotent(s.mergeCategory)))
	m.Handle("DELETE /api/v1/categories/{id}", s.protect(s.idempotent(s.deleteCategory)))
	m.Handle("POST /api/v1/category-groups", s.protect(s.idempotent(s.createGroup)))
	m.Handle("POST /api/v1/imports", s.protect(s.createImport))
	m.Handle("GET /api/v1/imports/{id}", s.protect(s.getImport))
	m.Handle("POST /api/v1/imports/{id}/apply", s.protect(s.idempotent(s.applyImport)))
	m.Handle("POST /api/v1/imports/{id}/undo", s.protect(s.idempotent(s.undoImport)))
	m.Handle("POST /api/v1/events/{id}/undo", s.protect(s.idempotent(s.undoEvent)))
	m.Handle("POST /api/v1/events/{id}/redo", s.protect(s.idempotent(s.redoEvent)))

	m.Handle("GET /api/v1/home", s.protect(s.home))
	m.Handle("GET /api/v1/home/can-afford", s.protect(s.canAfford))
	m.Handle("GET /api/v1/months/{ym}/explain", s.protect(s.explain))
	m.Handle("POST /api/v1/months/{ym}/plan-override", s.protect(s.idempotent(s.planOverride)))

	m.Handle("GET /api/v1/recurring", s.protect(s.listRecurring))
	m.Handle("POST /api/v1/recurring", s.protect(s.idempotent(s.createRecurring)))
	m.Handle("POST /api/v1/recurring/candidates/confirm", s.protect(s.idempotent(s.confirmCandidate)))
	m.Handle("POST /api/v1/recurring/candidates/dismiss", s.protect(s.idempotent(s.dismissCandidate)))
	m.Handle("POST /api/v1/recurring/{id}/end", s.protect(s.idempotent(s.endRecurring)))
	m.Handle("POST /api/v1/transactions/{id}/recurring", s.protect(s.idempotent(s.markRecurring)))
	m.Handle("GET /api/v1/months/{ym}/forecast", s.protect(s.forecast))

	m.Handle("GET /api/v1/settings/savings", s.protect(s.getSavings))
	m.Handle("PUT /api/v1/settings/savings", s.protect(s.idempotent(s.putSavings)))
	m.Handle("GET /api/v1/settings/ef", s.protect(s.getEF))
	m.Handle("PUT /api/v1/settings/ef", s.protect(s.idempotent(s.putEF)))
	m.Handle("GET /api/v1/goals", s.protect(s.listGoals))
	m.Handle("POST /api/v1/goals", s.protect(s.idempotent(s.createGoal)))
	m.Handle("PATCH /api/v1/goals/{id}", s.protect(s.idempotent(s.patchGoal)))
	m.Handle("POST /api/v1/goals/{id}/complete", s.protect(s.idempotent(s.finishGoal(false))))
	m.Handle("POST /api/v1/goals/{id}/abandon", s.protect(s.idempotent(s.finishGoal(true))))
	m.Handle("GET /api/v1/months/{ym}/pot", s.protect(s.pot))
	m.Handle("POST /api/v1/months/{ym}/allocations", s.protect(s.idempotent(s.allocate)))
	m.Handle("POST /api/v1/months/{ym}/allocations/{event}/make-permanent", s.protect(s.idempotent(s.makePermanent)))
	m.Handle("POST /api/v1/months/{ym}/standing/{event}/remove", s.protect(s.idempotent(s.removeStanding)))
	m.Handle("POST /api/v1/months/{ym}/spend-base", s.protect(s.idempotent(s.editSpendBase)))
	m.Handle("POST /api/v1/months/{ym}/spend-base/unpin", s.protect(s.idempotent(s.unpinSpendBase)))
	m.Handle("POST /api/v1/months/{ym}/moved-it", s.protect(s.idempotent(s.movedIt)))
	m.Handle("GET /api/v1/overspends", s.protect(s.listOverspends))
	m.Handle("POST /api/v1/overspends/{ym}/covers", s.protect(s.idempotent(s.cover)))
	m.Handle("POST /api/v1/uncovered/settle", s.protect(s.idempotent(s.settle)))

	m.Handle("POST /api/v1/preview", s.protect(s.preview))
	m.Handle("GET /api/v1/rollover/checklist", s.protect(s.checklist))

	m.Handle("GET /api/v1/connections", s.protect(s.listConnections))
	m.Handle("POST /api/v1/connections/simplefin/claim", s.protect(s.claimSimplefin))
	m.Handle("DELETE /api/v1/connections/{id}", s.protect(s.deleteConnection))
	m.Handle("POST /api/v1/sync", s.protect(s.syncNow))

	m.Handle("GET /api/v1/settings/notifications", s.protect(s.getNotifPrefs))
	m.Handle("PUT /api/v1/settings/notifications", s.protect(s.idempotent(s.putNotifPrefs)))
	m.Handle("GET /api/v1/transactions/{id}/split-suggestion", s.protect(s.splitSuggestion))
	m.Handle("POST /api/v1/transactions/{id}/allocate-refund", s.protect(s.idempotent(s.allocateRefund)))
	m.Handle("GET /api/v1/transactions/{id}/tag-suggestions", s.protect(s.tagSuggestions))
	m.Handle("GET /api/v1/transactions/{id}/receipts", s.protect(s.txnReceipts))
	m.Handle("GET /api/v1/tags", s.protect(s.listTags))
	m.Handle("PUT /api/v1/tags/{name}", s.protect(s.idempotent(s.putTag)))
	m.Handle("GET /api/v1/receipts", s.protect(s.listReceipts))
	m.Handle("POST /api/v1/receipts", s.protect(s.idempotent(s.uploadReceipt)))
	m.Handle("GET /api/v1/receipts/settings", s.protect(s.getReceiptSettings))
	m.Handle("PUT /api/v1/receipts/settings", s.protect(s.idempotent(s.putReceiptSettings)))
	m.Handle("GET /api/v1/receipts/{id}", s.protect(s.getReceipt))
	m.Handle("PUT /api/v1/receipts/{id}", s.protect(s.idempotent(s.updateReceipt)))
	m.Handle("DELETE /api/v1/receipts/{id}", s.protect(s.idempotent(s.deleteReceipt)))
	m.Handle("GET /api/v1/receipts/{id}/file", s.protect(s.receiptFile))
	m.Handle("POST /api/v1/receipts/{id}/confirm", s.protect(s.idempotent(s.confirmReceipt)))
	m.Handle("POST /api/v1/receipts/{id}/detach", s.protect(s.idempotent(s.detachReceipt)))
	m.Handle("GET /api/v1/receipts/{id}/proposal", s.protect(s.receiptProposal))
	m.Handle("POST /api/v1/receipts/{id}/apply", s.protect(s.idempotent(s.applyReceipt)))
	m.Handle("POST /api/v1/orders/import", s.protect(s.idempotent(s.importOrders)))
	m.Handle("POST /api/v1/orders/match", s.protect(s.idempotent(s.matchOrders)))
	m.Handle("GET /api/v1/orders/charges/{txn}/proposal", s.protect(s.chargeProposal))
	m.Handle("POST /api/v1/orders/charges/{txn}/choose", s.protect(s.idempotent(s.chooseCharge)))
	m.Handle("POST /api/v1/orders/charges/{txn}/apply", s.protect(s.idempotent(s.applyCharge)))
	m.Handle("GET /api/v1/months/{ym}/as-of", s.protect(s.asOf))
	m.Handle("GET /api/v1/months/{ym}/recap", s.protect(s.monthRecap))
	m.Handle("GET /api/v1/months/{ym}/recap.svg", s.protect(s.monthRecapImage))
	m.Handle("GET /api/v1/years/{year}/review", s.protect(s.yearReview))
	m.Handle("GET /api/v1/subscriptions/overview", s.protect(s.subsOverview))
	m.Handle("GET /api/v1/trials", s.protect(s.listTrials))
	m.Handle("POST /api/v1/trials", s.protect(s.idempotent(s.createTrial)))
	m.Handle("GET /api/v1/trials/detect", s.protect(s.detectTrials))
	m.Handle("POST /api/v1/trials/{id}/state", s.protect(s.idempotent(s.setTrialState)))
	m.Handle("GET /api/v1/cancellations", s.protect(s.listCancellations))
	m.Handle("POST /api/v1/cancellations", s.protect(s.idempotent(s.createCancellation)))
	m.Handle("POST /api/v1/cancellations/check", s.protect(s.idempotent(s.checkCancellations)))
	m.Handle("POST /api/v1/cancellations/{id}/close", s.protect(s.idempotent(s.closeCancellation)))
	m.Handle("GET /api/v1/cancel-guide", s.protect(s.listGuides))
	m.Handle("PUT /api/v1/cancel-guide/{name}", s.protect(s.idempotent(s.putGuide)))
	m.Handle("DELETE /api/v1/cancel-guide/{name}", s.protect(s.idempotent(s.deleteGuide)))
	m.Handle("POST /api/v1/negotiations/toolkit", s.protect(s.negotiationToolkit))
	m.Handle("GET /api/v1/negotiations", s.protect(s.listNegotiations))
	m.Handle("POST /api/v1/negotiations", s.protect(s.idempotent(s.startNegotiation)))
	m.Handle("POST /api/v1/negotiations/{id}/close", s.protect(s.idempotent(s.closeNegotiation)))
	m.Handle("GET /api/v1/goals/{id}/projection", s.protect(s.goalProjection))
	m.Handle("GET /api/v1/reports/run", s.protect(s.runReport))
	m.Handle("GET /api/v1/reports/presets", s.protect(s.reportPresets))
	m.Handle("GET /api/v1/reports/plan-history", s.protect(s.planHistory))
	m.Handle("GET /api/v1/reports/flow", s.protect(s.reportFlow))
	m.Handle("GET /api/v1/reports/sankey", s.protect(s.reportSankey))
	m.Handle("GET /api/v1/reports/pace", s.protect(s.reportPace))
	m.Handle("GET /api/v1/reports/saved", s.protect(s.listSavedReports))
	m.Handle("POST /api/v1/reports/saved", s.protect(s.idempotent(s.createSavedReport)))
	m.Handle("GET /api/v1/reports/saved/{id}", s.protect(s.runSavedReport))
	m.Handle("DELETE /api/v1/reports/saved/{id}", s.protect(s.idempotent(s.deleteSavedReport)))
	m.Handle("GET /api/v1/dashboard", s.protect(s.getDashboard))
	m.Handle("PUT /api/v1/dashboard", s.protect(s.idempotent(s.putDashboard)))
	m.Handle("GET /api/v1/glance", s.protect(s.glance))
	m.Handle("GET /api/v1/play", s.protect(s.getPlay))
	m.Handle("PUT /api/v1/play/settings", s.protect(s.idempotent(s.putPlaySettings)))
	m.Handle("POST /api/v1/play/reset", s.protect(s.idempotent(s.resetPlay)))
	m.Handle("POST /api/v1/play/backfill", s.protect(s.idempotent(s.backfillPlay)))
	m.Handle("POST /api/v1/play/settle", s.protect(s.idempotent(s.settlePlay)))
	m.Handle("POST /api/v1/play/challenges", s.protect(s.idempotent(s.playChallenge)))
	m.Handle("POST /api/v1/play/challenges/{kind}/done", s.protect(s.idempotent(s.playChallengeDone)))
	m.Handle("GET /api/v1/play/season/{ym}", s.protect(s.playSeason))
	m.Handle("GET /api/v1/play/season/{ym}/image.svg", s.protect(s.playSeasonImage))
	m.Handle("GET /api/v1/settings/currency", s.protect(s.getCurrency))
	m.Handle("PUT /api/v1/settings/currency", s.protect(s.idempotent(s.putCurrency)))
	m.Handle("GET /api/v1/net-worth", s.protect(s.netWorth))
	m.Handle("GET /api/v1/net-worth/history", s.protect(s.netWorthHistory))
	m.Handle("GET /api/v1/assets", s.protect(s.listAssets))
	m.Handle("POST /api/v1/assets", s.protect(s.idempotent(s.createAsset)))
	m.Handle("POST /api/v1/assets/{id}/valuations", s.protect(s.idempotent(s.valueAsset)))
	m.Handle("DELETE /api/v1/assets/{id}", s.protect(s.idempotent(s.archiveAsset)))
	m.Handle("GET /api/v1/accounts/{id}/holdings", s.protect(s.listHoldings))
	m.Handle("PUT /api/v1/accounts/{id}/holdings/{symbol}", s.protect(s.idempotent(s.putHolding)))
	m.Handle("DELETE /api/v1/accounts/{id}/holdings/{symbol}", s.protect(s.idempotent(s.deleteHolding)))
	m.Handle("GET /api/v1/debts", s.protect(s.listDebts))
	m.Handle("POST /api/v1/debts", s.protect(s.idempotent(s.createDebt)))
	m.Handle("GET /api/v1/debts/plan", s.protect(s.debtPlan))
	m.Handle("PUT /api/v1/debts/{id}", s.protect(s.idempotent(s.updateDebt)))
	m.Handle("POST /api/v1/debts/{id}/paid-off", s.protect(s.idempotent(s.paidOffDebt)))
	m.Handle("GET /api/v1/debts/{id}/schedule", s.protect(s.loanSchedule))
	m.Handle("GET /api/v1/trips", s.protect(s.listTrips))
	m.Handle("POST /api/v1/trips", s.protect(s.idempotent(s.createTrip)))
	m.Handle("PUT /api/v1/trips/{id}", s.protect(s.idempotent(s.updateTrip)))
	m.Handle("DELETE /api/v1/trips/{id}", s.protect(s.idempotent(s.archiveTrip)))
	m.Handle("GET /api/v1/trips/{id}/candidates", s.protect(s.tripCandidates))
	m.Handle("POST /api/v1/trips/{id}/tag", s.protect(s.idempotent(s.tripApplyTag)))
	m.Handle("GET /api/v1/trips/{id}/report", s.protect(s.tripReport))
	m.Handle("GET /api/v1/settings/travel", s.protect(s.getTravel))
	m.Handle("PUT /api/v1/settings/travel", s.protect(s.idempotent(s.putTravel)))
	m.Handle("GET /api/v1/tax", s.protect(s.getTax))
	m.Handle("PUT /api/v1/tax", s.protect(s.idempotent(s.putTax)))
	m.Handle("GET /api/v1/tax/mileage", s.protect(s.listMileage))
	m.Handle("POST /api/v1/tax/mileage", s.protect(s.idempotent(s.addMileage)))
	m.Handle("DELETE /api/v1/tax/mileage/{id}", s.protect(s.idempotent(s.deleteMileage)))
	m.Handle("GET /api/v1/tax/export/{year}", s.protect(s.taxExport))
	m.Handle("GET /api/v1/soft-targets", s.protect(s.listSoftTargets))
	m.Handle("POST /api/v1/soft-targets", s.protect(s.idempotent(s.createSoftTarget)))
	m.Handle("GET /api/v1/soft-targets/suggest", s.protect(s.suggestSoftTarget))
	m.Handle("DELETE /api/v1/soft-targets/{id}", s.protect(s.idempotent(s.deleteSoftTarget)))
	m.Handle("GET /api/v1/pending", s.protect(s.pendingStrip))
	m.Handle("PUT /api/v1/pending/settings", s.protect(s.idempotent(s.putPendingSettings)))
	m.Handle("POST /api/v1/security/step-up", s.protect(s.idempotent(s.doStepUp)))
	m.Handle("POST /api/v1/security/panic-lock", s.protect(s.panicLock))
	m.Handle("GET /api/v1/security/login-history", s.protect(s.loginHistory))
	m.Handle("GET /api/v1/audit", s.protect(s.auditLog))
	m.Handle("GET /api/v1/sessions", s.protect(s.listSessions))
	m.Handle("DELETE /api/v1/sessions/{id}", s.protect(s.revokeSession))
	m.Handle("GET /api/v1/tokens", s.protect(s.listTokens))
	m.Handle("POST /api/v1/tokens", s.protect(s.createToken))
	m.Handle("DELETE /api/v1/tokens/{id}", s.protect(s.revokeToken))
	m.Handle("GET /api/v1/webhooks", s.protect(s.listWebhooks))
	m.Handle("POST /api/v1/webhooks", s.protect(s.createWebhook))
	m.Handle("PATCH /api/v1/webhooks/{id}", s.protect(s.idempotent(s.enableWebhook)))
	m.Handle("DELETE /api/v1/webhooks/{id}", s.protect(s.idempotent(s.deleteWebhook)))
	m.Handle("POST /api/v1/webhooks/{id}/test", s.protect(s.testWebhook))
	m.Handle("GET /api/v1/webhooks/{id}/deliveries", s.protect(s.webhookDeliveries))
	m.Handle("POST /api/v1/webhooks/deliveries/{delivery}/replay", s.protect(s.idempotent(s.replayWebhook)))
	m.Handle("GET /api/v1/export/transactions", s.protect(s.exportTransactions))
	m.Handle("POST /api/v1/backup/download", s.protect(s.backupDownload))
	m.Handle("POST /api/v1/backup/restore", s.protect(s.backupRestore))
	m.Handle("GET /api/v1/backup/schedule", s.protect(s.getBackupSchedule))
	m.Handle("PUT /api/v1/backup/schedule", s.protect(s.putBackupSchedule))
	m.Handle("POST /api/v1/backup/run", s.protect(s.runBackup))
	m.Handle("POST /api/v1/wipe", s.protect(s.wipeAll))
	m.Handle("POST /api/v1/mcp", s.protect(s.mcp))
	m.Handle("GET /api/v1/assistant-settings", s.protect(s.getAssistant))
	m.Handle("PUT /api/v1/assistant-settings", s.protect(s.putAssistant))
	m.Handle("GET /api/v1/assistant-settings/audit", s.protect(s.assistantAudit))
	m.Handle("POST /api/v1/assistant/ask", s.protect(s.assistantAsk))
	m.Handle("POST /api/v1/assistant/search", s.protect(s.assistantSearch))
	m.Handle("POST /api/v1/assistant/rule-draft", s.protect(s.assistantRuleDraft))
	m.Handle("GET /api/v1/assistant/narrative/{ym}", s.protect(s.assistantNarrative))
	m.Handle("POST /api/v1/assistant/suggest-merchant", s.protect(s.suggestMerchant))
	m.Handle("POST /api/v1/passkeys/register/begin", s.protect(s.havePasskeys(s.passkeyRegisterBegin)))
	m.Handle("POST /api/v1/passkeys/register/finish", s.protect(s.havePasskeys(s.passkeyRegisterFinish)))
	m.Handle("GET /api/v1/passkeys", s.protect(s.havePasskeys(s.listPasskeys)))
	m.Handle("DELETE /api/v1/passkeys/{id}", s.protect(s.havePasskeys(s.deletePasskey)))
	m.HandleFunc("POST /api/v1/auth/passkey/begin", s.havePasskeys(s.passkeyLoginBegin))
	m.HandleFunc("POST /api/v1/auth/passkey/finish", s.havePasskeys(s.passkeyLoginFinish))
	m.Handle("GET /api/v1/oidc", s.protect(s.getOIDC))
	m.Handle("PUT /api/v1/oidc", s.protect(s.putOIDC))
	m.Handle("POST /api/v1/oidc/link", s.protect(s.oidcLinkStart))
	m.Handle("DELETE /api/v1/oidc/link", s.protect(s.oidcUnlink))
	m.HandleFunc("GET /api/v1/auth/oidc/start", s.oidcStart)
	m.HandleFunc("GET /api/v1/auth/oidc/callback", s.oidcCallback)
	m.Handle("GET /api/v1/diagnostics", s.protect(s.diagnostics))
	m.Handle("GET /api/v1/search", s.protect(s.searchTransactions))
	m.Handle("GET /api/v1/saved-searches", s.protect(s.listSaved))
	m.Handle("POST /api/v1/saved-searches", s.protect(s.idempotent(s.createSaved)))
	m.Handle("PUT /api/v1/saved-searches/{id}", s.protect(s.idempotent(s.editSaved)))
	m.Handle("DELETE /api/v1/saved-searches/{id}", s.protect(s.idempotent(s.deleteSaved)))
	m.Handle("POST /api/v1/transactions/bulk", s.protect(s.idempotent(s.bulkEdit)))
	m.Handle("GET /api/v1/alerts", s.protect(s.listAlerts))
	m.Handle("PUT /api/v1/alerts/quiet-hours", s.protect(s.idempotent(s.putQuietHours)))
	m.Handle("PUT /api/v1/alerts/{id}", s.protect(s.idempotent(s.putAlert)))
	m.Handle("GET /api/v1/alert-channels", s.protect(s.listChannels))
	m.Handle("PUT /api/v1/alert-channels/{name}", s.protect(s.idempotent(s.putChannel)))
	m.Handle("DELETE /api/v1/alert-channels/{name}", s.protect(s.idempotent(s.deleteChannel)))
	m.Handle("POST /api/v1/alert-channels/{name}/test", s.protect(s.testChannel))
	m.Handle("GET /api/v1/inbox", s.protect(s.getInbox))
	m.Handle("POST /api/v1/inbox/{id}/{action}", s.protect(s.idempotent(s.inboxAction)))
	m.Handle("GET /api/v1/insights", s.protect(s.getInsights))
	m.Handle("POST /api/v1/insights/{action}", s.protect(s.idempotent(s.insightAction)))
	m.Handle("GET /api/v1/rules", s.protect(s.listRules))
	m.Handle("POST /api/v1/rules", s.protect(s.idempotent(s.createRule)))
	m.Handle("POST /api/v1/rules/preview", s.protect(s.previewRule))
	m.Handle("POST /api/v1/rules/apply-to-past", s.protect(s.idempotent(s.applyRuleToPast)))
	m.Handle("GET /api/v1/rules/health", s.protect(s.rulesHealth))
	m.Handle("PATCH /api/v1/rules/{id}", s.protect(s.idempotent(s.patchRule)))
	m.Handle("POST /api/v1/rules/{id}/enabled", s.protect(s.idempotent(s.setRuleEnabled)))
	m.Handle("DELETE /api/v1/rules/{id}", s.protect(s.idempotent(s.archiveRule)))
	m.Handle("GET /api/v1/debug/rules/{txn}", s.protect(s.explainTransaction))
	m.Handle("GET /api/v1/categorization/accuracy", s.protect(s.categorizationAccuracy))
	m.Handle("GET /api/v1/health", s.protect(s.dataHealth))
	m.Handle("POST /api/v1/health/reconcile/{id}", s.protect(s.idempotent(s.reconcile)))
	m.Handle("GET /api/v1/timeline", s.protect(s.timeline))
	m.Handle("GET /api/v1/cash/cards", s.protect(s.listCards))
	m.Handle("PUT /api/v1/cash/cards/{id}", s.protect(s.idempotent(s.putCard)))
	m.Handle("PUT /api/v1/settings/cash-buffer", s.protect(s.idempotent(s.putBuffer)))
	m.Handle("POST /api/v1/scenarios", s.protect(s.runScenarios))
	m.Handle("GET /api/v1/sync/changes", s.protect(s.syncChanges))
	m.Handle("GET /api/v1/stream", s.protect(s.stream))

	m.Handle("GET /api/v1/owed", s.protect(s.owed))
	m.Handle("POST /api/v1/receivables", s.protect(s.idempotent(s.createReceivable)))
	m.Handle("POST /api/v1/receivables/{id}/received", s.protect(s.idempotent(s.receivableReceived)))
	m.Handle("POST /api/v1/receivables/{id}/write-off", s.protect(s.idempotent(s.receivableWriteOff)))
	m.Handle("GET /api/v1/payments/{txn}/candidates", s.protect(s.paymentCandidates))
	m.Handle("POST /api/v1/links", s.protect(s.idempotent(s.createLink)))
	m.Handle("POST /api/v1/links/{id}/confirm", s.protect(s.idempotent(s.confirmLink)))
	m.Handle("POST /api/v1/links/{id}/reject", s.protect(s.idempotent(s.rejectLink)))
	m.Handle("DELETE /api/v1/links/{id}", s.protect(s.idempotent(s.deleteLink)))
	m.Handle("GET /api/v1/counterparties", s.protect(s.listCounterparties))
	m.Handle("POST /api/v1/counterparties", s.protect(s.idempotent(s.createCounterparty)))
	m.Handle("PATCH /api/v1/counterparties/{id}", s.protect(s.idempotent(s.patchCounterparty)))
	m.Handle("GET /api/v1/debug/match/{txn}", s.protect(s.debugMatch))
	m.Handle("GET /api/v1/transfers/asks", s.protect(s.transferAsks))
	m.Handle("POST /api/v1/transfers/asks/{txn}", s.protect(s.idempotent(s.answerTransferAsk)))
	m.Handle("POST /api/v1/transactions/{txn}/unpair-transfer", s.protect(s.idempotent(s.unpairTransfer)))

	m.Handle("GET /api/v1/review/queue", s.protect(s.reviewQueue))
	m.Handle("POST /api/v1/review/batch", s.protect(s.idempotent(s.reviewBatch)))
	m.Handle("POST /api/v1/review/{txn}/confirm", s.protect(s.idempotent(s.reviewConfirm)))
	m.Handle("POST /api/v1/review/{txn}/recategorize", s.protect(s.idempotent(s.reviewRecategorize)))
	m.Handle("GET /api/v1/categories/{id}/proposals", s.protect(s.categoryProposals))
	m.Handle("POST /api/v1/categories/{id}/move-merchants", s.protect(s.idempotent(s.moveMerchants)))

	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Unknown endpoint.")
	})
	m.HandleFunc("/", s.static)
}

func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	httpx.Respond(w, map[string]bool{"ok": true})
}

func (s *server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.Ready != nil {
		if err := s.Ready(r.Context()); err != nil {
			httpx.Fail(w, http.StatusServiceUnavailable, "not_ready", "Not ready.")
			return
		}
	}
	httpx.Respond(w, map[string]bool{"ok": true})
}

// metrics is reachable from this machine (a scraper on loopback) or by a
// signed-in owner, never anonymously from the network.
func (s *server) metrics(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Unknown endpoint.")
		return
	}
	// behind a proxy on this machine every request arrives from loopback, so the shortcut only applies without one
	if !netguard.IsLoopbackPeer(r) || s.Cfg.TrustProxy {
		ok := false
		if s.Auth != nil {
			var err error
			ok, err = s.Auth.Authenticate(r.Context(), s.token(r))
			ok = ok && err == nil
		}
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthenticated", "Please sign in to continue.")
			return
		}
	}
	s.Metrics.ServeHTTP(w, r)
}
