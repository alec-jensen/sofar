package play

import (
	"strings"
	"unicode"
)

// Every string the play layer shows lives in this file, so one lint covers them all (S19.25 copy rules).
// Lowercase, warm, calm. No exclamation points, no guilt, no countdowns. Never failed, lost, broken, missed or behind.

// Strings are the fixed lines.
var Strings = map[string]string{
	"caught_up":         "all caught up. something grew.",
	"grove_off":         "the grove is off. nothing is being tracked.",
	"rest_on":           "resting. your weeks are paused and everything stays.",
	"week_tended":       "this week is tended.",
	"week_open":         "this week is still open.",
	"week_frozen":       "a freeze covered last week. your weeks carry on.",
	"week_trimmed":      "a quiet week. your streak eased back a little, and your longest stays.",
	"freeze_earned":     "you earned a freeze. it covers a quiet week on its own.",
	"quests_none":       "nothing to suggest this week. the books look good.",
	"fluency_learning":  "sofar is still learning you.",
	"fluency_getting":   "sofar is getting to know you.",
	"fluency_good":      "sofar knows you well.",
	"fluency_fluent":    "sofar is fluent in your spending.",
	"fluency_native":    "sofar reads your spending like a native.",
	"season_next_pot":   "next: plant what is waiting in uncategorized.",
	"season_next_queue": "next: clear the older items in review.",
	"season_next_owed":  "next: ask for what you are owed.",
	"season_next_ok":    "next: keep tending. nothing needs you.",
	"retired_trees":     "retired",
	"wild_trees":        "wild",
	"regrowing":         "regrowing",
	"all_set":           "everything is in place.",
}

// LevelNames are the growth levels, in order.
var LevelNames = []string{"seed", "sprout", "seedling", "sapling", "bloom", "thicket", "grove", "orchard", "woodland", "old growth"}

// QuestTitles by kind. They come from real opportunities and never ask for restraint.
var QuestTitles = map[string]string{
	"plant_pot":       "plant the uncategorized",
	"collect_owed":    "collect what you are owed",
	"teach_merchants": "teach 5 new merchants",
	"clear_queue":     "clear the older items in review",
	"close_gap":       "close the gap in an account",
	"name_payers":     "name your counterparties",
	"ef_target":       "set an emergency fund target",
	"look_subs":       "look at your subscriptions",
	"bug_hunt":        "spot a duplicate or a wrong category",
	"blind_taste":     "label a few blind and compare with sofar",
}

// Forbidden are the words play copy must never use.
var Forbidden = []string{"failed", "fail ", "lost", "broken", "missed", "behind"}

// Lint reports what is wrong with a play string: forbidden words, exclamation points, an uppercase start.
func Lint(s string) []string {
	var out []string
	low := strings.ToLower(s) + " "
	for _, w := range Forbidden {
		if strings.Contains(low, w) {
			out = append(out, "forbidden word "+strings.TrimSpace(w))
		}
	}
	if strings.Contains(s, "!") {
		out = append(out, "exclamation point")
	}
	for _, r := range s {
		if unicode.IsLetter(r) {
			if unicode.IsUpper(r) {
				out = append(out, "starts with an uppercase letter")
			}
			break
		}
	}
	return out
}

// AllCopy returns every string, for the lint.
func AllCopy() []string {
	var out []string
	for _, v := range Strings {
		out = append(out, v)
	}
	out = append(out, LevelNames...)
	out = append(out, SeasonCopy...)
	for _, v := range QuestTitles {
		out = append(out, v)
	}
	for _, d := range AwardDefs {
		out = append(out, d.Title, d.Evidence)
	}
	return out
}

// SeasonCopy are the phrases the season recap builds sentences from. They are linted with the rest.
var SeasonCopy = []string{"tended", "sofar got", "of your suggestions right", "the month before", "you tended", "you collected", "you planted the uncategorized", "earned:"}
