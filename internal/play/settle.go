package play

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
)

// ErrInvalid means a bad request.
var ErrInvalid = errors.New("play: invalid request")

// Service settles and reads the grove.
type Service struct {
	Repo Repo
	DB   *sql.DB // the play_* tables only
	Home *time.Location
	Now  func() time.Time
}

// New builds a Service.
func New(repo Repo, db *sql.DB, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{Repo: repo, DB: db, Home: home, Now: time.Now}
}

// Settings are the owner's dial.
type Settings struct {
	Level          string          `json:"level"`
	EnabledOn      *string         `json:"enabled_on"`
	Components     map[string]bool `json:"components"`
	Intensity      int             `json:"intensity"`
	Taper          bool            `json:"taper"`
	Notifications  bool            `json:"notifications"`
	TendedWeekDays int             `json:"tended_week_days"`
	RestUntil      *string         `json:"rest_until"`
}

// State is the streak ledger.
type State struct {
	Streak      int    `json:"streak"`
	Longest     int    `json:"longest"`
	Freezes     int    `json:"freezes"`
	TendedWeeks int    `json:"tended_weeks"`
	SinceFreeze int    `json:"-"`
	SettledTo   string `json:"settled_through"`
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// GetSettings reads the dial; a fresh install is full with nothing earned yet.
func (s *Service) GetSettings(ctx context.Context) (Settings, error) {
	var st Settings
	var comp []byte
	var en, rest sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT level, to_char(enabled_on,'YYYY-MM-DD'), components, intensity, taper, notifications, tended_week_days, to_char(rest_until,'YYYY-MM-DD') FROM play_settings WHERE id=1`).
		Scan(&st.Level, &en, &comp, &st.Intensity, &st.Taper, &st.Notifications, &st.TendedWeekDays, &rest)
	if errors.Is(err, sql.ErrNoRows) {
		st = Settings{Level: LevelFull, Intensity: 2, Taper: true, TendedWeekDays: 4,
			Components: map[string]bool{"grove": true, "growth": true, "quests": true, "badges": true, "streaks": true, "celebrations": true, "haptics": true, "recap": true}}
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if en.Valid {
		st.EnabledOn = &en.String
	}
	if rest.Valid {
		st.RestUntil = &rest.String
	}
	json.Unmarshal(comp, &st.Components)
	return st, nil
}

// SetSettings stores the dial. Turning play on for the first time starts it from today; turning it off and on
// again loses nothing, and earlier days that were off earn nothing.
func (s *Service) SetSettings(ctx context.Context, in Settings) (Settings, error) {
	switch in.Level {
	case LevelOff, LevelQuiet, LevelFull:
	default:
		return in, fmt.Errorf("%w: the level is off, quiet or full", ErrInvalid)
	}
	if in.Intensity < 0 || in.Intensity > 3 || in.TendedWeekDays < 1 || in.TendedWeekDays > 7 {
		return in, fmt.Errorf("%w: intensity is 0 to 3 and a tended week is 1 to 7 days", ErrInvalid)
	}
	cur, err := s.GetSettings(ctx)
	if err != nil {
		return in, err
	}
	known := map[string]bool{"grove": true, "growth": true, "quests": true, "badges": true, "streaks": true, "celebrations": true, "haptics": true, "recap": true}
	comp := map[string]bool{}
	for k := range known {
		comp[k] = true
		if v, ok := in.Components[k]; ok {
			comp[k] = v
		}
	}
	for k := range in.Components {
		if !known[k] {
			return in, fmt.Errorf("%w: %q is not a part of the grove", ErrInvalid, k)
		}
	}
	enabled := cur.EnabledOn
	if in.Level != LevelOff && enabled == nil {
		t := s.today().String()
		enabled = &t
	}
	var rest any
	if in.RestUntil != nil && *in.RestUntil != "" {
		if _, err := civil.ParseDate(*in.RestUntil); err != nil {
			return in, fmt.Errorf("%w: the rest date looks like 2026-10-05", ErrInvalid)
		}
		rest = *in.RestUntil
	}
	raw, _ := json.Marshal(comp)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO play_settings (id, level, enabled_on, components, intensity, taper, notifications, tended_week_days, rest_until)
		VALUES (1,$1,$2::date,$3,$4,$5,$6,$7,$8::date)
		ON CONFLICT (id) DO UPDATE SET level=EXCLUDED.level, enabled_on=EXCLUDED.enabled_on, components=EXCLUDED.components, intensity=EXCLUDED.intensity,
		  taper=EXCLUDED.taper, notifications=EXCLUDED.notifications, tended_week_days=EXCLUDED.tended_week_days, rest_until=EXCLUDED.rest_until, updated_at=now()`,
		in.Level, enabled, raw, in.Intensity, in.Taper, in.Notifications, in.TendedWeekDays, rest)
	if err != nil {
		return in, err
	}
	if in.Level != LevelOff && cur.EnabledOn == nil {
		if err = s.captureBaseline(ctx); err != nil {
			return in, err
		}
	}
	return s.GetSettings(ctx)
}

