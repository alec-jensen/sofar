package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/alec-jensen/sofar/internal/httpx"
)

// syncChanges is the reconnect pull (S16): everything that changed since a
// cursor, so a client that was offline can catch up. Numbers are never
// merged on the client: it asks for fresh snapshots (home) and replaces them.
func (s *server) syncChanges(w http.ResponseWriter, r *http.Request) {
	cursor := int64(0)
	if v := r.URL.Query().Get("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "cursor is a number from an earlier response.")
			return
		}
		cursor = n
	}
	var head int64
	if err := s.DB.QueryRowContext(r.Context(), `SELECT coalesce(max(id),0) FROM events`).Scan(&head); err != nil {
		s.fail(w, err)
		return
	}
	txns := []string{}
	subjects := map[string]bool{}
	full := cursor == 0
	if !full && head > cursor {
		rs, err := s.DB.QueryContext(r.Context(), `SELECT subject_type, subject_id FROM events WHERE id > $1 AND id <= $2 ORDER BY id LIMIT 2001`, cursor, head)
		if err != nil {
			s.fail(w, err)
			return
		}
		n := 0
		seen := map[string]bool{}
		for rs.Next() {
			var st, sid string
			rs.Scan(&st, &sid)
			n++
			subjects[st] = true
			if st == "txn" && !seen[sid] {
				seen[sid] = true
				txns = append(txns, sid)
			}
		}
		rs.Close()
		if n > 2000 {
			full = true
			txns = []string{}
		}
	}
	kinds := []string{}
	for k := range subjects {
		kinds = append(kinds, k)
	}
	var unreviewed int
	s.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM raw_transactions r LEFT JOIN transaction_overlays o ON o.raw_txn_id=r.id
		WHERE NOT r.pending AND r.retired_at IS NULL AND o.reviewed_at IS NULL AND coalesce(o.hidden,false)=false`).Scan(&unreviewed)
	httpx.Respond(w, map[string]any{"cursor": head, "full_resync": full, "changed_subjects": kinds, "changed_transactions": txns, "review_count": unreviewed})
}

// stream is a server-sent events feed: it announces a new cursor whenever
// something changes, and the client then calls /sync/changes. Polling the
// database is enough for one user, and it survives restarts of either side.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Streaming is not supported here.")
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Time{}) // a stream outlives the server write timeout
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	last := int64(-1)
	poll := s.StreamPoll
	if poll == 0 {
		poll = 3 * time.Second
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	beat := 0
	for {
		var head int64
		if err := s.DB.QueryRowContext(r.Context(), `SELECT coalesce(max(id),0) FROM events`).Scan(&head); err == nil && head != last {
			last = head
			fmt.Fprintf(w, "event: changed\ndata: {\"cursor\":%d}\n\n", head)
			fl.Flush()
		} else if beat++; beat%10 == 0 {
			fmt.Fprint(w, ": keep-alive\n\n")
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}
