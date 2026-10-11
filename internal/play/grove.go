package play

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
)

// ---- quests ----

// Quest is one thing on this week's board.
type Quest struct {
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	State       string  `json:"state"`
	DoneOn      *string `json:"done_on"`
	UserDefined bool    `json:"user_defined"`
}

// opportunities lists the quest kinds the current state offers, most useful first. They come from what is
// really there to do, and never ask the owner to spend less.
func opportunities(f Facts, c Counters) []string {
	var out []string
	if f.PotUnallocated > 0 {
		out = append(out, "plant_pot")
	}
	if f.OverdueReceivables > 0 {
		out = append(out, "collect_owed")
	}
	if f.UnresolvedDrift > 0 {
		out = append(out, "close_gap")
	}
	if f.UnreviewedOld > 0 {
		out = append(out, "clear_queue")
	}
	if f.NewMerchants >= 5 {
		out = append(out, "teach_merchants")
	}
	if !f.EFTargetSet {
		out = append(out, "ef_target")
	}
	if f.UncountedPayers > 0 {
		out = append(out, "name_payers")
	}
	if f.PossibleMistakes > 0 {
		out = append(out, "bug_hunt")
	}
	if f.Subscriptions > 0 {
		out = append(out, "look_subs")
	}
	return out
}

// stillOpen says whether the opportunity behind a quest is still there.
func stillOpen(kind string, f Facts) bool {
	switch kind {
	case "plant_pot":
		return f.PotUnallocated > 0
	case "collect_owed":
		return f.OverdueReceivables > 0
	case "close_gap":
		return f.UnresolvedDrift > 0
	case "clear_queue":
		return f.UnreviewedOld > 0
	case "teach_merchants":
		return f.NewMerchants >= 5
	case "ef_target":
		return !f.EFTargetSet
	case "name_payers":
		return f.UncountedPayers > 0
	case "bug_hunt":
		return f.PossibleMistakes > 0
	}
	return true
}

