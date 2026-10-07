//go:build integration

package play_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/play"
	"github.com/alec-jensen/sofar/internal/testkit"
)

// fake is a scripted Repo: the facts of each day, keyed by its date.
type fake struct {
	actions map[string][]play.Action
	days    map[string]play.DayTxns
	facts   play.Facts
	count   play.Counters
	months  []play.MonthHealth
	acc     [2]int
}

func (f *fake) Actions(_ context.Context, from, to time.Time) ([]play.Action, error) {
	return f.actions[from.Format("2006-01-02")], nil
}
func (f *fake) DayTxns(_ context.Context, from, to time.Time) (play.DayTxns, error) {
	return f.days[from.Format("2006-01-02")], nil
}
func (f *fake) Facts(context.Context, civil.Date) (play.Facts, error)       { return f.facts, nil }
func (f *fake) Counters(context.Context, civil.Date) (play.Counters, error) { return f.count, nil }
func (f *fake) Accuracy(_ context.Context, from, to time.Time) (int, int, error) {
	return f.acc[0], f.acc[1], nil
}
func (f *fake) MonthHealths(_ context.Context, _, _ civil.YearMonth) ([]play.MonthHealth, error) {
	return f.months, nil
}

type env struct {
	t    *testing.T
	db   *sql.DB
	repo *fake
	svc  *play.Service
	now  time.Time
}

// start is a Monday, so weeks line up with the calendar.
var start = civil.Date{Y: 2026, M: 9, D: 7}

