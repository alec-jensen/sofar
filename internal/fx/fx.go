// Package fx holds exchange rates (S19.14): a pluggable source (Frankfurter by default), a daily cache so a
// plan never waits on the network, the last-available-rate rule for weekends and holidays, and integer
// conversion. Foreign accounts are converted at the transaction date for the plan; the bank-charged amount
// on a home-currency account is always authoritative and is never converted.
package fx

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/money"
	"github.com/alec-jensen/sofar/internal/netguard"
)

// ErrNoRate means no rate is known for that pair, even an older one.
var ErrNoRate = errors.New("fx: no rate known")

// Source prices one currency in another on a day. A weekend or holiday is priced on the last business day,
// which is returned as asOf.
type Source interface {
	Rate(ctx context.Context, day civil.Date, base, quote string) (rateE9 int64, asOf civil.Date, err error)
}

// Frankfurter is the default source: a free, open-source rates API with no key that can be self-hosted.
type Frankfurter struct {
	BaseURL string // default https://api.frankfurter.dev
	Client  *http.Client
}

// NewFrankfurter builds the source with the outbound client from netguard.
func NewFrankfurter() *Frankfurter {
	return &Frankfurter{BaseURL: "https://api.frankfurter.dev", Client: netguard.NewOutboundClient()}
}

