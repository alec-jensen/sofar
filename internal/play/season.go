package play

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
)

// Season is the month's recap in the grove's own terms. It has no amounts: counts and words only, so it is safe to share.
type Season struct {
	Month          string   `json:"month"`
	WeeksTended    int      `json:"weeks_tended"`
	AccuracyNow    int      `json:"accuracy_now"`    // percent of suggestions that matched, -1 if none
	AccuracyBefore int      `json:"accuracy_before"` // the month before
	GoalsAdvanced  int      `json:"goals_advanced"`
	Collected      int      `json:"receivables_collected"`
	Planted        int      `json:"pot_planted"`
	Wins           []string `json:"wins"`
	Next           string   `json:"next"`
	Lines          []string `json:"lines"`
}

func accPct(n, ok int) int {
	if n == 0 {
		return -1
	}
	return ok * 100 / n
}

// Season builds the recap of a month from what was settled.
func (s *Service) Season(ctx context.Context, ym civil.YearMonth) (Season, error) {
	out := Season{Month: ym.String(), Wins: []string{}, Lines: []string{}}
	first, last := ym.First(), ym.Last()
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM play_weeks WHERE closed AND tended AND week_start BETWEEN $1::date AND $2::date`, first.String(), last.String()).Scan(&out.WeeksTended)
	count := func(action string) int {
		var n int
		s.DB.QueryRowContext(ctx, `SELECT count(*) FROM play_xp_events WHERE action=$1 AND day BETWEEN $2::date AND $3::date`, action, first.String(), last.String()).Scan(&n)
		return n
	}
	out.GoalsAdvanced, out.Collected, out.Planted = count("goal"), count("receivable_collected"), count("allocate")
	t0 := time.Date(first.Y, first.M, 1, 0, 0, 0, 0, s.Home)
	t1 := t0.AddDate(0, 1, 0)
	n, ok, err := s.Repo.Accuracy(ctx, t0, t1)
	if err != nil {
		return out, err
	}
	pn, pok, err := s.Repo.Accuracy(ctx, t0.AddDate(0, -1, 0), t0)
	if err != nil {
		return out, err
	}
	out.AccuracyNow, out.AccuracyBefore = accPct(n, ok), accPct(pn, pok)
	rows, err := s.DB.QueryContext(ctx, `SELECT title FROM play_awards WHERE earned_on BETWEEN $1::date AND $2::date AND NOT secret ORDER BY earned_on, key`, first.String(), last.String())
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var title string
		rows.Scan(&title)
		out.Wins = append(out.Wins, title)
	}
	rows.Close()
	f, err := s.Repo.Facts(ctx, s.today())
	if err != nil {
		return out, err
	}
	switch {
	case f.PotUnallocated > 0:
		out.Next = Strings["season_next_pot"]
	case f.UnreviewedOld > 0:
		out.Next = Strings["season_next_queue"]
	case f.OverdueReceivables > 0:
		out.Next = Strings["season_next_owed"]
	default:
		out.Next = Strings["season_next_ok"]
	}
	plural := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	out.Lines = append(out.Lines, fmt.Sprintf("%d %s tended", out.WeeksTended, plural(out.WeeksTended, "week", "weeks")))
	if out.AccuracyNow >= 0 {
		line := fmt.Sprintf("sofar got %d percent of your suggestions right", out.AccuracyNow)
		if out.AccuracyBefore >= 0 && out.AccuracyNow != out.AccuracyBefore {
			line += fmt.Sprintf(", from %d percent the month before", out.AccuracyBefore)
		}
		out.Lines = append(out.Lines, line)
	}
	if out.GoalsAdvanced > 0 {
		out.Lines = append(out.Lines, fmt.Sprintf("you tended %d %s", out.GoalsAdvanced, plural(out.GoalsAdvanced, "goal", "goals")))
	}
	if out.Collected > 0 {
		out.Lines = append(out.Lines, fmt.Sprintf("you collected %d %s", out.Collected, plural(out.Collected, "receivable", "receivables")))
	}
	if out.Planted > 0 {
		out.Lines = append(out.Lines, fmt.Sprintf("you planted the uncategorized %d %s", out.Planted, plural(out.Planted, "time", "times")))
	}
	return out, nil
}

// SVG draws the season as an image with no amounts in it.
func (se Season) SVG() []byte {
	var b strings.Builder
	y := 70
	fmt.Fprintf(&b, `<text x="40" y="%d" fill="#16231b" font-size="32" font-weight="700">%s</text>`, y, html.EscapeString("your "+se.Month+" season"))
	for _, l := range se.Lines {
		y += 44
		fmt.Fprintf(&b, `<text x="40" y="%d" fill="#2f6b4a" font-size="22">%s</text>`, y, html.EscapeString(l))
	}
	for _, w := range se.Wins {
		y += 44
		fmt.Fprintf(&b, `<text x="40" y="%d" fill="#16231b" font-size="22">%s</text>`, y, html.EscapeString("earned: "+w))
	}
	y += 56
	fmt.Fprintf(&b, `<text x="40" y="%d" fill="#4a5a50" font-size="20">%s</text>`, y, html.EscapeString(se.Next))
	h := y + 40
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 720 %d" width="720" height="%d" role="img" aria-label="%s" font-family="system-ui, sans-serif"><rect width="720" height="%d" rx="24" fill="#f1f6ee"/>%s</svg>`, h, h, html.EscapeString("your "+se.Month+" season"), h, b.String()))
}
