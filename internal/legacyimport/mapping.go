// Package legacyimport carries the owner's decisions from the pre-rebuild
// database (quarantined in schema "legacy") into the new schema, without
// destroying anything (docs/plan/legacy-migration.md). The dry run does exactly
// what apply does inside a transaction it then rolls back, so what it reports
// is what apply will do. Apply is idempotent, keyed by the legacy row id.
package legacyimport

import "strings"

// Mapped is a new category id and whether the row is hidden by the mapping.
type Mapped struct {
	Category string
	Hidden   bool
}

// subMap maps legacy subcategory ids to S1a stable ids (legacy-migration.md section 3).
var subMap = map[string]string{
	"housing": "rent_mortgage", "utilities": "utilities", "phone": "internet_phone", "insurance": "insurance", "loans": "loan_payments",
	"subscriptions": "other_subscriptions", "fitness": "memberships", "education": "education",
	"groceries": "groceries", "dining": "dining_out", "coffee": "dining_out", "gas": "fuel", "transport": "auto_transit",
	"shopping": "shopping", "home": "home_household", "entertainment": "entertainment", "health": "health_medical",
	"personal-care": "personal_care", "travel": "travel", "gifts": "gifts_donations", "fees": "fees_interest",
	"pets":            "pets", // custom, created by the importer
	"savings-account": "general_savings", "investing": "investments",
}

// groupMap maps a legacy group with no subcategory.
var groupMap = map[string]string{"expenses": "other_bills", "spending": "other_spending", "savings": "general_savings"}

// MapSub exposes the table for coverage tests.
func MapSub() map[string]string { return subMap }

// Income maps an income stream. Other income is interest when the merchant reads as dividend or interest.
func Income(stream, merchant string) string {
	switch stream {
	case "salary":
		return "salary"
	case "self-employed":
		return "self_employment"
	case "transfer":
		return "transfer"
	case "other":
		m := strings.ToLower(merchant)
		if strings.Contains(m, "dividend") || strings.Contains(m, "interest") {
			return "interest"
		}
		return "gift_other"
	}
	return ""
}

// Category maps one legacy transaction to a new category. An empty Category means "leave it for review".
func Category(direction, group, sub, stream, merchant string, ignored bool, reason string) Mapped {
	if ignored {
		switch strings.ToLower(strings.TrimSpace(reason)) {
		case "transfer":
			return Mapped{Category: "transfer"}
		case "card payment":
			return Mapped{Category: "credit_card_payment"}
		}
		return Mapped{Category: "excluded", Hidden: true}
	}
	if direction == "in" {
		return Mapped{Category: Income(stream, merchant)}
	}
	if id, ok := subMap[sub]; ok {
		return Mapped{Category: id}
	}
	if id, ok := groupMap[group]; ok && sub == "" {
		return Mapped{Category: id}
	}
	return Mapped{}
}