// captureBaseline remembers what the counters read when the grove was first turned on, so badges are for what happens
// from then on. The owner can ask for the earlier ones once (Backfill).
func (s *Service) captureBaseline(ctx context.Context) error {
	c, err := s.Repo.Counters(ctx, s.today())
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(c)
	_, err = s.DB.ExecContext(ctx, `UPDATE play_settings SET baseline=$1, backfilled_on=NULL WHERE id=1`, raw)
	return err
}

// ErrBackfilled means the one-time backfill was already done (or the grove is off).
var ErrBackfilled = errors.New("play: the badges for earlier achievements were already added, or the grove is off")

// Backfill grants the badges for things done before the grove was turned on. Badges only, never growth, and only once.
func (s *Service) Backfill(ctx context.Context) ([]string, error) {
	set, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	if set.Level == LevelOff || set.EnabledOn == nil {
		return nil, ErrBackfilled
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE play_settings SET backfilled_on=$1::date WHERE id=1 AND backfilled_on IS NULL`, s.today().String())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrBackfilled
	}
	return s.settleAwards(ctx, s.today())
}

// backfillAvailable says whether the grove was turned on with earlier achievements on record that no badge covers yet.
func (s *Service) backfillAvailable(ctx context.Context) bool {
	var raw []byte
	var back sql.NullString
	if s.DB.QueryRowContext(ctx, `SELECT baseline, to_char(backfilled_on,'YYYY-MM-DD') FROM play_settings WHERE id=1`).Scan(&raw, &back) != nil || back.Valid || len(raw) == 0 {
		return false
	}
	var b Counters
	if json.Unmarshal(raw, &b) != nil {
		return false
	}
	return b.MerchantsTaught+b.MistakesCaught+b.GoalsCompleted+b.ReceivablesCollected+b.DuplicatesCaught+b.LinksMade+b.Imports > 0
}

// awardCounters are the counters badges are judged on: what happened since the grove was turned on, or everything
// after a backfill. A grove turned on before baselines existed counts everything, as it always did.
func (s *Service) awardCounters(ctx context.Context, c Counters) (Counters, bool, error) {
	var raw []byte
	var back sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT baseline, to_char(backfilled_on,'YYYY-MM-DD') FROM play_settings WHERE id=1`).Scan(&raw, &back)
	if errors.Is(err, sql.ErrNoRows) {
		return c, true, nil
	}
	if err != nil {
		return c, true, err
	}
	if back.Valid || len(raw) == 0 {
		return c, true, nil
	}
	var b Counters
	if json.Unmarshal(raw, &b) != nil {
		return c, true, nil
	}
	c.MerchantsTaught -= b.MerchantsTaught
	c.MistakesCaught -= b.MistakesCaught
	c.GoalsCompleted -= b.GoalsCompleted
	c.ReceivablesCollected -= b.ReceivablesCollected
	c.DuplicatesCaught -= b.DuplicatesCaught
	c.LinksMade -= b.LinksMade
	c.Imports -= b.Imports
	return c, false, nil
}