// settleQuests keeps up to three quests for this week. An unfinished quest from an earlier week rotates away
// without comment; one whose opportunity has gone is done.
func (s *Service) settleQuests(ctx context.Context, today civil.Date, set Settings) error {
	if !set.Components["quests"] {
		return nil
	}
	week := weekStart(today)
	if _, err := s.DB.ExecContext(ctx, `UPDATE play_quests SET state='rotated' WHERE week_start < $1::date AND state='open' AND NOT user_defined`, week.String()); err != nil {
		return err
	}
	f, err := s.Repo.Facts(ctx, today)
	if err != nil {
		return err
	}
	c, err := s.Repo.Counters(ctx, today)
	if err != nil {
		return err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT kind, state FROM play_quests WHERE week_start=$1::date`, week.String())
	if err != nil {
		return err
	}
	have := map[string]string{}
	for rows.Next() {
		var k, st string
		rows.Scan(&k, &st)
		have[k] = st
	}
	rows.Close()
	for k, st := range have {
		if st == "open" && !stillOpen(k, f) {
			if _, err = s.DB.ExecContext(ctx, `UPDATE play_quests SET state='done', done_on=$2::date WHERE week_start=$1::date AND kind=$3`, week.String(), today.String(), k); err != nil {
				return err
			}
		}
	}
	for _, k := range opportunities(f, c) {
		if len(have) >= 3 {
			break
		}
		if _, ok := have[k]; ok {
			continue
		}
		have[k] = "open"
		if _, err = s.DB.ExecContext(ctx, `INSERT INTO play_quests (week_start, kind, title) VALUES ($1::date,$2,$3) ON CONFLICT DO NOTHING`, week.String(), k, QuestTitles[k]); err != nil {
			return err
		}
	}
	return nil
}

// AddChallenge records the owner's own challenge for the week. The app never suggests restriction; the owner may.
func (s *Service) AddChallenge(ctx context.Context, title string) (Quest, error) {
	if len(title) < 1 || len(title) > 80 {
		return Quest{}, fmt.Errorf("%w: a challenge is 1 to 80 characters", ErrInvalid)
	}
	week := weekStart(s.today())
	kind := fmt.Sprintf("own:%d", s.Now().UnixNano())
	_, err := s.DB.ExecContext(ctx, `INSERT INTO play_quests (week_start, kind, title, user_defined) VALUES ($1::date,$2,$3,true)`, week.String(), kind, title)
	return Quest{Kind: kind, Title: title, State: "open", UserDefined: true}, err
}

// CompleteChallenge marks the owner's own challenge done.
func (s *Service) CompleteChallenge(ctx context.Context, kind string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE play_quests SET state='done', done_on=$2::date WHERE kind=$1 AND user_defined`, kind, s.today().String())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Quests returns this week's board.
func (s *Service) Quests(ctx context.Context) ([]Quest, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT kind, title, state, to_char(done_on,'YYYY-MM-DD'), user_defined FROM play_quests WHERE week_start=$1::date AND state <> 'rotated' ORDER BY user_defined, kind`, weekStart(s.today()).String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Quest{}
	for rows.Next() {
		var q Quest
		var done sql.NullString
		if err = rows.Scan(&q.Kind, &q.Title, &q.State, &done, &q.UserDefined); err != nil {
			return nil, err
		}
		if done.Valid {
			q.DoneOn = &done.String
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// ---- fluency ----

// Fluency says how well the engine knows the owner, from the real metrics. It never rewards speed.
type Fluency struct {
	Tier        string `json:"tier"`
	Text        string `json:"text"`
	Accuracy    int    `json:"first_pass_accuracy"` // percent, -1 while there are too few labels
	KnownVolume int    `json:"known_merchant_volume_pct"`
	Caught      int    `json:"caught"`
	AvgReviewMS int    `json:"avg_review_ms"` // informational only, never a target
}

// FluencyOf maps the counters to a tier: learning below 70, getting it 70 to 85, good 85 to 90, fluent 90 to 95, native 95 and up.
func FluencyOf(c Counters) Fluency {
	f := Fluency{Accuracy: -1, KnownVolume: c.KnownVolumePct, Caught: c.MistakesCaught, AvgReviewMS: c.AvgReviewMS, Tier: "learning", Text: Strings["fluency_learning"]}
	if c.LabelsLast30 >= FluencyMinLabels {
		f.Accuracy = c.AcceptedLast30 * 100 / c.LabelsLast30
		switch a := f.Accuracy; {
		case a >= 95:
			f.Tier, f.Text = "native", Strings["fluency_native"]
		case a >= 90:
			f.Tier, f.Text = "fluent", Strings["fluency_fluent"]
		case a >= 85:
			f.Tier, f.Text = "good", Strings["fluency_good"]
		case a >= 70:
			f.Tier, f.Text = "getting", Strings["fluency_getting"]
		}
	}
	return f
}

// ---- the grove ----

// Tree is a goal in the grove.
type Tree struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Percent int    `json:"percent"`
	Stage   string `json:"stage"` // sprout, growing, mature, pruned, retired, wild
	Plaque  string `json:"plaque,omitempty"`
}

// Grove is the derived picture: everything here is computed from real state, so it cannot be faked.
type Grove struct {
	Season      string `json:"season"`
	Health      string `json:"health"` // the fluency tier
	Level       int    `json:"level"`
	LevelName   string `json:"level_name"`
	Growth      int    `json:"growth"`
	NextLevelAt int    `json:"next_level_at"`
	Ring        int    `json:"growth_ring"` // tended weeks on the oldest tree
	Trees       []Tree `json:"trees"`
	Greenhouse  struct {
		Percent   int  `json:"percent"`
		Months    int  `json:"months_cover"`
		Regrowing bool `json:"regrowing"`
	} `json:"greenhouse"`
	Flowers  int    `json:"flower_patch_pct"`
	Beds     []Bed  `json:"seed_beds"`
	Hedge    int    `json:"hedge"`
	Seeds    bool   `json:"seeds_waiting"`
	Sprouts  int    `json:"sprouts"`
	Clearing *int   `json:"clearing_pct"`
	Text     string `json:"description"`
}

func seasonOf(m time.Month) string {
	switch m {
	case time.December, time.January, time.February:
		return "winter"
	case time.March, time.April, time.May:
		return "spring"
	case time.June, time.July, time.August:
		return "summer"
	}
	return "autumn"
}

// BuildGrove draws the grove from facts. Pure.
func BuildGrove(f Facts, c Counters, st State, xp int, today civil.Date) Grove {
	g := Grove{Season: seasonOf(today.M), Growth: xp, Ring: st.TendedWeeks, Trees: []Tree{}, Beds: f.Beds, Hedge: f.Subscriptions, Seeds: f.PotUnallocated > 0, Sprouts: f.Receivables, Clearing: f.DebtPercent}
	if g.Beds == nil {
		g.Beds = []Bed{}
	}
	g.Level, g.NextLevelAt = LevelFor(xp)
	g.LevelName = LevelNames[g.Level]
	g.Health = FluencyOf(c).Tier
	for _, goal := range f.Goals {
		t := Tree{ID: goal.ID, Name: goal.Name, Percent: goal.Percent, Stage: "growing"}
		switch {
		case goal.Abandoned:
			t.Stage = "wild"
		case goal.Retired:
			t.Stage = "retired"
		case goal.Done:
			t.Stage, t.Plaque = "mature", goal.Name
		case goal.Borrowed:
			t.Stage = "pruned" // neutral, never shown as a failure
		case goal.Percent < 15:
			t.Stage = "sprout"
		}
		g.Trees = append(g.Trees, t)
	}
	sort.SliceStable(g.Trees, func(i, j int) bool { return g.Trees[i].Percent > g.Trees[j].Percent })
	g.Greenhouse.Percent, g.Greenhouse.Months, g.Greenhouse.Regrowing = f.EFPercent, f.EFCoverMonths, f.EFRegrowing
	if f.DiscretionaryOf > 0 {
		g.Flowers = int(int64(f.Discretionary) * 100 / int64(f.DiscretionaryOf))
		if g.Flowers < 0 {
			g.Flowers = 0
		}
		if g.Flowers > 100 {
			g.Flowers = 100
		}
	}
	g.Text = describe(g)
	return g
}

// describe is the screen-reader text of the grove; it states the same things the picture shows.
func describe(g Grove) string {
	s := fmt.Sprintf("it is %s in the grove. level %d, %s.", g.Season, g.Level+1, g.LevelName)
	if n := len(g.Trees); n > 0 {
		s += fmt.Sprintf(" %d %s growing", n, plural(n, "tree", "trees"))
		var mature int
		for _, t := range g.Trees {
			if t.Stage == "mature" {
				mature++
			}
		}
		if mature > 0 {
			s += fmt.Sprintf(", %d fully grown", mature)
		}
		s += "."
	}
	if g.Greenhouse.Percent > 0 {
		s += fmt.Sprintf(" the greenhouse is %d percent full", g.Greenhouse.Percent)
		if g.Greenhouse.Regrowing {
			s += ", " + Strings["regrowing"]
		}
		s += "."
	}
	if g.Seeds {
		s += " seeds are waiting to be planted."
	}
	if g.Sprouts > 0 {
		s += fmt.Sprintf(" %d %s waiting to bloom.", g.Sprouts, plural(g.Sprouts, "sprout is", "sprouts are"))
	}
	if g.Ring > 0 {
		s += fmt.Sprintf(" the oldest tree has %d growth %s.", g.Ring, plural(g.Ring, "ring", "rings"))
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// totalGrowth sums every settled day.
func (s *Service) totalGrowth(ctx context.Context) (int, error) {
	var xp int
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce(sum(growth),0) FROM play_xp_events`).Scan(&xp)
	return xp, err
}