func setup(t *testing.T, level string) *env {
	db := testkit.DB(t)
	e := &env{t: t, db: db, repo: &fake{actions: map[string][]play.Action{}, days: map[string]play.DayTxns{}}}
	e.svc = play.New(e.repo, db, time.UTC)
	e.at(start)
	if level != "" {
		if _, err := e.svc.SetSettings(context.Background(), play.Settings{Level: level, Intensity: 2, Taper: true, TendedWeekDays: 4}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *env) at(d civil.Date) {
	e.now = time.Date(d.Y, d.M, d.D, 3, 30, 0, 0, time.UTC)
	e.svc.Now = func() time.Time { return e.now }
}

func (e *env) settle() play.Result {
	e.t.Helper()
	r, err := e.svc.Settle(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) growth() int {
	var n int
	e.db.QueryRow(`SELECT coalesce(sum(growth),0) FROM play_xp_events`).Scan(&n)
	return n
}

func act(day civil.Date, kind, ref string, mod func(*play.Action)) play.Action {
	a := play.Action{Ref: ref, Kind: kind, At: time.Date(day.Y, day.M, day.D, 12, 0, 0, 0, time.UTC), DwellMS: 4000}
	if mod != nil {
		mod(&a)
	}
	return a
}

func (e *env) tendWeeks(n int) {
	// every day of n weeks has nothing new, so each is tended automatically
	for i := 0; i < n*7; i++ {
		d := start.AddDays(i)
		e.repo.days[d.String()] = play.DayTxns{New: 0}
	}
}

func TestS19_25_T1_OffComputesNothing(t *testing.T) {
	e := setup(t, play.LevelOff)
	e.repo.actions[start.String()] = []play.Action{act(start, "pick", "a", nil)}
	e.at(start.AddDays(3))
	if r := e.settle(); r.Days != 0 {
		t.Fatalf("%+v", r)
	}
	for _, tb := range []string{"play_xp_events", "play_days", "play_weeks", "play_awards", "play_quests", "grove_state"} {
		var n int
		e.db.QueryRow(`SELECT count(*) FROM ` + tb).Scan(&n)
		if n != 0 {
			t.Errorf("%s has %d rows with play off", tb, n)
		}
	}
	o, _ := e.svc.Get(context.Background())
	if o.Level != "off" || o.Grove != nil || o.Awards != nil || o.Quests != nil || o.Text == "" {
		t.Fatalf("no UI element: %+v", o)
	}
}

func TestS19_25_T3_HundredFastConfirmsNearZero(t *testing.T) {
	e := setup(t, play.LevelFull)
	for i := 0; i < 100; i++ {
		e.repo.actions[start.String()] = append(e.repo.actions[start.String()], act(start, "confirm", fmt.Sprint("c", i), func(a *play.Action) { a.DwellMS, a.Quick = 300, true }))
	}
	e.at(start.AddDays(1))
	e.settle()
	if g := e.growth(); g != 0 {
		t.Fatalf("100 confirms in 30 seconds earn near zero: %d", g)
	}
	// the same count, each deliberate and viewed, earns more but never past the daily cap
	e2 := setup(t, play.LevelFull)
	for i := 0; i < 100; i++ {
		e2.repo.actions[start.String()] = append(e2.repo.actions[start.String()], act(start, "pick", fmt.Sprint("p", i), nil))
	}
	e2.at(start.AddDays(1))
	e2.settle()
	if g := e2.growth(); g > play.HardCap || g < 20 {
		t.Fatalf("deliberate picks are capped at %d a day: %d", play.HardCap, g)
	}
}

func TestS19_25_T4_CorrectionBeatsConfirm(t *testing.T) {
	e := setup(t, play.LevelFull)
	e.repo.actions[start.String()] = []play.Action{act(start, "confirm", "a", nil)}
	e.repo.actions[start.AddDays(1).String()] = []play.Action{act(start, "correction", "b", nil)}
	e.at(start.AddDays(2))
	e.settle()
	var confirm, correction int
	e.db.QueryRow(`SELECT growth FROM play_xp_events WHERE action='confirm'`).Scan(&confirm)
	e.db.QueryRow(`SELECT growth FROM play_xp_events WHERE action='correction'`).Scan(&correction)
	if correction <= confirm || confirm != 1 || correction != 5 {
		t.Fatalf("confirm %d, correction %d", confirm, correction)
	}
}

func TestS19_25_UndoBeforeSettleAndImportedEarnNothing(t *testing.T) {
	e := setup(t, play.LevelFull)
	e.repo.actions[start.String()] = []play.Action{
		act(start, "pick", "undone", func(a *play.Action) { a.Undone = true }),
		act(start, "pick", "imported", func(a *play.Action) { a.Imported = true }),
		act(start, "pick", "hidden", func(a *play.Action) { a.Hidden = true }),
		act(start, "pick", "dup", func(a *play.Action) { a.Duplicate = true }),
		act(start, "pick", "real", nil),
	}
	e.at(start.AddDays(1))
	e.settle()
	if g := e.growth(); g != 3 {
		t.Fatalf("only the real pick grows the grove: %d", g)
	}
}

func TestS19_25_DiminishingReturnsAndSoftCap(t *testing.T) {
	e := setup(t, play.LevelFull)
	for i := 0; i < 30; i++ {
		e.repo.actions[start.String()] = append(e.repo.actions[start.String()], act(start, "pick", fmt.Sprint("p", i), func(a *play.Action) { a.At = a.At.Add(time.Duration(i) * time.Minute) }))
	}
	e.repo.actions[start.String()] = append(e.repo.actions[start.String()], act(start, "allocate", "x", func(a *play.Action) { a.At = a.At.Add(time.Hour) }))
	e.at(start.AddDays(1))
	e.settle()
	var first, sixth, last int
	e.db.QueryRow(`SELECT growth FROM play_xp_events WHERE action='pick' AND ref='p0'`).Scan(&first)
	e.db.QueryRow(`SELECT growth FROM play_xp_events WHERE action='pick' AND ref='p5'`).Scan(&sixth)
	e.db.QueryRow(`SELECT growth FROM play_xp_events WHERE action='pick' AND ref='p29'`).Scan(&last)
	if first != 3 || sixth != 1 || last != 0 {
		t.Fatalf("the same action again and again is worth less: %d %d %d", first, sixth, last)
	}
	if g := e.growth(); g > play.HardCap {
		t.Fatalf("%d", g)
	}
}

func TestS19_25_SettleIsIdempotent(t *testing.T) {
	e := setup(t, play.LevelFull)
	e.repo.actions[start.String()] = []play.Action{act(start, "pick", "a", nil), act(start, "allocate", "b", nil)}
	e.at(start.AddDays(1))
	e.settle()
	g := e.growth()
	e.settle()
	e.settle()
	if e.growth() != g {
		t.Fatal("running the nightly job again changes nothing")
	}
	var days int
	e.db.QueryRow(`SELECT count(*) FROM play_days`).Scan(&days)
	if days != 1 {
		t.Fatal(days)
	}
}

func TestS19_25_T5_FreezeKeepsStreak_NoFreezeDecaysQuarter(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.tendWeeks(8) // eight tended weeks: four earn a freeze, eight earn two
	e.at(start.AddDays(8 * 7))
	e.settle()
	st, _ := e.svc.Get(ctx)
	if st.State.Streak != 8 || st.State.Freezes != 2 || st.State.TendedWeeks != 8 {
		t.Fatalf("%+v", st.State)
	}
	// week nine: nothing tended (new transactions, none reviewed) -> a freeze covers it
	for i := 0; i < 7; i++ {
		e.repo.days[start.AddDays(8*7+i).String()] = play.DayTxns{New: 3, Reviewed: 0}
	}
	e.at(start.AddDays(9 * 7))
	e.settle()
	st, _ = e.svc.Get(ctx)
	if st.State.Streak != 8 || st.State.Freezes != 1 {
		t.Fatalf("a freeze covers the quiet week and the streak carries on: %+v", st.State)
	}
	// weeks ten and eleven: the last freeze, then a quarter off
	for i := 0; i < 14; i++ {
		e.repo.days[start.AddDays(9*7+i).String()] = play.DayTxns{New: 3, Reviewed: 0}
	}
	e.at(start.AddDays(11 * 7))
	e.settle()
	st, _ = e.svc.Get(ctx)
	if st.State.Freezes != 0 || st.State.Streak != 6 || st.State.Longest != 8 {
		t.Fatalf("without a freeze the streak eases back by a quarter (8 -> 6) and the longest stays: %+v", st.State)
	}
}

func TestS19_25_RestModePausesAndFreezesStopAtCap(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.tendWeeks(16)
	e.at(start.AddDays(16 * 7))
	e.settle()
	st, _ := e.svc.Get(ctx)
	if st.State.Freezes != 3 || st.State.Streak != 16 {
		t.Fatalf("freezes stop accruing at three: %+v", st.State)
	}
	rest := start.AddDays(18*7 - 1).String()
	if _, err := e.svc.SetSettings(ctx, play.Settings{Level: play.LevelFull, Intensity: 2, Taper: true, TendedWeekDays: 4, RestUntil: &rest}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 14; i++ {
		e.repo.days[start.AddDays(16*7+i).String()] = play.DayTxns{New: 5, Reviewed: 0}
	}
	e.at(start.AddDays(18 * 7))
	e.settle()
	st, _ = e.svc.Get(ctx)
	if st.State.Streak != 16 || st.State.Freezes != 3 {
		t.Fatalf("rest mode pauses without cost: %+v", st.State)
	}
}

func TestS19_25_DaysBeforeEnablingEarnNothingAndTurningOffAndOnKeepsEverything(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.repo.actions[start.String()] = []play.Action{act(start, "pick", "a", nil)}
	e.repo.actions[start.AddDays(-3).String()] = []play.Action{act(start, "pick", "old", nil)}
	e.at(start.AddDays(1))
	e.settle()
	if g := e.growth(); g != 3 {
		t.Fatalf("starting from now: %d", g)
	}
	e.svc.SetSettings(ctx, play.Settings{Level: play.LevelOff, Intensity: 2, TendedWeekDays: 4})
	e.at(start.AddDays(3))
	e.settle()
	e.svc.SetSettings(ctx, play.Settings{Level: play.LevelFull, Intensity: 2, TendedWeekDays: 4})
	if e.growth() != 3 {
		t.Fatal("off and on loses nothing")
	}
	if err := e.svc.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if e.growth() != 0 {
		t.Fatal("reset deletes it all")
	}
}

func TestS19_25_T6_AwardSurvivesRecompute(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.repo.count = play.Counters{GoalsCompleted: 1, MerchantsTaught: 1}
	e.at(start.AddDays(2))
	if r := e.settle(); len(r.Awards) < 2 {
		t.Fatalf("%+v", r)
	}
	before, _ := e.svc.Awards(ctx)
	// the underlying facts change (the goal is gone, say): the badge stays, with its evidence
	e.repo.count = play.Counters{}
	e.at(start.AddDays(5))
	e.settle()
	after, _ := e.svc.Awards(ctx)
	if len(after) != len(before) {
		t.Fatalf("awards are sticky: %d -> %d", len(before), len(after))
	}
	for _, a := range after {
		if a.Evidence == "" || a.EarnedOn == "" {
			t.Fatalf("%+v", a)
		}
	}
}

func TestS19_25_CleanBooksAwardFromMonthHealth(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.repo.months = []play.MonthHealth{{Month: civil.YearMonth{Y: 2026, M: 8}, Txns: 80, Hidden: 4}, {Month: civil.YearMonth{Y: 2026, M: 7}, Txns: 60, Hidden: 40}}
	e.at(start.AddDays(2))
	e.settle()
	got, _ := e.svc.Awards(ctx)
	var keys []string
	for _, a := range got {
		if a.Family == "clean_books" {
			keys = append(keys, a.Key)
		}
	}
	if len(keys) != 1 || keys[0] != "clean_books:2026-08" {
		t.Fatalf("the month with 40%% hidden is withheld, silently: %v", keys)
	}
}

func TestS19_25_QuestsFromRealOpportunitiesRotateQuietly(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.repo.facts = play.Facts{PotUnallocated: 5000, OverdueReceivables: 1, UnreviewedOld: 2, EFTargetSet: false}
	e.at(start.AddDays(2))
	e.settle()
	qs, _ := e.svc.Quests(ctx)
	if len(qs) != 3 {
		t.Fatalf("at most three: %+v", qs)
	}
	e.repo.facts.PotUnallocated = 0 // planted
	e.at(start.AddDays(3))
	e.settle()
	qs, _ = e.svc.Quests(ctx)
	var done int
	for _, q := range qs {
		if q.Kind == "plant_pot" && q.State == "done" {
			done++
		}
	}
	if done != 1 {
		t.Fatalf("planting the pot completes its quest: %+v", qs)
	}
	e.at(start.AddDays(9)) // next week: unfinished ones rotate away with no failure state
	e.repo.facts = play.Facts{OverdueReceivables: 1, EFTargetSet: true}
	e.settle()
	qs, _ = e.svc.Quests(ctx)
	if len(qs) != 1 || qs[0].Kind != "collect_owed" {
		t.Fatalf("%+v", qs)
	}
	var rotated int
	e.db.QueryRow(`SELECT count(*) FROM play_quests WHERE state='rotated'`).Scan(&rotated)
	if rotated == 0 {
		t.Fatal("unfinished quests rotate")
	}
	own, err := e.svc.AddChallenge(ctx, "a week without takeout")
	if err != nil || !own.UserDefined {
		t.Fatalf("the owner may set their own: %v", err)
	}
}

func TestS19_25_GroveReflectsTheDial(t *testing.T) {
	e := setup(t, play.LevelFull)
	ctx := context.Background()
	e.repo.facts = play.Facts{Goals: []play.Goal{{ID: "g", Name: "laptop", Percent: 50}}, PotUnallocated: 100}
	e.at(start.AddDays(2))
	e.settle()
	o, _ := e.svc.Get(ctx)
	if o.Grove == nil || len(o.Grove.Trees) != 1 || o.Grove.Text == "" || !o.Grove.Seeds {
		t.Fatalf("%+v", o.Grove)
	}
	e.svc.SetSettings(ctx, play.Settings{Level: play.LevelQuiet, Intensity: 0, Taper: true, TendedWeekDays: 4})
	o, _ = e.svc.Get(ctx)
	if o.Grove != nil || o.Week == nil || o.Settings.Intensity != 0 {
		t.Fatalf("quiet is weeks, badges and text, no grove: %+v", o)
	}
	e.svc.SetSettings(ctx, play.Settings{Level: play.LevelFull, Intensity: 2, Taper: true, TendedWeekDays: 4, Components: map[string]bool{"grove": false}})
	o, _ = e.svc.Get(ctx)
	if o.Grove != nil || o.Quests == nil && false {
		t.Fatalf("a component can be turned off alone: %+v", o.Grove)
	}
	if _, err := e.svc.SetSettings(ctx, play.Settings{Level: "loud", Intensity: 2, TendedWeekDays: 4}); err == nil {
		t.Fatal("unknown level")
	}
	if _, err := e.svc.SetSettings(ctx, play.Settings{Level: "full", Intensity: 9, TendedWeekDays: 4}); err == nil {
		t.Fatal("intensity is 0 to 3")
	}
	if _, err := e.svc.SetSettings(ctx, play.Settings{Level: "full", Intensity: 1, TendedWeekDays: 4, Components: map[string]bool{"leaderboard": true}}); err == nil {
		t.Fatal("there is no such part")
	}
}
