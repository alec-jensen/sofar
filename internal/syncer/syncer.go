// Package syncer runs the SimpleFIN sync: scheduled pulls at about 06:00 and
// 18:00 home time, manual pulls with a cooldown and a daily cap, windows sized
// from what the bridge recommends, gap recovery, a patient backfill, per-account
// failure handling and a re-claim path when access dies (S15). Every request is
// paid for from the persisted token bucket, and every pull asks for pending items.
package syncer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/ingest"
	"github.com/alec-jensen/sofar/internal/jobs"
	"github.com/alec-jensen/sofar/internal/provider"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
)

// Job kinds.
const (
	ScheduledKind = "sync.scheduled"
	ManualKind    = "sync.manual"
)

var (
	// ErrNotConnected means there is no connection to sync.
	ErrNotConnected = errors.New("syncer: connect SimpleFIN first")
	// ErrCooldown means a manual sync was asked for too soon; NextAllowed says when.
	ErrCooldown = errors.New("syncer: a manual sync was run recently")
	// ErrDailyCap means the manual syncs for today are used.
	ErrDailyCap = errors.New("syncer: the manual syncs for today are used")
)

// Config holds the tunable settings (docs/config-defaults.md).
type Config struct {
	ManualCooldown time.Duration
	ManualPerDay   int
	DefaultWindow  int // days, until the bridge recommends another size
	GapOverlapDays int
	// BackfillWindowsPerRun bounds how much history one run walks back, so a deep backfill spreads over days.
	BackfillWindowsPerRun int
	// MaxBackfillWindows is a safety stop (about two years at 45 days).
	MaxBackfillWindows int
	// StaleAfter is how old the last good sync may get before the app calls the data stale.
	StaleAfter time.Duration
	// BackfillBudgetFloor is how many requests must remain before a backfill step may run.
	BackfillBudgetFloor int
}

// DefaultConfig is the shipped configuration.
func DefaultConfig() Config {
	return Config{ManualCooldown: time.Hour, ManualPerDay: 6, DefaultWindow: 45, GapOverlapDays: 7, BackfillWindowsPerRun: 2, MaxBackfillWindows: 16, StaleAfter: 48 * time.Hour, BackfillBudgetFloor: 8}
}

// Service syncs connections.
type Service struct {
	DB      *sql.DB
	Ingest  *ingest.Service
	Budget  *provider.Budget
	Box     *crypt.Box
	Allowed []string
	HTTP    *http.Client
	Home    *time.Location
	Now     func() time.Time
	Cfg     Config
	Log     zerolog.Logger
	// Notify tells the owner something (a push notification); nil means nobody is subscribed.
	Notify func(ctx context.Context, title, body string)
}

// New builds a Service.
func New(db *sql.DB, ing *ingest.Service, budget *provider.Budget, box *crypt.Box, allowed []string, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Ingest: ing, Budget: budget, Box: box, Allowed: allowed, Home: home, Now: time.Now, Cfg: DefaultConfig(), Log: zerolog.Nop()}
}

// Connection is a stored connection, never including its access URL.
type Connection struct {
	ID             string
	Status         string
	LastOK         *time.Time
	LastError      string
	WindowDays     int
	BackfillDone   bool
	BackfillCursor *civil.Date
	BridgeHost     string
	BudgetKey      string
	CreatedAt      time.Time
	sealed         []byte
}