// Reset deletes every piece of play data (the settings stay).
func (s *Service) Reset(ctx context.Context) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"grove_state", "play_quests", "play_awards", "play_weeks", "play_days", "play_xp_events", "play_state"} {
		if _, err = tx.ExecContext(ctx, `DELETE FROM `+t); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE play_settings SET enabled_on=$1::date, rest_until=NULL WHERE id=1`, s.today().String()); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.captureBaseline(ctx)
}

func (s *Service) loadState(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (State, error) {
	var st State
	var through sql.NullString
	err := q.QueryRowContext(ctx, `SELECT streak, longest, freezes, tended_weeks_total, since_freeze, to_char(settled_through,'YYYY-MM-DD') FROM play_state WHERE id=1`).
		Scan(&st.Streak, &st.Longest, &st.Freezes, &st.TendedWeeks, &st.SinceFreeze, &through)
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, nil
	}
	if through.Valid {
		st.SettledTo = through.String
	}
	return st, err
}

// weekStart is the Monday of a date's week, in home time.
func weekStart(d civil.Date) civil.Date {
	off := (int(d.Weekday()) + 6) % 7
	return d.AddDays(-off)
}

// dayBounds are the instants a home-time calendar day starts and ends (DST safe: built from the calendar date).
func (s *Service) dayBounds(d civil.Date) (time.Time, time.Time) {
	start := time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, s.Home)
	n := d.AddDays(1)
	return start, time.Date(n.Y, n.M, n.D, 0, 0, 0, 0, s.Home)
}

// Result says what a settle did.
type Result struct {
	Days   int
	Growth int
	Awards []string
}

// Settle is the nightly job: it settles every finished day since the last settle (never today), closes the weeks
// that ended, and refreshes awards, quests and the grove. It is idempotent: running it twice changes nothing.
// With the level off it does nothing at all.
func (s *Service) Settle(ctx context.Context) (Result, error) {
	var res Result
	set, err := s.GetSettings(ctx)
	if err != nil || set.Level == LevelOff || set.EnabledOn == nil {
		return res, err
	}
	enabled, _ := civil.ParseDate(*set.EnabledOn)
	today := s.today()
	st, err := s.loadState(ctx, s.DB)
	if err != nil {
		return res, err
	}
	from := enabled
	if st.SettledTo != "" {
		d, _ := civil.ParseDate(st.SettledTo)
		from = d.AddDays(1)
	}
	if from.Before(enabled) {
		from = enabled
	}
	for d := from; d.Before(today); d = d.AddDays(1) {
		g, err := s.settleDay(ctx, d, set)
		if err != nil {
			return res, err
		}
		res.Days++
		res.Growth += g
	}
	yesterday := today.AddDays(-1)
	if !yesterday.Before(enabled) {
		if _, err = s.DB.ExecContext(ctx, `INSERT INTO play_state (id, settled_through) VALUES (1, $1::date) ON CONFLICT (id) DO UPDATE SET settled_through=GREATEST(play_state.settled_through, EXCLUDED.settled_through)`, yesterday.String()); err != nil {
			return res, err
		}
	}
	if err = s.closeWeeks(ctx, set, enabled, yesterday); err != nil {
		return res, err
	}
	if res.Awards, err = s.settleAwards(ctx, today); err != nil {
		return res, err
	}
	if err = s.settleQuests(ctx, today, set); err != nil {
		return res, err
	}
	return res, s.refreshGrove(ctx, today)
}

type scored struct {
	a    Action
	base int
}

// settleDay turns one finished day into growth and a tended-or-not verdict.
func (s *Service) settleDay(ctx context.Context, day civil.Date, set Settings) (int, error) {
	from, to := s.dayBounds(day)
	acts, err := s.Repo.Actions(ctx, from, to)
	if err != nil {
		return 0, err
	}
	var items []scored
	for _, a := range acts {
		if a.Imported || a.Hidden || a.Duplicate || a.Undone {
			continue // earns nothing, and nothing is said about it
		}
		base := Growth[a.Kind]
		if a.Kind == "confirm" && (a.Quick || a.DwellMS < 1500) {
			base = 0 // a confirm under 1.5 seconds, or in a rapid streak, earns nothing and is never accused
		}
		if a.Quick && a.Kind != "confirm" {
			base = 0
		}
		items = append(items, scored{a, base})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].a.At.Equal(items[j].a.At) {
			return items[i].a.At.Before(items[j].a.At)
		}
		return items[i].a.Ref < items[j].a.Ref
	})
	seen := map[string]int{}
	var running, total int
	deliberate := 0
	for _, it := range items {
		n := seen[it.a.Kind]
		seen[it.a.Kind]++
		if Deliberate[it.a.Kind] && it.base > 0 {
			deliberate++
		}
		mult := 100
		switch {
		case n >= 15:
			mult = 25
		case n >= 5:
			mult = 50
		}
		growth := it.base * mult / 100
		// the soft cap halves what comes after 40; nothing after 60
		switch {
		case running >= HardCap:
			growth = 0
		case running >= SoftCap:
			growth /= 2
		}
		if running+growth > HardCap {
			growth = HardCap - running
		}
		running += growth
		total += growth
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO play_xp_events (day, action, ref, base, growth) VALUES ($1::date,$2,$3,$4,$5) ON CONFLICT (day, action, ref) DO NOTHING`,
			day.String(), it.a.Kind, it.a.Ref, it.base, growth); err != nil {
			return 0, err
		}
	}
	dt, err := s.Repo.DayTxns(ctx, from, to)
	if err != nil {
		return 0, err
	}
	tended := dt.New == 0 || dt.Reviewed >= dt.New || deliberate >= 5
	_, err = s.DB.ExecContext(ctx, `INSERT INTO play_days (day, new_txns, reviewed, deliberate, tended) VALUES ($1::date,$2,$3,$4,$5)
		ON CONFLICT (day) DO UPDATE SET new_txns=EXCLUDED.new_txns, reviewed=EXCLUDED.reviewed, deliberate=EXCLUDED.deliberate, tended=EXCLUDED.tended`,
		day.String(), dt.New, dt.Reviewed, deliberate, tended)
	return total, err
}

