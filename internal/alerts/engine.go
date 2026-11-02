package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/notify"
)

// PushSender delivers a web push (notify.Sender wrapped).
type PushSender func(ctx context.Context, p notify.Payload) error

// Service evaluates alerts, keeps the inbox and delivers through channels.
type Service struct {
	DB   *sql.DB
	Box  *crypt.Box
	Push PushSender
	Now  func() time.Time
	Home *time.Location
	// Load builds the snapshot the detectors read; the real loader is in load.go.
	Load func(ctx context.Context) (Snapshot, error)
	// Make builds a channel from its stored configuration; tests replace it.
	Make func(Config) (Channel, error)
}

// New builds a Service.
func New(db *sql.DB, box *crypt.Box, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Box: box, Now: time.Now, Home: home, Make: NewChannel}
}

// ---- settings ----

// Quiet are the quiet hours, in home time, shared by every push channel.
type Quiet struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// DefaultQuiet is 22:00 to 08:00.
var DefaultQuiet = Quiet{From: 22, To: 8}

func (q Quiet) active(hour int) bool {
	if q.From == q.To {
		return false
	}
	if q.From < q.To {
		return hour >= q.From && hour < q.To
	}
	return hour >= q.From || hour < q.To
}

// Settings returns the owner's setting for each alert, with the defaults filled in.
func (s *Service) Settings(ctx context.Context) map[string]Settings {
	stored := map[string]Settings{}
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='alerts'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &stored)
	}
	out := map[string]Settings{}
	for _, d := range Catalog {
		v, ok := stored[d.ID]
		if !ok {
			v = Settings{Enabled: d.DefaultOn, Threshold: d.Threshold}
			if d.DefaultOn {
				v.Channels = []string{KindPush}
			}
		}
		if v.Threshold == 0 {
			v.Threshold = d.Threshold
		}
		out[d.ID] = v
	}
	return out
}

// SetAlert stores one alert's setting.
func (s *Service) SetAlert(ctx context.Context, id string, v Settings) error {
	if _, ok := ByID(id); !ok {
		return fmt.Errorf("alerts: no such alert")
	}
	if v.Threshold < 0 {
		return fmt.Errorf("alerts: a threshold is not negative")
	}
	all := s.Settings(ctx)
	all[id] = v
	raw, _ := json.Marshal(all)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('alerts',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// QuietHours reads the shared quiet hours.
func (s *Service) QuietHours(ctx context.Context) Quiet {
	q := DefaultQuiet
	var raw []byte
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='alert_quiet'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &q)
	}
	return q
}

// SetQuietHours stores them.
func (s *Service) SetQuietHours(ctx context.Context, q Quiet) error {
	if q.From < 0 || q.From > 23 || q.To < 0 || q.To > 23 {
		return fmt.Errorf("alerts: hours are 0 to 23")
	}
	raw, _ := json.Marshal(q)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('alert_quiet',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// ---- channel configuration, with secrets sealed at rest ----

// SetChannel saves a channel. Secret options are sealed; the name is its identity.
func (s *Service) SetChannel(ctx context.Context, c Config) error {
	if c.Name == "" || len(c.Name) > 40 || strings.ContainsAny(c.Name, " /") {
		return fmt.Errorf("%w: give the channel a short name without spaces", ErrConfig)
	}
	if _, err := NewChannel(c); err != nil {
		return err
	}
	if s.Box == nil {
		return fmt.Errorf("%w: secrets cannot be stored without an encryption key", ErrConfig)
	}
	stored := Config{Kind: c.Kind, Name: c.Name, Opts: map[string]string{}}
	for k, v := range c.Opts {
		if secretOpts[k] && v != "" {
			v = "sealed:" + s.Box.Seal(v)
		}
		stored.Opts[k] = v
	}
	raw, _ := json.Marshal(stored)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, "channel:"+c.Name, raw)
	return err
}

// DeleteChannel removes one.
func (s *Service) DeleteChannel(ctx context.Context, name string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, "channel:"+name)
	return err
}

func (s *Service) open(c Config) (Config, error) {
	out := Config{Kind: c.Kind, Name: c.Name, Opts: map[string]string{}}
	for k, v := range c.Opts {
		if strings.HasPrefix(v, "sealed:") {
			plain, err := s.Box.Unseal(strings.TrimPrefix(v, "sealed:"))
			if err != nil {
				return out, fmt.Errorf("alerts: a saved secret could not be opened")
			}
			v = plain
		}
		out.Opts[k] = v
	}
	return out, nil
}

// ChannelView is a configured channel as the app sees it: which secrets are set, never their values.
type ChannelView struct {
	Name, Kind string
	Opts       map[string]string // non-secret options
	SecretsSet []string
}

