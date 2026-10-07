package api

import (
	"net/http"
	"regexp"
	"runtime"
	"runtime/debug"

	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/store"
)

var (
	digitsRe = regexp.MustCompile(`\d{3,}`)
	wordsRe  = regexp.MustCompile(`[A-Za-z]{4,}`)
)

// errorClass keeps what an operator needs from an error message and nothing a bank could have put in it: the first
// words that are in a short list of technical terms, with every number removed.
func errorClass(msg string) string {
	known := map[string]bool{"timeout": true, "refused": true, "unreachable": true, "panic": true, "deadline": true, "constraint": true, "network": true, "quota": true, "auth": true,
		"handler": true, "database": true, "connection": true, "decode": true, "invalid": true, "forbidden": true, "failed": true, "rate": true, "limit": true}
	var out []string
	for _, w := range wordsRe.FindAllString(digitsRe.ReplaceAllString(msg, "#"), 12) {
		if known[lower(w)] {
			out = append(out, lower(w))
		}
	}
	if len(out) == 0 {
		return "error"
	}
	return joinWords(out)
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func joinWords(w []string) string {
	s := ""
	for i, x := range w {
		if i > 0 {
			s += " "
		}
		s += x
	}
	return s
}

// diagnostics is the redacted bundle for a bug report: versions, counts and job health. It has no amounts, no
// descriptions, no account names or numbers, no credentials and no secrets, only counts and short error classes.
func (s *server) diagnostics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "config": s.Cfg.Redacted()}
	if bi, ok := debug.ReadBuildInfo(); ok {
		out["module"] = bi.Main.Version
	}
	if cur, err := store.Current(ctx, s.DB); err == nil {
		out["schema_current"] = cur
	}
	count := func(q string) int {
		var n int
		s.DB.QueryRowContext(ctx, q).Scan(&n)
		return n
	}
	out["counts"] = map[string]int{
		"accounts":           count(`SELECT count(*) FROM accounts`),
		"transactions":       count(`SELECT count(*) FROM raw_transactions`),
		"events":             count(`SELECT count(*) FROM events`),
		"rules":              count(`SELECT count(*) FROM rules WHERE archived_at IS NULL`),
		"review_backlog":     count(`SELECT count(*) FROM raw_transactions x LEFT JOIN transaction_overlays o ON o.raw_txn_id=x.id WHERE NOT x.pending AND x.retired_at IS NULL AND o.reviewed_at IS NULL`),
		"connections":        count(`SELECT count(*) FROM connections WHERE deleted_at IS NULL`),
		"jobs_pending":       count(`SELECT count(*) FROM jobs WHERE done_at IS NULL`),
		"jobs_failing":       count(`SELECT count(*) FROM jobs WHERE done_at IS NULL AND last_error IS NOT NULL`),
		"webhooks":           count(`SELECT count(*) FROM webhooks WHERE deleted_at IS NULL`),
		"api_tokens":         count(`SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL`),
		"passkeys":           count(`SELECT count(*) FROM passkeys`),
		"alert_inbox_unread": count(`SELECT count(*) FROM alert_inbox WHERE read_at IS NULL AND dismissed_at IS NULL`),
	}
	jobs := []map[string]any{}
	if rows, err := s.DB.QueryContext(ctx, `SELECT kind, attempts, coalesce(last_error,'') FROM jobs WHERE done_at IS NULL AND last_error IS NOT NULL ORDER BY run_at LIMIT 20`); err == nil {
		for rows.Next() {
			var k, e string
			var a int
			rows.Scan(&k, &a, &e)
			jobs = append(jobs, map[string]any{"kind": k, "attempts": a, "error_class": errorClass(e)})
		}
		rows.Close()
	}
	out["failing_jobs"] = jobs
	syncs := []map[string]any{}
	if rows, err := s.DB.QueryContext(ctx, `SELECT kind, result, requests, inserted, updated, coalesce(extract(epoch from (finished_at - started_at)),0)::int FROM sync_runs ORDER BY id DESC LIMIT 10`); err == nil {
		for rows.Next() {
			var k, res string
			var rq, ins, upd, secs int
			rows.Scan(&k, &res, &rq, &ins, &upd, &secs)
			syncs = append(syncs, map[string]any{"kind": k, "result": errorClassOrOK(res), "requests": rq, "inserted": ins, "updated": upd, "seconds": secs})
		}
		rows.Close()
	}
	out["recent_syncs"] = syncs
	httpx.Respond(w, out)
}

func errorClassOrOK(res string) string {
	if res == "ok" || res == "" {
		return "ok"
	}
	return errorClass(res)
}