func (s *Service) connections(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, id string) ([]Connection, error) {
	where := `WHERE deleted_at IS NULL`
	var args []any
	if id != "" {
		where += ` AND id::text=$1`
		args = append(args, id)
	}
	rs, err := q.QueryContext(ctx, `SELECT id, status, last_ok_at, last_error, window_days, backfill_done, backfill_cursor, bridge_host, budget_key, created_at, access_sealed FROM connections `+where+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Connection
	for rs.Next() {
		var c Connection
		var ok sql.NullTime
		var cur sql.NullTime
		if err = rs.Scan(&c.ID, &c.Status, &ok, &c.LastError, &c.WindowDays, &c.BackfillDone, &cur, &c.BridgeHost, &c.BudgetKey, &c.CreatedAt, &c.sealed); err != nil {
			return nil, err
		}
		if ok.Valid {
			c.LastOK = &ok.Time
		}
		if cur.Valid {
			d := civil.DateOf(cur.Time)
			c.BackfillCursor = &d
		}
		out = append(out, c)
	}
	return out, rs.Err()
}

// List returns the live connections.
func (s *Service) List(ctx context.Context) ([]Connection, error) {
	return s.connections(ctx, s.DB, "")
}

// Connect claims a setup token and stores the access URL encrypted. The first
// sync runs at once (a "claim" run), and the backfill starts on later runs.
func (s *Service) Connect(ctx context.Context, token string) (Connection, error) {
	access, err := simplefin.Claim(ctx, s.HTTP, s.Allowed, token)
	if err != nil {
		return Connection{}, err
	}
	u, err := simplefin.ParseAccessURL(access)
	if err != nil {
		return Connection{}, err
	}
	key := s.Box.MAC("budget", access)
	var id string
	if err = s.DB.QueryRowContext(ctx, `INSERT INTO connections (access_sealed, budget_key, bridge_host) VALUES ($1,$2,$3) RETURNING id`, []byte(s.Box.Seal(access)), key, u.Hostname()).Scan(&id); err != nil {
		return Connection{}, err
	}
	cs, err := s.connections(ctx, s.DB, id)
	if err != nil || len(cs) == 0 {
		return Connection{}, err
	}
	// a fresh claim replaces a dead one: accounts reconnect through institution, name and mask (S13)
	if _, err := s.Run(ctx, cs[0].ID, "claim", ""); err != nil {
		s.Log.Warn().Msg("the first sync after claiming did not finish; it will retry")
	}
	cs, _ = s.connections(ctx, s.DB, id)
	if len(cs) == 0 {
		return Connection{}, ErrNotConnected
	}
	return cs[0], nil
}

// Disconnect stops syncing a connection. History is kept: accounts are marked
// disconnected and their transactions still count (S13).
func (s *Service) Disconnect(ctx context.Context, id string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE connections SET deleted_at=now() WHERE id::text=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotConnected
	}
	if _, err = tx.ExecContext(ctx, `UPDATE accounts SET disconnected_at=now() WHERE connection_id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) client(c Connection) (*simplefin.Client, error) {
	access, err := s.Box.Unseal(string(c.sealed))
	if err != nil {
		return nil, errors.New("syncer: the stored connection could not be decrypted")
	}
	cl, err := simplefin.New(access, s.Allowed, s.HTTP)
	if err != nil {
		return nil, err
	}
	cl.Limiter, cl.Key = s.Budget, c.BudgetKey
	return cl, nil
}

// Slot is the scheduled slot a time belongs to: the 06:00 or 18:00 home-time slot most recently begun.
func Slot(now time.Time, home *time.Location) (key string, at time.Time) {
	local := now.In(home)
	d := civil.DateOf(local)
	for _, h := range []int{18, 6} {
		t := time.Date(d.Y, d.M, d.D, h, 0, 0, 0, home)
		if !local.Before(t) {
			return fmt.Sprintf("sync:%sT%02d", d, h), t
		}
	}
	y := d.AddDays(-1)
	return fmt.Sprintf("sync:%sT18", y), time.Date(y.Y, y.M, y.D, 18, 0, 0, 0, home)
}

// Periodic schedules the two daily pulls. After downtime it lists only the most
// recent missed slot, never a burst.
func Periodic() jobs.Periodic {
	return jobs.Periodic{
		Kind: ScheduledKind,
		NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
			key, at := Slot(now, home)
			return []jobs.Key{{Key: key, RunAt: at}}
		},
	}
}

// Handler runs a scheduled or manual sync job. The job key names the slot.
func Handler(s *Service) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		cs, err := s.List(ctx)
		if err != nil {
			return err
		}
		kind := "scheduled"
		if j.Kind == ManualKind {
			kind = "manual"
		}
		var firstErr error
		for _, c := range cs {
			if _, err := s.Run(ctx, c.ID, kind, j.Key); err != nil && firstErr == nil && !errors.Is(err, provider.ErrBudget) && !errors.Is(err, provider.ErrPaused) {
				firstErr = err
			}
		}
		return firstErr
	}
}

// ManualStatus says whether a manual sync is allowed now and when the next one will be.
type ManualStatus struct {
	Allowed     bool
	NextAllowed time.Time
	UsedToday   int
	Cap         int
}

// ManualStatus computes the cooldown and the daily cap from the sync runs.
func (s *Service) ManualStatus(ctx context.Context) (ManualStatus, error) {
	st := ManualStatus{Cap: s.Cfg.ManualPerDay}
	now := s.Now()
	var last sql.NullTime
	if err := s.DB.QueryRowContext(ctx, `SELECT max(started_at), count(*) FILTER (WHERE started_at > $1) FROM sync_runs WHERE kind='manual'`, now.Add(-24*time.Hour)).Scan(&last, &st.UsedToday); err != nil {
		return st, err
	}
	st.Allowed = true
	if last.Valid && now.Sub(last.Time) < s.Cfg.ManualCooldown {
		st.Allowed, st.NextAllowed = false, last.Time.Add(s.Cfg.ManualCooldown)
	}
	if st.UsedToday >= s.Cfg.ManualPerDay {
		st.Allowed = false
		var oldest time.Time
		s.DB.QueryRowContext(ctx, `SELECT min(started_at) FROM (SELECT started_at FROM sync_runs WHERE kind='manual' AND started_at > $1 ORDER BY started_at DESC LIMIT $2) x`, now.Add(-24*time.Hour), s.Cfg.ManualPerDay).Scan(&oldest)
		st.NextAllowed = oldest.Add(24 * time.Hour)
	}
	return st, nil
}

// Manual runs a sync now, within the cooldown and the daily cap.
func (s *Service) Manual(ctx context.Context) (RunResult, ManualStatus, error) {
	cs, err := s.List(ctx)
	if err != nil {
		return RunResult{}, ManualStatus{}, err
	}
	if len(cs) == 0 {
		return RunResult{}, ManualStatus{}, ErrNotConnected
	}
	st, err := s.ManualStatus(ctx)
	if err != nil {
		return RunResult{}, st, err
	}
	if !st.Allowed {
		if st.UsedToday >= st.Cap {
			return RunResult{}, st, ErrDailyCap
		}
		return RunResult{}, st, ErrCooldown
	}
	var out RunResult
	for _, c := range cs {
		r, err := s.Run(ctx, c.ID, "manual", "")
		out.Inserted += r.Inserted
		out.Updated += r.Updated
		if err != nil {
			st, _ = s.ManualStatus(ctx)
			return out, st, err
		}
	}
	st, _ = s.ManualStatus(ctx)
	return out, st, nil
}

// RunResult summarizes one run.
type RunResult struct {
	RunID    int64
	Inserted int
	Updated  int
	Requests int
	Errors   []provider.ProviderError
}

func (s *Service) windows(c Connection, now time.Time) (list []provider.Window, kindOfGap bool) {
	days := c.WindowDays
	if days <= 0 {
		days = s.Cfg.DefaultWindow
	}
	end := now.Add(24 * time.Hour)
	start := now.AddDate(0, 0, -(days - 1))
	if c.LastOK != nil {
		if s2 := c.LastOK.AddDate(0, 0, -s.Cfg.GapOverlapDays); s2.Before(start) {
			start = s2 // gap recovery: from the last success minus the overlap, chunked
			kindOfGap = true
		}
	}
	// chunk newest first, each at most the recommended size
	for hi := end; hi.After(start); {
		lo := hi.AddDate(0, 0, -days)
		if lo.Before(start) {
			lo = start
		}
		list = append(list, provider.Window{Start: lo, End: hi})
		hi = lo
	}
	return list, kindOfGap
}

// Run syncs one connection. kind is scheduled, manual, backfill or claim.
func (s *Service) Run(ctx context.Context, connID, kind, slot string) (RunResult, error) {
	var res RunResult
	cs, err := s.connections(ctx, s.DB, connID)
	if err != nil || len(cs) == 0 {
		return res, ErrNotConnected
	}
	c := cs[0]
	now := s.Now()
	if until, paused := s.Budget.PausedUntil(ctx, c.BudgetKey); paused {
		s.finish(ctx, 0, "paused until "+until.Format(time.RFC3339), nil)
		return res, provider.ErrPaused
	}
	if c.Status == "auth_failed" && kind != "claim" {
		return res, provider.ProviderError{Code: "auth", Kind: provider.KindAuth, Message: "the connection needs to be claimed again"}
	}
	var runID int64
	if err = s.DB.QueryRowContext(ctx, `INSERT INTO sync_runs (connection_id, kind, slot, started_at, requested_pending) VALUES ($1,$2,$3,$4,true) RETURNING id`, c.ID, kind, slot, now).Scan(&runID); err != nil {
		return res, err
	}
	res.RunID = runID
	cl, err := s.client(c)
	if err != nil {
		s.finish(ctx, runID, "error: could not open the connection", nil)
		return res, err
	}
	wins, gapRecovery := s.windows(c, now)
	if kind == "backfill" {
		wins = nil
	}
	var allErrs []provider.ProviderError
	var earliestSeen = map[string]civil.Date{}
	fail := func(err error) (RunResult, error) {
		res.Requests = cl.Requests
		s.afterFailure(ctx, c, runID, err, allErrs)
		return res, err
	}
	var ranWindow *provider.Window
	for i, w := range wins {
		b, err := cl.Transactions(ctx, w, nil)
		if err != nil {
			return fail(err)
		}
		allErrs = append(allErrs, b.Errors...)
		r, err := s.Ingest.Apply(ctx, b, ingest.Options{ConnectionID: c.ID, Window: w, FullWindow: true})
		if err != nil {
			return fail(err)
		}
		res.Inserted += r.Inserted + r.Posted
		res.Updated += r.Updated
		for _, ab := range b.Accounts {
			for _, t := range ab.Txns {
				if t.Pending {
					continue
				}
				d := civil.DateOf(t.Posted.In(s.Home))
				if cur, ok := earliestSeen[ab.Account.ProviderID]; !ok || d.Before(cur) {
					earliestSeen[ab.Account.ProviderID] = d
				}
			}
		}
		if i == 0 {
			w2 := w
			ranWindow = &w2
		}
	}
	// the bridge may recommend a different window size; honor it from the next run
	rec := 0
	for _, e := range allErrs {
		if e.Kind == provider.KindWindowWarning && e.RecommendedDays > 0 {
			rec = e.RecommendedDays
		}
	}
	if rec > 0 && rec != c.WindowDays {
		s.DB.ExecContext(ctx, `UPDATE connections SET window_days=$2 WHERE id=$1`, c.ID, max(7, rec))
		c.WindowDays = max(7, rec)
	}
	if gapRecovery && c.LastOK != nil {
		s.markGaps(ctx, c, earliestSeen)
	}
	if kind == "backfill" || kind == "scheduled" || kind == "manual" || kind == "claim" {
		if err := s.backfill(ctx, cl, &c, &res, &allErrs); err != nil {
			return fail(err)
		}
	}
	_ = ranWindow
	res.Requests = cl.Requests
	res.Errors = allErrs
	for _, e := range allErrs {
		if e.Kind == provider.KindQuota {
			if s.Notify != nil {
				s.Notify(ctx, "sofar", "the bank bridge asked us to slow down, so syncing is paused for a day")
			}
		}
	}
	errs, _ := json.Marshal(errorsJSON(allErrs))
	s.DB.ExecContext(ctx, `UPDATE sync_runs SET finished_at=now(), requests=$2, errlist=$3, result='ok', inserted=$4, updated=$5, window_start=$6, window_end=$7 WHERE id=$1`,
		runID, res.Requests, string(errs), res.Inserted, res.Updated, windowStart(wins), windowEnd(wins))
	s.DB.ExecContext(ctx, `UPDATE connections SET status='ok', last_ok_at=$2, last_error='' WHERE id=$1`, c.ID, now)
	return res, nil
}

func windowStart(w []provider.Window) any {
	if len(w) == 0 {
		return nil
	}
	return w[len(w)-1].Start
}

func windowEnd(w []provider.Window) any {
	if len(w) == 0 {
		return nil
	}
	return w[0].End
}

func errorsJSON(es []provider.ProviderError) []map[string]any {
	out := []map[string]any{}
	for _, e := range es {
		out = append(out, map[string]any{"code": e.Code, "kind": string(e.Kind), "conn_id": e.ConnID, "account_id": e.AccountID, "message": e.Message})
	}
	return out
}

func (s *Service) finish(ctx context.Context, runID int64, result string, errs []provider.ProviderError) {
	if runID == 0 {
		return
	}
	j, _ := json.Marshal(errorsJSON(errs))
	s.DB.ExecContext(ctx, `UPDATE sync_runs SET finished_at=now(), result=$2, errlist=$3 WHERE id=$1`, runID, result, string(j))
}

// afterFailure records a failed run and moves the connection into the right
// state: auth and subscription failures need the owner (a banner and a push).
func (s *Service) afterFailure(ctx context.Context, c Connection, runID int64, err error, errs []provider.ProviderError) {
	status, msg, notify := "", "the last sync failed", ""
	var pe provider.ProviderError
	switch {
	case errors.As(err, &pe) && pe.Kind == provider.KindAuth:
		status, msg = "auth_failed", "the bank bridge no longer accepts this connection: create a new setup token and connect again"
		notify = "sofar lost its connection to your bank bridge. open it to connect again"
	case errors.As(err, &pe) && pe.Kind == provider.KindSubscription:
		status, msg = "subscription", "the bank bridge subscription needs attention"
		notify = msg
	case errors.Is(err, provider.ErrBudget):
		msg = "the request budget for today is spent; syncing resumes tomorrow"
	case errors.Is(err, provider.ErrPaused):
		status, msg = "paused", "syncing is paused after a quota warning"
	}
	if status != "" {
		s.DB.ExecContext(ctx, `UPDATE connections SET status=$2, last_error=$3 WHERE id=$1`, c.ID, status, msg)
	} else {
		s.DB.ExecContext(ctx, `UPDATE connections SET last_error=$2 WHERE id=$1`, c.ID, msg)
	}
	s.finish(ctx, runID, "error: "+msg, errs)
	if notify != "" && s.Notify != nil {
		s.Notify(ctx, "sofar", notify)
	}
}

// markGaps records "data gap" for accounts whose recovery window came back
// empty before the bridge's history started (S15, S13).
func (s *Service) markGaps(ctx context.Context, c Connection, earliest map[string]civil.Date) {
	last := civil.DateOf(c.LastOK.In(s.Home))
	need := last.AddDays(-s.Cfg.GapOverlapDays)
	for providerID, first := range earliest {
		if first.DaysSince(need) > 3 { // the bridge's history starts later than where we left off
			s.DB.ExecContext(ctx, `INSERT INTO account_coverage (account_id, gap_from, gap_to)
				SELECT id, $2, $3 FROM accounts WHERE connection_id=$1 AND provider_account_id=$4
				ON CONFLICT (account_id) DO UPDATE SET gap_from=$2, gap_to=$3`, c.ID, last.String(), first.String(), providerID)
		}
	}
}

// backfill walks backward in windows until one comes back empty, a few windows
// per run so a deep backfill spreads over days within the request budget.
func (s *Service) backfill(ctx context.Context, cl *simplefin.Client, c *Connection, res *RunResult, errs *[]provider.ProviderError) error {
	if c.BackfillDone {
		return nil
	}
	days := c.WindowDays
	if days <= 0 {
		days = s.Cfg.DefaultWindow
	}
	cursor := s.Now().AddDate(0, 0, -(days - 1))
	if c.BackfillCursor != nil {
		cursor = time.Date(c.BackfillCursor.Y, c.BackfillCursor.M, c.BackfillCursor.D, 0, 0, 0, 0, time.UTC)
	}
	for step := 0; step < s.Cfg.BackfillWindowsPerRun; step++ {
		if rem, err := s.Budget.Remaining(ctx, c.BudgetKey); err != nil || rem <= s.Cfg.BackfillBudgetFloor {
			return nil // never spend the daily budget on history
		}
		w := provider.Window{Start: cursor.AddDate(0, 0, -days), End: cursor}
		b, err := cl.Transactions(ctx, w, nil)
		if err != nil {
			if errors.Is(err, provider.ErrBudget) || errors.Is(err, provider.ErrPaused) {
				return nil
			}
			return err
		}
		*errs = append(*errs, b.Errors...)
		found := 0
		for _, ab := range b.Accounts {
			found += len(ab.Txns)
		}
		if found > 0 {
			r, err := s.Ingest.Apply(ctx, b, ingest.Options{ConnectionID: c.ID, Window: w, FullWindow: false})
			if err != nil {
				return err
			}
			res.Inserted += r.Inserted
		}
		cursor = w.Start
		d := civil.DateOf(cursor)
		c.BackfillCursor = &d
		done := found == 0 || step+1 >= s.Cfg.MaxBackfillWindows
		if _, err = s.DB.ExecContext(ctx, `UPDATE connections SET backfill_cursor=$2, backfill_done=$3 WHERE id=$1`, c.ID, cursor, done); err != nil {
			return err
		}
		if done {
			c.BackfillDone = true
			return nil
		}
	}
	return nil
}

// Stale reports whether the data is older than the staleness threshold.
func (s *Service) Stale(ctx context.Context) (bool, error) {
	var last sql.NullTime
	if err := s.DB.QueryRowContext(ctx, `SELECT max(last_ok_at) FROM connections WHERE deleted_at IS NULL`).Scan(&last); err != nil {
		return false, err
	}
	return last.Valid && s.Now().Sub(last.Time) > s.Cfg.StaleAfter, nil
}
