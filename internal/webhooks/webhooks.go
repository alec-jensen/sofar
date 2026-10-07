// Package webhooks delivers events to the owner's own endpoints (S19.18): HMAC-signed, retried with backoff, with a
// delivery log and replay. Deliveries carry ids and counts only, never amounts or descriptions: the receiver asks
// the API (with its own token) for details. Targets go through netguard (public addresses) unless the owner allows
// a private address for that endpoint.
package webhooks

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/netguard"
	"github.com/alec-jensen/sofar/internal/store"
)

// Errors.
var (
	ErrInvalid  = errors.New("webhooks: invalid request")
	ErrNotFound = errors.New("webhooks: not found")
)

// Events are the event names a webhook can subscribe to.
var Events = []string{"transaction.created", "transaction.updated", "review.completed", "overspend.created", "pot.created",
	"rollover.completed", "sync.failed", "alert.fired", "goal.completed", "ef.withdrawn"}

// MaxAttempts is how many times a delivery is tried before it is marked failed (it can still be replayed).
const MaxAttempts = 6

var backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 12 * time.Hour}

// Service manages webhooks and their deliveries.
type Service struct {
	DB     *sql.DB
	Box    *crypt.Box
	Now    func() time.Time
	Client func(allowPrivate bool) *http.Client
}

// New builds a Service.
func New(db *sql.DB, box *crypt.Box) *Service {
	return &Service{DB: db, Box: box, Now: time.Now, Client: func(allow bool) *http.Client {
		if allow {
			return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		}
		return netguard.NewOutboundClient()
	}}
}

// Hook is a configured webhook as listed: never the secret.
type Hook struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	URL          string   `json:"url"`
	Events       []string `json:"events"`
	AllowPrivate bool     `json:"allow_private"`
	Enabled      bool     `json:"enabled"`
}

func knownEvent(e string) bool {
	for _, k := range Events {
		if k == e {
			return true
		}
	}
	return false
}

// Create adds a webhook and returns its signing secret once.
func (s *Service) Create(ctx context.Context, name, rawURL string, events []string, allowPrivate bool) (string, Hook, error) {
	name = strings.Join(strings.Fields(name), " ")
	u, err := url.Parse(rawURL)
	if name == "" || len(name) > 60 || err != nil || u.Host == "" || len(rawURL) > 500 || len(events) == 0 {
		return "", Hook{}, fmt.Errorf("%w: a name, an address and at least one event", ErrInvalid)
	}
	if u.Scheme != "https" && !(allowPrivate && u.Scheme == "http") {
		return "", Hook{}, fmt.Errorf("%w: the address starts with https:// (http:// only for a private address you allowed)", ErrInvalid)
	}
	for _, e := range events {
		if !knownEvent(e) {
			return "", Hook{}, fmt.Errorf("%w: %q is not an event", ErrInvalid, e)
		}
	}
	raw := make([]byte, 24)
	if _, err = rand.Read(raw); err != nil {
		return "", Hook{}, err
	}
	secret := "whsec_" + base64.RawURLEncoding.EncodeToString(raw)
	var h Hook
	err = s.DB.QueryRowContext(ctx, `INSERT INTO webhooks (name, url, secret_sealed, events, allow_private) VALUES ($1,$2,$3,$4::text[],$5) RETURNING id::text, name, url, allow_private, enabled`,
		name, rawURL, s.Box.Seal(secret), store.TextArray(events), allowPrivate).Scan(&h.ID, &h.Name, &h.URL, &h.AllowPrivate, &h.Enabled)
	h.Events = events
	return secret, h, err
}

// List returns webhooks.
func (s *Service) List(ctx context.Context) ([]Hook, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id::text, name, url, to_json(events), allow_private, enabled FROM webhooks WHERE deleted_at IS NULL ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Hook{}
	for rows.Next() {
		var h Hook
		var ev []byte
		if err = rows.Scan(&h.ID, &h.Name, &h.URL, &ev, &h.AllowPrivate, &h.Enabled); err != nil {
			return nil, err
		}
		json.Unmarshal(ev, &h.Events)
		out = append(out, h)
	}
	return out, rows.Err()
}

