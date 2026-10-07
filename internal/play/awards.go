package play

import (
	"fmt"
	"strings"

	"github.com/alec-jensen/sofar/internal/civil"
)

// AwardDef is one badge. Evidence is a sentence with one %s for the month it was earned. Awards are
// earned from real events, kept forever, and never negative.
type AwardDef struct {
	Key      string
	Family   string // habit, teaching, money, clean_books, collector, explorer, seasons, secret
	Title    string
	Evidence string
	Secret   bool
	Earned   func(f AwardFacts) bool
}

// AwardFacts is what awards are judged on.
type AwardFacts struct {
	Counters Counters
	Facts    Facts
	State    State
	Accuracy int // percent over the last 30 days, with at least FluencyMinLabels labels, else -1
	EFCover  int
}

// FluencyMinLabels is how many suggested labels the last 30 days need before accuracy tiers mean anything.
const FluencyMinLabels = 20

var awardList = []AwardDef{
	{Key: "habit_weeks_1", Family: "habit", Title: "first tended week", Evidence: "earned %s: your first tended week", Earned: func(f AwardFacts) bool { return f.State.TendedWeeks >= 1 }},
	{Key: "habit_weeks_4", Family: "habit", Title: "four tended weeks", Evidence: "earned %s: four tended weeks", Earned: func(f AwardFacts) bool { return f.State.TendedWeeks >= 4 }},
	{Key: "habit_weeks_12", Family: "habit", Title: "twelve tended weeks", Evidence: "earned %s: twelve tended weeks", Earned: func(f AwardFacts) bool { return f.State.TendedWeeks >= 12 }},
	{Key: "habit_weeks_26", Family: "habit", Title: "half a year tended", Evidence: "earned %s: twenty-six tended weeks", Earned: func(f AwardFacts) bool { return f.State.TendedWeeks >= 26 }},
	{Key: "habit_weeks_52", Family: "habit", Title: "a year tended", Evidence: "earned %s: fifty-two tended weeks", Earned: func(f AwardFacts) bool { return f.State.TendedWeeks >= 52 }},
	{Key: "habit_streak_4", Family: "habit", Title: "a four week run", Evidence: "earned %s: four tended weeks in a row", Earned: func(f AwardFacts) bool { return f.State.Longest >= 4 }},
	{Key: "habit_streak_12", Family: "habit", Title: "a twelve week run", Evidence: "earned %s: twelve tended weeks in a row", Earned: func(f AwardFacts) bool { return f.State.Longest >= 12 }},
	{Key: "habit_streak_26", Family: "habit", Title: "a half year run", Evidence: "earned %s: twenty-six tended weeks in a row", Earned: func(f AwardFacts) bool { return f.State.Longest >= 26 }},

	{Key: "teach_first", Family: "teaching", Title: "first merchant taught", Evidence: "earned %s: you taught sofar its first merchant", Earned: func(f AwardFacts) bool { return f.Counters.MerchantsTaught >= 1 }},
	{Key: "teach_caught_100", Family: "teaching", Title: "a hundred mistakes caught", Evidence: "earned %s: you corrected sofar a hundred times", Earned: func(f AwardFacts) bool { return f.Counters.MistakesCaught >= 100 }},
	{Key: "fluency_getting", Family: "teaching", Title: "getting to know you", Evidence: "earned %s: sofar got 70 percent of your last month right", Earned: func(f AwardFacts) bool { return f.Accuracy >= 70 }},
	{Key: "fluency_good", Family: "teaching", Title: "knows you well", Evidence: "earned %s: sofar got 85 percent of your last month right", Earned: func(f AwardFacts) bool { return f.Accuracy >= 85 }},
	{Key: "fluency_fluent", Family: "teaching", Title: "fluent", Evidence: "earned %s: sofar got 90 percent of your last month right", Earned: func(f AwardFacts) bool { return f.Accuracy >= 90 }},
	{Key: "fluency_native", Family: "teaching", Title: "native", Evidence: "earned %s: sofar got 95 percent of your last month right", Earned: func(f AwardFacts) bool { return f.Accuracy >= 95 }},

	{Key: "money_goal_done", Family: "money", Title: "first goal reached", Evidence: "earned %s: your first goal reached 100 percent", Earned: func(f AwardFacts) bool { return f.Counters.GoalsCompleted >= 1 }},
	{Key: "money_ef_1", Family: "money", Title: "a month of cover", Evidence: "earned %s: your emergency fund covers a month", Earned: func(f AwardFacts) bool { return f.EFCover >= 1 }},
	{Key: "money_ef_3", Family: "money", Title: "three months of cover", Evidence: "earned %s: your emergency fund covers three months", Earned: func(f AwardFacts) bool { return f.EFCover >= 3 }},
	{Key: "money_ef_6", Family: "money", Title: "six months of cover", Evidence: "earned %s: your emergency fund covers six months", Earned: func(f AwardFacts) bool { return f.EFCover >= 6 }},

	{Key: "collector_first", Family: "collector", Title: "first collected", Evidence: "earned %s: you collected your first receivable", Earned: func(f AwardFacts) bool { return f.Counters.ReceivablesCollected >= 1 }},

	{Key: "explorer_import", Family: "explorer", Title: "brought your history", Evidence: "earned %s: you imported your first file", Earned: func(f AwardFacts) bool { return f.Counters.Imports >= 1 }},
	{Key: "explorer_link", Family: "explorer", Title: "paid back", Evidence: "earned %s: you linked your first reimbursement", Earned: func(f AwardFacts) bool { return f.Counters.LinksMade >= 1 }},

	{Key: "seasons_year", Family: "seasons", Title: "a full year", Evidence: "earned %s: a full year of data in sofar", Earned: func(f AwardFacts) bool { return f.Counters.DataDays >= 365 }},

	{Key: "secret_double_charge", Family: "secret", Title: "caught a double charge", Evidence: "earned %s: you caught a double charge", Secret: true, Earned: func(f AwardFacts) bool { return f.Counters.DuplicatesCaught >= 1 }},
}

// AwardDefs lists every badge.
var AwardDefs = awardList

// CleanBooksMaxHiddenPct is the hidden share above which "clean books" is withheld, silently.
const CleanBooksMaxHiddenPct = 15

// CleanBooks says whether a finished month earns the clean books badge: every transaction reviewed, no
// drift, and not an unusual share hidden (hiding things to chase the badge is not tidying).
func CleanBooks(m MonthHealth) bool {
	if m.Txns < 10 || m.Unreviewed > 0 || m.Drift {
		return false
	}
	return m.Hidden*100 <= (m.Txns+m.Hidden)*CleanBooksMaxHiddenPct
}

// EvidenceText fills an award's sentence with the month it was earned, like "oct 2026".
func EvidenceText(def, month string) string {
	return fmt.Sprintf(def, month)
}

// MonthLabel is "oct 2026".
func MonthLabel(d civil.Date) string {
	return monthName(d) + " " + fmt.Sprint(d.Y)
}

func monthName(d civil.Date) string {
	return strings.ToLower([]string{"", "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}[int(d.M)])
}