func (s *Service) refreshGrove(ctx context.Context, today civil.Date) error {
	g, err := s.buildGrove(ctx, today)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(g)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO grove_state (id, state) VALUES (1,$1) ON CONFLICT (id) DO UPDATE SET state=EXCLUDED.state, computed_at=now()`, raw)
	return err
}

func (s *Service) buildGrove(ctx context.Context, today civil.Date) (Grove, error) {
	f, err := s.Repo.Facts(ctx, today)
	if err != nil {
		return Grove{}, err
	}
	c, err := s.Repo.Counters(ctx, today)
	if err != nil {
		return Grove{}, err
	}
	st, err := s.loadState(ctx, s.DB)
	if err != nil {
		return Grove{}, err
	}
	xp, err := s.totalGrowth(ctx)
	if err != nil {
		return Grove{}, err
	}
	return BuildGrove(f, c, st, xp, today), nil
}

// Award is a badge as shown.
type Award struct {
	Key      string `json:"key"`
	Family   string `json:"family"`
	Title    string `json:"title"`
	Evidence string `json:"evidence"`
	EarnedOn string `json:"earned_on"`
	Secret   bool   `json:"secret"`
}

// Awards lists what has been earned. Secret ones show only once earned.
func (s *Service) Awards(ctx context.Context) ([]Award, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, family, title, evidence, to_char(earned_on,'YYYY-MM-DD'), secret FROM play_awards ORDER BY earned_on DESC, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Award{}
	for rows.Next() {
		var a Award
		if err = rows.Scan(&a.Key, &a.Family, &a.Title, &a.Evidence, &a.EarnedOn, &a.Secret); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Overview is everything the grove screen needs. With play off it is just the flag.
type Overview struct {
	Level    string   `json:"level"`
	Settings Settings `json:"settings"`
	Growth   int      `json:"growth,omitempty"`
	State    *State   `json:"streak,omitempty"`
	Week     *WeekNow `json:"week,omitempty"`
	Quests   []Quest  `json:"quests,omitempty"`
	Awards   []Award  `json:"awards,omitempty"`
	Fluency  *Fluency `json:"fluency,omitempty"`
	Grove    *Grove   `json:"grove,omitempty"`
	Text     string   `json:"text,omitempty"`
	// BackfillAvailable is true when there are earlier achievements the owner could still ask to be given badges for.
	BackfillAvailable bool `json:"backfill_available,omitempty"`
}

// WeekNow is this week so far.
type WeekNow struct {
	Start      string `json:"start"`
	TendedDays int    `json:"tended_days"`
	Needed     int    `json:"needed"`
	Resting    bool   `json:"resting"`
	Text       string `json:"text"`
}

// Get returns the grove for the screen, shaped by the dial: off returns nothing but the flag, quiet leaves out
// the grove and celebrations, and each component can be turned off on its own.
func (s *Service) Get(ctx context.Context) (Overview, error) {
	set, err := s.GetSettings(ctx)
	if err != nil {
		return Overview{}, err
	}
	o := Overview{Level: set.Level, Settings: set}
	if set.Level == LevelOff {
		o.Text = Strings["grove_off"]
		return o, nil
	}
	o.BackfillAvailable = s.backfillAvailable(ctx)
	today := s.today()
	if set.Components["growth"] {
		if o.Growth, err = s.totalGrowth(ctx); err != nil {
			return o, err
		}
	}
	st, err := s.loadState(ctx, s.DB)
	if err != nil {
		return o, err
	}
	if set.Components["streaks"] {
		o.State = &st
		w := &WeekNow{Start: weekStart(today).String(), Needed: set.TendedWeekDays}
		s.DB.QueryRowContext(ctx, `SELECT count(*) FROM play_days WHERE tended AND day >= $1::date AND day <= $2::date`, w.Start, today.String()).Scan(&w.TendedDays)
		if set.RestUntil != nil {
			if r, err := civil.ParseDate(*set.RestUntil); err == nil && !r.Before(today) {
				w.Resting, w.Text = true, Strings["rest_on"]
			}
		}
		if w.Text == "" {
			w.Text = Strings["week_open"]
			if w.TendedDays >= w.Needed {
				w.Text = Strings["week_tended"]
			}
		}
		o.Week = w
	}
	if set.Components["quests"] {
		if o.Quests, err = s.Quests(ctx); err != nil {
			return o, err
		}
	}
	if set.Components["badges"] {
		if o.Awards, err = s.Awards(ctx); err != nil {
			return o, err
		}
	}
	c, err := s.Repo.Counters(ctx, today)
	if err != nil {
		return o, err
	}
	fl := FluencyOf(c)
	o.Fluency = &fl
	if set.Level == LevelFull && set.Components["grove"] {
		g, err := s.buildGrove(ctx, today)
		if err != nil {
			return o, err
		}
		o.Grove = &g
	}
	return o, nil
}