// closeWeeks settles the weeks that have ended: a tended week adds to the streak (and earns a freeze every four);
// a quiet week is covered by a freeze, or eases the streak back by a quarter. Rest mode pauses without cost.
func (s *Service) closeWeeks(ctx context.Context, set Settings, enabled, through civil.Date) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT day, tended FROM play_days ORDER BY day`)
	if err != nil {
		return err
	}
	type wk struct{ tended int }
	weeks := map[civil.Date]*wk{}
	var first civil.Date
	for rows.Next() {
		var d sql.NullTime
		var t bool
		if err = rows.Scan(&d, &t); err != nil {
			rows.Close()
			return err
		}
		ws := weekStart(civil.DateOf(d.Time))
		if weeks[ws] == nil {
			weeks[ws] = &wk{}
			if first.IsZero() || ws.Before(first) {
				first = ws
			}
		}
		if t {
			weeks[ws].tended++
		}
	}
	rows.Close()
	if first.IsZero() {
		return nil
	}
	st, err := s.loadState(ctx, s.DB)
	if err != nil {
		return err
	}
	var rest civil.Date
	if set.RestUntil != nil {
		rest, _ = civil.ParseDate(*set.RestUntil)
	}
	done := map[civil.Date]bool{}
	cr, err := s.DB.QueryContext(ctx, `SELECT week_start FROM play_weeks WHERE closed`)
	if err != nil {
		return err
	}
	for cr.Next() {
		var d sql.NullTime
		cr.Scan(&d)
		done[civil.DateOf(d.Time)] = true
	}
	cr.Close()
	for ws := first; ; ws = ws.AddDays(7) {
		end := ws.AddDays(6)
		if end.After(through) {
			break
		}
		if done[ws] {
			continue
		}
		w := weeks[ws]
		count := 0
		if w != nil {
			count = w.tended
		}
		tended := count >= set.TendedWeekDays
		isRest := !rest.IsZero() && !rest.Before(ws)
		frozen := false
		// a week that began before play was switched on is not judged: there is no fair way to count it
		partial := ws.Before(enabled)
		switch {
		case partial || isRest:
		case tended:
			st.Streak++
			st.TendedWeeks++
			st.SinceFreeze++
			if st.Streak > st.Longest {
				st.Longest = st.Streak
			}
			if st.SinceFreeze >= 4 && st.Freezes < 3 {
				st.Freezes++
				st.SinceFreeze = 0
			}
		case st.Freezes > 0:
			st.Freezes--
			frozen = true
		default:
			st.Streak -= st.Streak / 4
		}
		if _, err = s.DB.ExecContext(ctx, `INSERT INTO play_weeks (week_start, tended_days, tended, rest, frozen, closed, streak_after) VALUES ($1::date,$2,$3,$4,$5,true,$6)
			ON CONFLICT (week_start) DO UPDATE SET tended_days=EXCLUDED.tended_days, tended=EXCLUDED.tended, rest=EXCLUDED.rest, frozen=EXCLUDED.frozen, closed=true, streak_after=EXCLUDED.streak_after`,
			ws.String(), count, tended, isRest, frozen, st.Streak); err != nil {
			return err
		}
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO play_state (id, streak, longest, freezes, tended_weeks_total, since_freeze) VALUES (1,$1,$2,$3,$4,$5)
		ON CONFLICT (id) DO UPDATE SET streak=EXCLUDED.streak, longest=EXCLUDED.longest, freezes=EXCLUDED.freezes, tended_weeks_total=EXCLUDED.tended_weeks_total, since_freeze=EXCLUDED.since_freeze`,
		st.Streak, st.Longest, st.Freezes, st.TendedWeeks, st.SinceFreeze)
	return err
}

