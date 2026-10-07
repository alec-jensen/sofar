// Package play is the grove (S19.25): a calm garden derived from real state, with growth, forgiving weekly
// streaks, quests, sticky awards and an intensity dial. It is a skin over the truth. It reads the ledger,
// events and snapshots through the read-only Repo below, writes only its own play_* tables, never changes a
// budget number and never gates a feature. Core imports only money, civil and budget (checked by archtest).
package play

import (
	"context"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
)

// Levels of the dial.
const (
	LevelOff   = "off"
	LevelQuiet = "quiet"
	LevelFull  = "full"
)

// Growth values per action (S19.25 table; tunable defaults, also in docs/config-defaults.md).
var Growth = map[string]int{
	"pick":                 3,
	"confirm":              1,
	"correction":           5,
	"scope":                2,
	"teach_merchant":       5,
	"batch":                2,
	"allocate":             10,
	"goal":                 5,
	"ef_target":            10,
	"resolve_overspend":    5,
	"link_confirm":         5,
	"drift":                10,
	"deposit":              2,
	"receivable_collected": 8,
	"recurring_marked":     5,
	"cancel_verified":      15,
}

// Deliberate says which actions count toward the five decisions that tend a day.
var Deliberate = map[string]bool{"pick": true, "correction": true, "teach_merchant": true, "scope": true}

// Daily growth limits: full value up to SoftCap, half value up to HardCap, then nothing.
const (
	SoftCap = 40
	HardCap = 60
)

// LevelThresholds are cumulative growth for each level in LevelNames.
var LevelThresholds = []int{0, 100, 300, 700, 1500, 3000, 6000, 12000, 24000, 48000}

// LevelFor returns the level index and the growth needed for the next one (0 at the top).
func LevelFor(xp int) (level int, next int) {
	for i, t := range LevelThresholds {
		if xp >= t {
			level = i
		}
	}
	if level+1 < len(LevelThresholds) {
		next = LevelThresholds[level+1]
	}
	return level, next
}

// Action is one settled thing the owner did that can earn growth. The Repo reports facts only.
type Action struct {
	Ref       string // unique within a day for the action kind
	Kind      string // a key of Growth
	At        time.Time
	DwellMS   int
	Quick     bool // confirmed too fast, or inside a rapid streak, or reduced by the review loop
	Imported  bool
	Hidden    bool
	Duplicate bool
	Undone    bool
}

// DayTxns counts a day's new transactions and how many are reviewed now.
type DayTxns struct {
	New      int
	Reviewed int
}

// Goal is a goal as the grove draws it.
type Goal struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Percent   int    `json:"percent"`
	Done      bool   `json:"done"`
	Borrowed  bool   `json:"borrowed"`
	Abandoned bool   `json:"abandoned"`
	Retired   bool   `json:"retired"`
}

// Bed is a sinking fund filling toward its bill.
type Bed struct {
	Name    string `json:"name"`
	Percent int    `json:"percent"`
}

// Facts are the opportunities and the state the grove and quests are drawn from.
type Facts struct {
	PotUnallocated     money.Cents
	OverdueReceivables int
	Receivables        int
	UnreviewedOld      int // unreviewed older than two days
	NewMerchants       int
	UnresolvedDrift    int
	EFTargetSet        bool
	EFPercent          int
	EFCoverMonths      int
	EFRegrowing        bool
	Subscriptions      int
	Discretionary      money.Cents
	DiscretionaryOf    money.Cents
	Beds               []Bed
	Goals              []Goal
	DebtPercent        *int
	UncountedPayers    int
	PossibleMistakes   int
}

// Counters are lifetime counts for awards and fluency.
type Counters struct {
	MerchantsTaught      int
	MistakesCaught       int
	GoalsCompleted       int
	ReceivablesCollected int
	DuplicatesCaught     int
	LinksMade            int
	Imports              int
	DataDays             int
	LabelsLast30         int // labels that had a suggestion, last 30 days
	AcceptedLast30       int // of those, how many matched
	KnownVolumePct       int // share of volume at merchants the engine knows
	AvgReviewMS          int
}

// MonthHealth is how tidy a finished month was.
type MonthHealth struct {
	Month      civil.YearMonth
	Txns       int
	Hidden     int
	Unreviewed int
	Drift      bool
}

// Repo is the read-only view of everything play learns from. An implementation must not write.
type Repo interface {
	Actions(ctx context.Context, from, to time.Time) ([]Action, error)
	DayTxns(ctx context.Context, from, to time.Time) (DayTxns, error)
	Facts(ctx context.Context, today civil.Date) (Facts, error)
	Counters(ctx context.Context, today civil.Date) (Counters, error)
	MonthHealths(ctx context.Context, from, to civil.YearMonth) ([]MonthHealth, error)
	// Accuracy counts the suggested labels in a window and how many matched what the owner chose.
	Accuracy(ctx context.Context, from, to time.Time) (labels, accepted int, err error)
}
