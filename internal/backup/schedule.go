package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/alec-jensen/sofar/internal/crypt"
	"github.com/alec-jensen/sofar/internal/jobs"
	"github.com/alec-jensen/sofar/internal/netguard"
)

// Kind is the nightly job that saves a backup to the owner's chosen place.
const Kind = "backup.scheduled"

// Service makes backups and runs the schedule.
type Service struct {
	DB     *sql.DB
	Box    *crypt.Box
	Now    func() time.Time
	Client Client
}

// New builds a Service.
func New(db *sql.DB, box *crypt.Box) *Service {
	return &Service{DB: db, Box: box, Now: time.Now, Client: func(allow bool) *http.Client {
		if allow {
			return &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		}
		return netguard.NewOutboundClient()
	}}
}

// Create makes an encrypted backup in memory.
func (s *Service) Create(ctx context.Context, passphrase string) ([]byte, error) {
	var buf bytes.Buffer
	w, err := NewWriter(&buf, passphrase)
	if err != nil {
		return nil, err
	}
	if err = Dump(ctx, s.DB, w); err != nil {
		return nil, err
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Schedule is the saved plan. The secrets in it are sealed at rest.
type Schedule struct {
	Enabled    bool      `json:"enabled"`
	Every      string    `json:"every"` // daily | weekly
	Keep       int       `json:"keep"`
	Passphrase string    `json:"passphrase,omitempty"`
	Target     Target    `json:"target"`
	LastRun    time.Time `json:"last_run,omitempty"`
	LastOK     bool      `json:"last_ok"`
	LastNote   string    `json:"last_note,omitempty"`
}

// View is a schedule as shown: no secrets, only whether they are set.
type View struct {
	Enabled       bool      `json:"enabled"`
	Every         string    `json:"every"`
	Keep          int       `json:"keep"`
	PassphraseSet bool      `json:"passphrase_set"`
	Kind          string    `json:"kind"`
	Path          string    `json:"path,omitempty"`
	URL           string    `json:"url,omitempty"`
	Username      string    `json:"username,omitempty"`
	Bucket        string    `json:"bucket,omitempty"`
	Region        string    `json:"region,omitempty"`
	Prefix        string    `json:"prefix,omitempty"`
	AllowPrivate  bool      `json:"allow_private"`
	SecretSet     bool      `json:"secret_set"`
	LastRun       time.Time `json:"last_run,omitempty"`
	LastOK        bool      `json:"last_ok"`
	LastNote      string    `json:"last_note,omitempty"`
}

func (s *Service) load(ctx context.Context) (Schedule, error) {
	sc := Schedule{Every: "daily", Keep: 7}
	var raw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='backup_schedule'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return sc, nil
	}
	if err != nil {
		return sc, err
	}
	if json.Unmarshal(raw, &sc) != nil {
		return sc, errors.New("backup: the saved schedule is unreadable")
	}
	return sc, nil
}

func (s *Service) save(ctx context.Context, sc Schedule) error {
	raw, _ := json.Marshal(sc)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('backup_schedule',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// Get returns the schedule without its secrets.
func (s *Service) Get(ctx context.Context) (View, error) {
	sc, err := s.load(ctx)
	if err != nil {
		return View{}, err
	}
	t := sc.Target
	return View{Enabled: sc.Enabled, Every: sc.Every, Keep: sc.Keep, PassphraseSet: sc.Passphrase != "", Kind: t.Kind, Path: t.Path, URL: t.URL, Username: t.Username,
		Bucket: t.Bucket, Region: t.Region, Prefix: t.Prefix, AllowPrivate: t.AllowPrivate, SecretSet: t.Password != "" || t.SecretKey != "",
		LastRun: sc.LastRun, LastOK: sc.LastOK, LastNote: sc.LastNote}, nil
}

// Set saves the schedule. A secret left empty keeps the one already saved.
func (s *Service) Set(ctx context.Context, in Schedule) (View, error) {
	old, err := s.load(ctx)
	if err != nil {
		return View{}, err
	}
	if in.Every != "daily" && in.Every != "weekly" {
		return View{}, errors.New("choose daily or weekly")
	}
	if in.Keep < 1 || in.Keep > 365 {
		return View{}, errors.New("keep between 1 and 365 backups")
	}
	if in.Enabled {
		if err = in.Target.Validate(); err != nil {
			return View{}, err
		}
	}
	if in.Passphrase == "" {
		in.Passphrase = old.Passphrase
	} else {
		if len(in.Passphrase) < 8 {
			return View{}, errors.New("use a passphrase of at least 8 characters")
		}
		in.Passphrase = s.Box.Seal(in.Passphrase)
	}
	if in.Enabled && in.Passphrase == "" {
		return View{}, errors.New("a passphrase is needed to encrypt the backups")
	}
	seal := func(newV, oldV string) string {
		if newV == "" {
			return oldV
		}
		return s.Box.Seal(newV)
	}
	in.Target.Password = seal(in.Target.Password, old.Target.Password)
	in.Target.SecretKey = seal(in.Target.SecretKey, old.Target.SecretKey)
	in.LastRun, in.LastOK, in.LastNote = old.LastRun, old.LastOK, old.LastNote
	if err = s.save(ctx, in); err != nil {
		return View{}, err
	}
	return s.Get(ctx)
}

// Run saves one backup to the target now and records how it went. The note never carries a secret or an address.
func (s *Service) Run(ctx context.Context) (View, error) {
	sc, err := s.load(ctx)
	if err != nil {
		return View{}, err
	}
	if !sc.Enabled {
		return View{}, errors.New("backup: the schedule is off")
	}
	note := ""
	ok := false
	func() {
		pass, err := s.Box.Unseal(sc.Passphrase)
		if err != nil {
			note = "the passphrase could not be read. save it again"
			return
		}
		t := sc.Target
		if t.Password, err = unsealOpt(s.Box, t.Password); err == nil {
			t.SecretKey, err = unsealOpt(s.Box, t.SecretKey)
		}
		if err != nil {
			note = "a saved secret could not be read. save it again"
			return
		}
		data, err := s.Create(ctx, pass)
		if err != nil {
			note = "the backup could not be made"
			return
		}
		now := s.Now()
		if err = Put(ctx, s.Client, t, FileName(now), data, sc.Keep, now); err != nil {
			note = err.Error()
			return
		}
		ok = true
		note = "saved"
	}()
	sc.LastRun, sc.LastOK, sc.LastNote = s.Now().UTC(), ok, note
	if err := s.save(ctx, sc); err != nil {
		return View{}, err
	}
	v, _ := s.Get(ctx)
	if !ok {
		return v, errors.New("backup: " + note)
	}
	return v, nil
}

func unsealOpt(b *crypt.Box, v string) (string, error) {
	if v == "" {
		return "", nil
	}
	return b.Unseal(v)
}

// Periodic runs it at 03:30 home time, keyed by day, so catch-up after downtime saves one backup, not several.
func Periodic() jobs.Periodic {
	return jobs.Periodic{Kind: Kind, NextKeys: func(lastDone, now time.Time, home *time.Location) []jobs.Key {
		n := now.In(home)
		at := time.Date(n.Year(), n.Month(), n.Day(), 3, 30, 0, 0, home)
		return []jobs.Key{{Key: Kind + ":" + at.Format("2006-01-02"), RunAt: at}}
	}}
}

// Handler runs the schedule when it is on, and on a weekly plan only on Sundays. A failed run is recorded and the job
// still succeeds, so one bad night does not pile up retries against a target that is down.
func Handler(s *Service, home *time.Location) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) error {
		sc, err := s.load(ctx)
		if err != nil || !sc.Enabled {
			return err
		}
		if sc.Every == "weekly" && s.Now().In(home).Weekday() != time.Sunday {
			return nil
		}
		s.Run(ctx)
		return nil
	}
}