// SetEnabled pauses or resumes one.
func (s *Service) SetEnabled(ctx context.Context, id string, on bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE webhooks SET enabled=$2 WHERE id::text=$1 AND deleted_at IS NULL`, id, on)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes one (its log stays).
func (s *Service) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE webhooks SET deleted_at=now(), enabled=false WHERE id::text=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Emit queues an event for every enabled webhook that subscribes to it.
func (s *Service) Emit(ctx context.Context, event string, data map[string]any) (int, error) {
	if !knownEvent(event) && event != "ping" {
		return 0, fmt.Errorf("%w: unknown event", ErrInvalid)
	}
	body, _ := json.Marshal(map[string]any{"event": event, "at": s.Now().UTC().Format(time.RFC3339), "data": data})
	res, err := s.DB.ExecContext(ctx, `INSERT INTO webhook_deliveries (webhook_id, event, payload, next_at) SELECT id, $1, $2, $3 FROM webhooks WHERE enabled AND deleted_at IS NULL AND $1 = ANY(events)`, event, body, s.Now())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Delivery is a row of the delivery log.
type Delivery struct {
	ID          int64      `json:"id"`
	WebhookID   string     `json:"webhook_id"`
	Event       string     `json:"event"`
	State       string     `json:"state"`
	Attempts    int        `json:"attempts"`
	LastStatus  *int       `json:"last_status"`
	LastError   string     `json:"last_error"`
	CreatedAt   time.Time  `json:"created_at"`
	DeliveredAt *time.Time `json:"delivered_at"`
}

// Deliveries is the log, newest first.
func (s *Service) Deliveries(ctx context.Context, webhookID string, limit int) ([]Delivery, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, webhook_id::text, event, state, attempts, last_status, last_error, created_at, delivered_at FROM webhook_deliveries
		WHERE ($1 = '' OR webhook_id::text = $1) ORDER BY id DESC LIMIT $2`, webhookID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var d Delivery
		var st sql.NullInt64
		if err = rows.Scan(&d.ID, &d.WebhookID, &d.Event, &d.State, &d.Attempts, &st, &d.LastError, &d.CreatedAt, &d.DeliveredAt); err != nil {
			return nil, err
		}
		if st.Valid {
			v := int(st.Int64)
			d.LastStatus = &v
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Replay queues a fresh copy of a past delivery.
func (s *Service) Replay(ctx context.Context, deliveryID int64) error {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO webhook_deliveries (webhook_id, event, payload, next_at) SELECT webhook_id, event, payload, $2 FROM webhook_deliveries d
		WHERE d.id=$1 AND EXISTS (SELECT 1 FROM webhooks w WHERE w.id = d.webhook_id AND w.deleted_at IS NULL)`, deliveryID, s.Now())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) send(ctx context.Context, h struct {
	url, secret string
	allow       bool
}, id int64, event string, payload []byte) (int, error) {
	ts := strconv.FormatInt(s.Now().Unix(), 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sofar-webhooks")
	req.Header.Set("X-Sofar-Event", event)
	req.Header.Set("X-Sofar-Delivery", strconv.FormatInt(id, 10))
	req.Header.Set("X-Sofar-Timestamp", ts)
	req.Header.Set("X-Sofar-Signature", alerts.Sign(h.secret, ts, payload))
	resp, err := s.Client(h.allow).Do(req)
	if err != nil {
		return 0, errors.New("the endpoint could not be reached")
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Errorf("the endpoint answered HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// Deliver sends every delivery that is due. A failure is retried with a growing delay; after MaxAttempts it is
// marked failed (and can still be replayed). Returns how many were delivered.
func (s *Service) Deliver(ctx context.Context) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT d.id, d.event, d.payload::text, d.attempts, w.url, w.secret_sealed, w.allow_private FROM webhook_deliveries d JOIN webhooks w ON w.id = d.webhook_id
		WHERE d.state='pending' AND d.next_at <= $1 AND w.enabled AND w.deleted_at IS NULL ORDER BY d.id LIMIT 50`, s.Now())
	if err != nil {
		return 0, err
	}
	type job struct {
		id       int64
		event    string
		payload  string
		attempts int
		url, sec string
		allow    bool
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err = rows.Scan(&j.id, &j.event, &j.payload, &j.attempts, &j.url, &j.sec, &j.allow); err != nil {
			rows.Close()
			return 0, err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	done := 0
	for _, j := range jobs {
		secret, err := s.Box.Unseal(j.sec)
		if err != nil {
			continue
		}
		status, serr := s.send(ctx, struct {
			url, secret string
			allow       bool
		}{j.url, secret, j.allow}, j.id, j.event, []byte(j.payload))
		j.attempts++
		var st any
		if status > 0 {
			st = status
		}
		switch {
		case serr == nil:
			_, err = s.DB.ExecContext(ctx, `UPDATE webhook_deliveries SET state='delivered', attempts=$2, last_status=$3, last_error='', delivered_at=$4 WHERE id=$1`, j.id, j.attempts, st, s.Now())
			done++
		case j.attempts >= MaxAttempts:
			_, err = s.DB.ExecContext(ctx, `UPDATE webhook_deliveries SET state='failed', attempts=$2, last_status=$3, last_error=$4 WHERE id=$1`, j.id, j.attempts, st, serr.Error())
		default:
			_, err = s.DB.ExecContext(ctx, `UPDATE webhook_deliveries SET attempts=$2, last_status=$3, last_error=$4, next_at=$5 WHERE id=$1`, j.id, j.attempts, st, serr.Error(), s.Now().Add(backoff[min(j.attempts-1, len(backoff)-1)]))
		}
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// Test sends a ping straight to one webhook and says whether it answered.
func (s *Service) Test(ctx context.Context, id string) (int, error) {
	var u, sec string
	var allow bool
	if err := s.DB.QueryRowContext(ctx, `SELECT url, secret_sealed, allow_private FROM webhooks WHERE id::text=$1 AND deleted_at IS NULL`, id).Scan(&u, &sec, &allow); err != nil {
		return 0, ErrNotFound
	}
	secret, err := s.Box.Unseal(sec)
	if err != nil {
		return 0, err
	}
	body, _ := json.Marshal(map[string]any{"event": "ping", "at": s.Now().UTC().Format(time.RFC3339), "data": map[string]any{}})
	return s.send(ctx, struct {
		url, secret string
		allow       bool
	}{u, secret, allow}, 0, "ping", body)
}