// Channels lists the configured channels.
func (s *Service) Channels(ctx context.Context) ([]ChannelView, error) {
	rs, err := s.DB.QueryContext(ctx, `SELECT value FROM settings WHERE key LIKE 'channel:%' ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []ChannelView
	for rs.Next() {
		var raw []byte
		var c Config
		if rs.Scan(&raw) != nil || json.Unmarshal(raw, &c) != nil {
			continue
		}
		v := ChannelView{Name: c.Name, Kind: c.Kind, Opts: map[string]string{}}
		for k, val := range c.Opts {
			if secretOpts[k] {
				if val != "" {
					v.SecretsSet = append(v.SecretsSet, k)
				}
				continue
			}
			v.Opts[k] = val
		}
		sort.Strings(v.SecretsSet)
		out = append(out, v)
	}
	return out, rs.Err()
}

func (s *Service) channel(ctx context.Context, name string) (Channel, error) {
	var raw []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1`, "channel:"+name).Scan(&raw); err != nil {
		return nil, fmt.Errorf("alerts: channel %q is not set up", name)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	c, err := s.open(c)
	if err != nil {
		return nil, err
	}
	return s.Make(c)
}

// ---- running ----

// Row is an inbox entry.
type Row struct {
	ID        int64
	AlertID   string
	Title     string
	Body      string
	Severity  Severity
	Ref       string
	CreatedAt time.Time
	Read      bool
	Delivered []string
	Held      bool
}

// RunResult says what a run did.
type RunResult struct {
	Found     int
	New       int
	Delivered int
	Held      int
}

// Run notices what is new, files it in the inbox and delivers it. It is
// idempotent: a key already in the inbox is not filed or sent again.
func (s *Service) Run(ctx context.Context) (RunResult, error) {
	var res RunResult
	snap, err := s.Load(ctx)
	if err != nil {
		return res, err
	}
	set := s.Settings(ctx)
	for _, d := range Catalog {
		st := set[d.ID]
		det, ok := Detectors[d.ID]
		if !st.Enabled || !ok || d.Managed {
			continue
		}
		for _, c := range det(snap, st.Threshold) {
			res.Found++
			// snoozed or dismissed insights and alerts keep their key, so they stay quiet
			r, err := s.DB.ExecContext(ctx, `INSERT INTO alert_inbox (alert_id, key, title, body, severity, ref, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (key) DO NOTHING`,
				c.AlertID, c.Key, c.Title, c.Body, int(c.Severity), c.Ref, s.Now())
			if err != nil {
				return res, err
			}
			if n, _ := r.RowsAffected(); n > 0 {
				res.New++
			}
		}
	}
	d, h, err := s.dispatch(ctx, set)
	res.Delivered, res.Held = d, h
	return res, err
}

// dispatch sends undelivered inbox rows through their alert's channels.
// Quiet hours hold everything; outside them, non-critical pushes are limited to
// one a day (the rest wait and ride along with the next), and alerts marked for
// digest go out together as one message.
func (s *Service) dispatch(ctx context.Context, set map[string]Settings) (delivered, held int, err error) {
	now := s.Now().In(s.Home)
	quiet := s.QuietHours(ctx).active(now.Hour())
	rs, err := s.DB.QueryContext(ctx, `SELECT id, alert_id, title, body, severity, ref, delivered FROM alert_inbox WHERE dismissed_at IS NULL AND (snoozed_until IS NULL OR snoozed_until < $1) ORDER BY severity DESC, id`, s.Now())
	if err != nil {
		return 0, 0, err
	}
	type row struct {
		id             int64
		alert, t, b, r string
		sev            int
		del            []string
	}
	var rows []row
	for rs.Next() {
		var x row
		var raw []byte
		if err = rs.Scan(&x.id, &x.alert, &x.t, &x.b, &x.sev, &x.r, &raw); err != nil {
			rs.Close()
			return 0, 0, err
		}
		json.Unmarshal(raw, &x.del)
		rows = append(rows, x)
	}
	rs.Close()

	var pushedToday int
	s.DB.QueryRowContext(ctx, `SELECT count(*) FROM notifications_sent WHERE kind='alert_push' AND sent_at > $1`, s.Now().Add(-24*time.Hour)).Scan(&pushedToday)

	type group struct {
		ch   string
		rows []row
	}
	digests := map[string]*group{}
	for _, x := range rows {
		st := set[x.alert]
		if !st.Enabled {
			continue
		}
		for _, ch := range st.Channels {
			if contains(x.del, ch) {
				continue
			}
			critical := Severity(x.sev) == Critical
			if quiet {
				held++
				s.DB.ExecContext(ctx, `UPDATE alert_inbox SET held=true WHERE id=$1`, x.id)
				continue
			}
			if !critical && ch == KindPush && pushedToday >= 1 {
				held++
				s.DB.ExecContext(ctx, `UPDATE alert_inbox SET held=true WHERE id=$1`, x.id)
				continue
			}
			if st.Digest && !critical {
				g := digests[ch]
				if g == nil {
					g = &group{ch: ch}
					digests[ch] = g
				}
				g.rows = append(g.rows, x)
				continue
			}
			if err := s.deliver(ctx, ch, Message{Title: x.t, Body: x.b, URL: "/inbox", Critical: critical}); err != nil {
				continue // it stays undelivered and is tried again on the next run
			}
			delivered++
			if ch == KindPush {
				pushedToday++
				s.DB.ExecContext(ctx, `INSERT INTO notifications_sent (key, kind, sent_at) VALUES ($1,'alert_push',$2) ON CONFLICT DO NOTHING`, fmt.Sprintf("alertpush:%d:%d", x.id, now.UnixNano()), now)
			}
			s.markDelivered(ctx, x.id, x.del, ch)
		}
	}
	for ch, g := range digests {
		if ch == KindPush && pushedToday >= 1 {
			held += len(g.rows)
			continue
		}
		var lines []string
		for _, x := range g.rows {
			lines = append(lines, x.t+": "+x.b)
		}
		if err := s.deliver(ctx, ch, Message{Title: fmt.Sprintf("%d things to look at", len(g.rows)), Body: strings.Join(lines, "\n"), URL: "/inbox", Count: len(g.rows)}); err != nil {
			continue
		}
		delivered++
		if ch == KindPush {
			pushedToday++
			s.DB.ExecContext(ctx, `INSERT INTO notifications_sent (key, kind, sent_at) VALUES ($1,'alert_push',$2) ON CONFLICT DO NOTHING`, fmt.Sprintf("alertpush:digest:%d", now.UnixNano()), now)
		}
		for _, x := range g.rows {
			s.markDelivered(ctx, x.id, x.del, ch)
		}
	}
	return delivered, held, nil
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) markDelivered(ctx context.Context, id int64, had []string, ch string) {
	raw, _ := json.Marshal(append(had, ch))
	s.DB.ExecContext(ctx, `UPDATE alert_inbox SET delivered=$2, held=false WHERE id=$1`, id, raw)
}

func (s *Service) deliver(ctx context.Context, ch string, m Message) error {
	switch ch {
	case KindPush:
		if s.Push == nil {
			return nil
		}
		return s.Push(ctx, notify.Payload{Title: m.Title, Body: m.Body, URL: m.URL, Count: m.Count, Tag: "sofar-alert"})
	case "inbox":
		return nil
	}
	c, err := s.channel(ctx, ch)
	if err != nil {
		return err
	}
	return c.Send(ctx, m)
}

// ---- the inbox ----

// Inbox lists what is waiting, newest first, hiding what was dismissed or is snoozed.
func (s *Service) Inbox(ctx context.Context, limit int) ([]Row, error) {
	rs, err := s.DB.QueryContext(ctx, `SELECT id, alert_id, title, body, severity, ref, created_at, read_at IS NOT NULL, delivered, held FROM alert_inbox
		WHERE dismissed_at IS NULL AND (snoozed_until IS NULL OR snoozed_until < $1) ORDER BY created_at DESC, id DESC LIMIT $2`, s.Now(), limit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Row
	for rs.Next() {
		var r Row
		var sev int
		var raw []byte
		if err = rs.Scan(&r.ID, &r.AlertID, &r.Title, &r.Body, &sev, &r.Ref, &r.CreatedAt, &r.Read, &raw, &r.Held); err != nil {
			return nil, err
		}
		r.Severity = Severity(sev)
		json.Unmarshal(raw, &r.Delivered)
		out = append(out, r)
	}
	return out, rs.Err()
}

// MarkRead, Dismiss and Snooze act on one entry.
func (s *Service) MarkRead(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE alert_inbox SET read_at=coalesce(read_at,now()) WHERE id=$1`, id)
	return err
}

// Dismiss hides an entry for good.
func (s *Service) Dismiss(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE alert_inbox SET dismissed_at=now() WHERE id=$1`, id)
	return err
}

// Snooze hides an entry until a time.
func (s *Service) Snooze(ctx context.Context, id int64, until time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE alert_inbox SET snoozed_until=$2 WHERE id=$1`, id, until)
	return err
}

// Test sends a message through a configured channel, so the owner can see it work.
func (s *Service) Test(ctx context.Context, name string) error {
	return s.deliver(ctx, name, Message{Title: "sofar", Body: "this is a test. if you can read it, this channel works."})
}