// Rate asks Frankfurter for one day.
func (f *Frankfurter) Rate(ctx context.Context, day civil.Date, base, quote string) (int64, civil.Date, error) {
	u := fmt.Sprintf("%s/v1/%s?base=%s&symbols=%s", strings.TrimSuffix(f.BaseURL, "/"), day.String(), url.QueryEscape(base), url.QueryEscape(quote))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, civil.Date{}, err
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return 0, civil.Date{}, errors.New("fx: the rates source could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, civil.Date{}, fmt.Errorf("fx: the rates source answered HTTP %d", resp.StatusCode)
	}
	var out struct {
		Date  string             `json:"date"`
		Rates map[string]float64 `json:"rates"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return 0, civil.Date{}, errors.New("fx: the rates source's answer could not be read")
	}
	r, ok := out.Rates[strings.ToUpper(quote)]
	asOf, derr := civil.ParseDate(out.Date)
	if !ok || r <= 0 || derr != nil {
		return 0, civil.Date{}, errors.New("fx: the rates source had no rate for that pair")
	}
	return int64(r*1e9 + 0.5), asOf, nil
}

// Service caches and converts.
type Service struct {
	DB     *sql.DB
	Source Source
	Now    func() time.Time
	Home   *time.Location
}

// New builds a Service. A nil source means rates come only from the cache and from what the owner entered.
func New(db *sql.DB, src Source, home *time.Location) *Service {
	if home == nil {
		home = time.UTC
	}
	return &Service{DB: db, Source: src, Now: time.Now, Home: home}
}

func (s *Service) today() civil.Date { return civil.DateOf(s.Now().In(s.Home)) }

// HomeCurrency is the currency the plan is computed in (default USD).
func (s *Service) HomeCurrency(ctx context.Context) string {
	var raw []byte
	c := "USD"
	if s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='home_currency'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &c)
	}
	return c
}

// SetHomeCurrency stores it.
func (s *Service) SetHomeCurrency(ctx context.Context, c string) error {
	c = strings.ToUpper(strings.TrimSpace(c))
	if len(c) != 3 {
		return fmt.Errorf("fx: a currency is a three letter code")
	}
	raw, _ := json.Marshal(c)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('home_currency',$1) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, raw)
	return err
}

// Convert multiplies an amount by a rate (rateE9 is quote units per base unit times 1e9), rounding half away from zero.
func Convert(amount money.Cents, rateE9 int64) money.Cents {
	if rateE9 == 1_000_000_000 {
		return amount
	}
	neg := amount < 0
	a := int64(amount)
	if neg {
		a = -a
	}
	// a * rate / 1e9 without overflowing: split a
	q, r := a/1_000_000_000, a%1_000_000_000
	v := q*rateE9 + (r*rateE9+500_000_000)/1_000_000_000
	if neg {
		v = -v
	}
	return money.Cents(v)
}

// Rate returns the rate to convert base into quote on a day. It reads the cache; on a miss it asks the source
// once and remembers the answer (under the day asked, with the day the source priced); if the source is down it
// uses the latest rate known on or before the day. Same currency is always 1.
func (s *Service) Rate(ctx context.Context, day civil.Date, base, quote string) (int64, error) {
	base, quote = strings.ToUpper(base), strings.ToUpper(quote)
	if base == quote {
		return 1_000_000_000, nil
	}
	var r int64
	err := s.DB.QueryRowContext(ctx, `SELECT rate_e9 FROM fx_rates WHERE on_date=$1::date AND base=$2 AND quote=$3`, day.String(), base, quote).Scan(&r)
	if err == nil {
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if s.Source != nil && !day.After(s.today()) {
		if rate, asOf, serr := s.Source.Rate(ctx, day, base, quote); serr == nil {
			if _, err = s.DB.ExecContext(ctx, `INSERT INTO fx_rates (on_date, base, quote, rate_e9, source_date) VALUES ($1::date,$2,$3,$4,$5::date) ON CONFLICT DO NOTHING`, day.String(), base, quote, rate, asOf.String()); err != nil {
				return 0, err
			}
			return rate, nil
		}
	}
	return s.lastKnown(ctx, s.DB, day, base, quote)
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) lastKnown(ctx context.Context, q querier, day civil.Date, base, quote string) (int64, error) {
	var r int64
	err := q.QueryRowContext(ctx, `SELECT rate_e9 FROM fx_rates WHERE base=$1 AND quote=$2 AND on_date <= $3::date ORDER BY on_date DESC LIMIT 1`, base, quote, day.String()).Scan(&r)
	if errors.Is(err, sql.ErrNoRows) {
		// an older pair the other way round, inverted
		var inv int64
		if e2 := q.QueryRowContext(ctx, `SELECT rate_e9 FROM fx_rates WHERE base=$2 AND quote=$1 AND on_date <= $3::date ORDER BY on_date DESC LIMIT 1`, base, quote, day.String()).Scan(&inv); e2 == nil && inv > 0 {
			return int64(1e18 / float64(inv)), nil
		}
		return 0, ErrNoRate
	}
	return r, err
}

// ConvertAt converts an amount between currencies at a day.
func (s *Service) ConvertAt(ctx context.Context, amount money.Cents, day civil.Date, from, to string) (money.Cents, error) {
	r, err := s.Rate(ctx, day, from, to)
	if err != nil {
		return amount, err
	}
	return Convert(amount, r), nil
}

// Cache is every rate known, for converting in memory without touching the network or the database again.
type Cache struct {
	rates map[string][]point // "EUR>USD" sorted by day
}

type point struct {
	day  civil.Date
	rate int64
}

// LoadCache reads all cached rates.
func LoadCache(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (*Cache, error) {
	rows, err := q.QueryContext(ctx, `SELECT on_date, base, quote, rate_e9 FROM fx_rates ORDER BY on_date`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c := &Cache{rates: map[string][]point{}}
	for rows.Next() {
		var d time.Time
		var b, qt string
		var r int64
		if err = rows.Scan(&d, &b, &qt, &r); err != nil {
			return nil, err
		}
		k := b + ">" + qt
		c.rates[k] = append(c.rates[k], point{civil.DateOf(d), r})
	}
	return c, rows.Err()
}

// Lookup returns the rate on a day, or the latest one before it (the weekend rule), or false.
func (c *Cache) Lookup(day civil.Date, base, quote string) (int64, bool) {
	if base == quote {
		return 1_000_000_000, true
	}
	if c == nil {
		return 0, false
	}
	best := int64(0)
	for _, p := range c.rates[base+">"+quote] {
		if p.day.After(day) {
			break
		}
		best = p.rate
	}
	if best > 0 {
		return best, true
	}
	var inv int64
	for _, p := range c.rates[quote+">"+base] {
		if p.day.After(day) {
			break
		}
		inv = p.rate
	}
	if inv > 0 {
		return int64(1e18 / float64(inv)), true
	}
	return 0, false
}

// Refresh fetches today's rate for every foreign currency in use, so the cache is warm before the plan needs it.
func (s *Service) Refresh(ctx context.Context) (int, error) {
	if s.Source == nil {
		return 0, nil
	}
	home := s.HomeCurrency(ctx)
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT currency FROM accounts WHERE active AND currency <> $1`, home)
	if err != nil {
		return 0, err
	}
	var cs []string
	for rows.Next() {
		var c string
		rows.Scan(&c)
		cs = append(cs, c)
	}
	rows.Close()
	n := 0
	for _, c := range cs {
		if _, err := s.Rate(ctx, s.today(), c, home); err == nil {
			n++
		}
	}
	return n, nil
}

// IsFee says whether a description is a currency conversion or foreign transaction fee.
func IsFee(desc string) bool {
	d := strings.ToLower(desc)
	for _, w := range []string{"foreign transaction fee", "foreign exchange fee", "fx fee", "currency conversion fee", "international transaction fee", "intl transaction fee", "cross border fee", "cross-border fee"} {
		if strings.Contains(d, w) {
			return true
		}
	}
	return false
}