// settleAwards grants the badges whose conditions now hold. Awards are sticky: once earned they stay, with their evidence.
func (s *Service) settleAwards(ctx context.Context, today civil.Date) ([]string, error) {
	st, err := s.loadState(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	c, err := s.Repo.Counters(ctx, today)
	if err != nil {
		return nil, err
	}
	c, everything, err := s.awardCounters(ctx, c)
	if err != nil {
		return nil, err
	}
	f, err := s.Repo.Facts(ctx, today)
	if err != nil {
		return nil, err
	}
	af := AwardFacts{Counters: c, Facts: f, State: st, Accuracy: -1, EFCover: f.EFCoverMonths}
	if c.LabelsLast30 >= FluencyMinLabels {
		af.Accuracy = c.AcceptedLast30 * 100 / c.LabelsLast30
	}
	var got []string
	grant := func(key, family, title, evidence string, secret bool, detail any) error {
		raw, _ := json.Marshal(detail)
		res, err := s.DB.ExecContext(ctx, `INSERT INTO play_awards (key, family, title, evidence, detail, secret, earned_on) VALUES ($1,$2,$3,$4,$5,$6,$7::date) ON CONFLICT (key) DO NOTHING`,
			key, family, title, evidence, raw, secret, today.String())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			got = append(got, key)
		}
		return nil
	}
	label := MonthLabel(today)
	for _, d := range AwardDefs {
		if d.Earned(af) {
			if err = grant(d.Key, d.Family, d.Title, EvidenceText(d.Evidence, label), d.Secret, map[string]any{"counters": c}); err != nil {
				return nil, err
			}
		}
	}
	// clean books, for each finished month that qualifies
	firstMonth := today.Month().AddMonths(-12)
	if !everything {
		if set, serr := s.GetSettings(ctx); serr == nil && set.EnabledOn != nil {
			if en, perr := civil.ParseDate(*set.EnabledOn); perr == nil && firstMonth.Before(en.Month().Next()) {
				firstMonth = en.Month().Next() // only months that finished after the grove was turned on
			}
		}
	}
	months, err := s.Repo.MonthHealths(ctx, firstMonth, today.Month().Prev())
	if err != nil {
		return nil, err
	}
	for _, m := range months {
		if CleanBooks(m) {
			if err = grant("clean_books:"+m.Month.String(), "clean_books", "clean books", "earned "+label+": every transaction in "+m.Month.String()+" was reviewed, with no drift", false, m); err != nil {
				return nil, err
			}
		}
	}
	return got, nil
}

// Export returns every piece of play data, for the full export and backup (M11): the dial, growth, days, weeks,
// the streak ledger, awards with their evidence, and quests.
func (s *Service) Export(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	set, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	out["settings"] = set
	for name, q := range map[string]string{
		"growth": `SELECT to_char(day,'YYYY-MM-DD') AS day, action, ref, base, growth FROM play_xp_events ORDER BY id`,
		"days":   `SELECT to_char(day,'YYYY-MM-DD') AS day, new_txns, reviewed, deliberate, tended FROM play_days ORDER BY day`,
		"weeks":  `SELECT to_char(week_start,'YYYY-MM-DD') AS week_start, tended_days, tended, rest, frozen, closed, streak_after FROM play_weeks ORDER BY week_start`,
		"awards": `SELECT key, family, title, evidence, secret, to_char(earned_on,'YYYY-MM-DD') AS earned_on FROM play_awards ORDER BY key`,
		"quests": `SELECT to_char(week_start,'YYYY-MM-DD') AS week_start, kind, title, state, user_defined FROM play_quests ORDER BY week_start, kind`,
	} {
		rows, err := s.DB.QueryContext(ctx, `SELECT coalesce(json_agg(t), '[]'::json) FROM (`+q+`) t`)
		if err != nil {
			return nil, err
		}
		var raw []byte
		if rows.Next() {
			rows.Scan(&raw)
		}
		rows.Close()
		out[name] = json.RawMessage(raw)
	}
	st, err := s.loadState(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	out["streak"] = st
	return out, nil
}
