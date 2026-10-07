package splits

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/alec-jensen/sofar/internal/normalize"
)

// TagKinds are the typed tags (S19.6). A tag with no definition is free-form.
var TagKinds = []string{"free", "trip", "tax_deductible", "reimbursable", "project"}

// Tag is a tag with how it is used.
type Tag struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Normalize is how tags are stored: trimmed and lower case.
func Normalize(t string) string { return strings.ToLower(strings.TrimSpace(t)) }

// Tags lists every tag in use or defined, with a count of the transactions and split parts that carry it.
func (s *Service) Tags(ctx context.Context) ([]Tag, error) {
	rows, err := s.DB.QueryContext(ctx, `
		WITH used AS (
		  SELECT lower(t) AS name FROM transaction_overlays o, unnest(o.tags) t
		  UNION ALL SELECT lower(t) FROM txn_splits sp, unnest(sp.tags) t
		)
		SELECT n.name, coalesce(d.kind,'free'), coalesce(u.c,0) FROM
		  (SELECT name FROM used UNION SELECT name FROM tag_defs) n
		  LEFT JOIN tag_defs d ON d.name = n.name
		  LEFT JOIN (SELECT name, count(*) c FROM used GROUP BY name) u ON u.name = n.name
		ORDER BY coalesce(u.c,0) DESC, n.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tag
	for rows.Next() {
		var t Tag
		if err = rows.Scan(&t.Name, &t.Kind, &t.Count); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetTagKind types a tag.
func (s *Service) SetTagKind(ctx context.Context, name, kind string) error {
	name = Normalize(name)
	if name == "" || len(name) > 40 {
		return fmt.Errorf("%w: a tag is 1 to 40 characters", ErrInvalid)
	}
	ok := false
	for _, k := range TagKinds {
		ok = ok || k == kind
	}
	if !ok {
		return fmt.Errorf("%w: kind is one of %s", ErrInvalid, strings.Join(TagKinds, ", "))
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO tag_defs (name, kind) VALUES ($1,$2) ON CONFLICT (name) DO UPDATE SET kind=EXCLUDED.kind`, name, kind)
	return err
}

// TagSuggestion is a tag the owner usually puts on this merchant's transactions.
type TagSuggestion struct {
	Tag   string `json:"tag"`
	Of    int    `json:"of"`
	Count int    `json:"count"`
}

// SuggestTags learns tags like categories: at least three earlier transactions at the same
// merchant and at least 70% of them carry the tag. Only tags the owner put there count.
func (s *Service) SuggestTags(ctx context.Context, txnID string) ([]TagSuggestion, error) {
	t, err := s.Ledger.Get(ctx, txnID)
	if err != nil {
		return nil, ErrNotFound
	}
	key := normalize.MerchantKey(t.Description)
	if key == "" {
		return nil, nil
	}
	first := strings.Fields(key)[0]
	rows, err := s.DB.QueryContext(ctx, `SELECT r.description, to_json(coalesce(o.tags, '{}'::text[])) FROM raw_transactions r
		LEFT JOIN transaction_overlays o ON o.raw_txn_id = r.id
		WHERE r.id <> $1 AND r.retired_at IS NULL AND r.description ILIKE '%' || $2 || '%' AND r.posted_on > $3
		ORDER BY r.posted_on DESC LIMIT 400`, txnID, strings.NewReplacer(`%`, `\%`, `_`, `\_`).Replace(first), t.PostedOn.AddDays(-540).String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for _, x := range t.Tags {
		have[Normalize(x)] = true
	}
	counts := map[string]int{}
	total := 0
	for rows.Next() {
		var desc string
		var raw []byte
		var tags []string
		if err = rows.Scan(&desc, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &tags); err != nil {
			return nil, err
		}
		if normalize.MerchantKey(desc) != key {
			continue
		}
		total++
		seen := map[string]bool{}
		for _, g := range tags {
			if g = Normalize(g); g != "" && !seen[g] {
				seen[g] = true
				counts[g]++
			}
		}
	}
	if err = rows.Err(); err != nil || total < 3 {
		return nil, err
	}
	var out []TagSuggestion
	for g, c := range counts {
		if !have[g] && c >= 3 && c*100 >= total*70 {
			out = append(out, TagSuggestion{Tag: g, Of: total, Count: c})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Count > out[j].Count || out[i].Count == out[j].Count && out[i].Tag < out[j].Tag
	})
	return out, nil
}
