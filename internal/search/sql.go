package search

import (
	"fmt"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
)

// The statement text is built only from the fixed fragments below. Every value
// the user typed travels as a parameter.

const dateExpr = "coalesce(r.transacted_on, r.posted_on)"

func like(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(v) + "%"
}

func dateArg(d civil.Date) time.Time { return time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, time.UTC) }

// Where builds the clause for a query, with parameters numbered from first.
// includeHidden says whether the query asked for hidden transactions.
func (q Query) Where(first int) (clause string, args []any, includeHidden bool) {
	var parts []string
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", first+len(args)-1)
	}
	for _, t := range q.Terms {
		var c string
		if t.Unparsable {
			// nobody can read it: a clause finds nothing, its negation excludes nothing
			parts = append(parts, map[bool]string{true: "true", false: "false"}[t.Neg])
			continue
		}
		switch t.Field {
		case "":
			p := arg(like(t.Value))
			c = "(r.description ILIKE " + p + ` ESCAPE '\' OR r.payee ILIKE ` + p + ` ESCAPE '\' OR r.memo ILIKE ` + p + ` ESCAPE '\' OR o.note ILIKE ` + p + ` ESCAPE '\'` +
				" OR c.name ILIKE " + p + ` ESCAPE '\'` +
				" OR EXISTS (SELECT 1 FROM unnest(coalesce(o.tags, '{}'::text[])) tg WHERE tg ILIKE " + p + ` ESCAPE '\'))`
		case "description":
			c = "r.description ILIKE " + arg(like(t.Value)) + ` ESCAPE '\'`
		case "memo":
			c = "r.memo ILIKE " + arg(like(t.Value)) + ` ESCAPE '\'`
		case "note":
			c = "o.note ILIKE " + arg(like(t.Value)) + ` ESCAPE '\'`
		case "merchant":
			p := arg(like(t.Value))
			c = "(r.description ILIKE " + p + ` ESCAPE '\' OR r.payee ILIKE ` + p + ` ESCAPE '\')`
		case "category":
			p := arg(like(t.Value))
			id := arg(strings.ToLower(t.Value))
			c = "(c.name ILIKE " + p + ` ESCAPE '\' OR c.id = ` + id + " OR EXISTS (SELECT 1 FROM txn_splits sp JOIN categories sc ON sc.id=sp.category_id WHERE sp.raw_txn_id=r.id AND (sc.name ILIKE " + p + ` ESCAPE '\' OR sc.id = ` + id + ")))"
		case "account":
			p := arg(like(t.Value))
			c = "(a.name ILIKE " + p + ` ESCAPE '\' OR coalesce(a.display_name_override,'') ILIKE ` + p + ` ESCAPE '\')`
		case "tag":
			p := arg(strings.ToLower(t.Value))
			c = "(EXISTS (SELECT 1 FROM unnest(coalesce(o.tags, '{}'::text[])) tg WHERE lower(tg) = " + p + ") OR EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id=r.id AND EXISTS (SELECT 1 FROM unnest(sp.tags) st WHERE lower(st) = " + p + ")))"
		case "amount":
			var cs []string
			if t.Lo != nil {
				op := ">="
				if t.LoOpen {
					op = ">"
				}
				cs = append(cs, "abs(r.amount) "+op+" "+arg(*t.Lo))
			}
			if t.Hi != nil {
				op := "<="
				if t.HiOpen {
					op = "<"
				}
				cs = append(cs, "abs(r.amount) "+op+" "+arg(*t.Hi))
			}
			c = joinAnd(cs)
		case "date", "month", "before", "after":
			var cs []string
			if t.From != nil {
				cs = append(cs, dateExpr+" >= "+arg(dateArg(*t.From))+"::date")
			}
			if t.To != nil {
				cs = append(cs, dateExpr+" <= "+arg(dateArg(*t.To))+"::date")
			}
			c = joinAnd(cs)
		case "is":
			switch t.Value {
			case "pending":
				c = "r.pending"
			case "posted":
				c = "NOT r.pending"
			case "reviewed":
				c = "o.reviewed_at IS NOT NULL"
			case "unreviewed":
				c = "o.reviewed_at IS NULL"
			case "hidden":
				c = "coalesce(o.hidden,false)"
				if !t.Neg {
					includeHidden = true
				}
			case "uncategorized":
				c = "(o.category_id IS NULL AND NOT EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id=r.id))"
			case "split":
				c = "EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id=r.id)"
			case "income":
				c = "r.amount > 0"
			case "expense":
				c = "r.amount < 0"
			case "transfer":
				c = "coalesce(o.type,'') = 'transfer'"
			case "manual":
				c = "r.provider_txn_id LIKE 'manual:%'"
			}
		case "has":
			switch t.Value {
			case "note":
				c = "coalesce(o.note,'') <> ''"
			case "tags":
				c = "coalesce(array_length(o.tags,1),0) > 0"
			case "memo":
				c = "r.memo <> ''"
			case "split":
				c = "EXISTS (SELECT 1 FROM txn_splits sp WHERE sp.raw_txn_id=r.id)"
			}
		}
		if t.Unparsable || c == "" {
			c = "false"
			if t.Neg {
				// a negated clause nobody can read excludes nothing
				c = "true"
				parts = append(parts, c)
				continue
			}
		}
		// an unset note or overlay makes a clause NULL; as a yes or no it is no, so its negation is yes
		c = "coalesce((" + c + "), false)"
		if t.Neg {
			c = "NOT " + c
		}
		parts = append(parts, c)
	}
	if len(parts) == 0 {
		return "true", args, includeHidden
	}
	return strings.Join(parts, " AND "), args, includeHidden
}

func joinAnd(cs []string) string {
	if len(cs) == 0 {
		return ""
	}
	return "(" + strings.Join(cs, " AND ") + ")"
}
