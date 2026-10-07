-- +goose Up
-- Extended systems (M10): exchange rates, manual assets, holdings, debts, trips, tax, soft targets.

-- Exchange rates, cached by the day they were asked for; source_date is the day the source actually priced
-- (a weekend or holiday is priced on the last business day).
CREATE TABLE fx_rates (
  on_date date NOT NULL,
  base text NOT NULL CHECK (length(base) = 3),
  quote text NOT NULL CHECK (length(quote) = 3),
  rate_e9 bigint NOT NULL CHECK (rate_e9 > 0),       -- how many quote units one base unit buys, times 1e9
  source_date date NOT NULL,
  source text NOT NULL DEFAULT 'frankfurter',
  fetched_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (on_date, base, quote)
);

CREATE TABLE manual_assets (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  kind text NOT NULL CHECK (kind IN ('asset', 'liability')),
  category text NOT NULL DEFAULT 'other' CHECK (category IN ('home', 'vehicle', 'valuables', 'cash', 'loan', 'other')),
  currency text NOT NULL DEFAULT 'USD',
  created_at timestamptz NOT NULL DEFAULT now(),
  archived_at timestamptz
);

CREATE TABLE asset_valuations (
  asset_id uuid NOT NULL REFERENCES manual_assets(id) ON DELETE CASCADE,
  on_date date NOT NULL,
  value bigint NOT NULL CHECK (value >= 0),
  PRIMARY KEY (asset_id, on_date)
);

-- Holdings, from the Bridge extension where an institution provides them, or entered by hand. The account's
-- balance already includes their market value: holdings are never summed on top of it.
CREATE TABLE holdings (
  id bigserial PRIMARY KEY,
  account_id uuid NOT NULL REFERENCES accounts(id),
  symbol text NOT NULL CHECK (length(symbol) BETWEEN 1 AND 20),
  shares_e6 bigint NOT NULL CHECK (shares_e6 >= 0),         -- shares times 1e6
  market_value bigint NOT NULL CHECK (market_value >= 0),   -- cents
  cost_basis bigint,                                        -- reported total cost basis, cents
  price_e4 bigint,                                          -- per-share purchase price in cents times 1e4
  source text NOT NULL DEFAULT 'manual' CHECK (source IN ('bridge', 'manual')),
  as_of date NOT NULL,
  UNIQUE (account_id, symbol)
);

-- Debts: a liability account or a loan, with the numbers a payoff plan needs.
CREATE TABLE debts (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  account_id uuid REFERENCES accounts(id),
  apr_bp integer NOT NULL CHECK (apr_bp BETWEEN 0 AND 10000),   -- annual rate in basis points
  minimum bigint NOT NULL CHECK (minimum >= 0),
  balance bigint NOT NULL CHECK (balance >= 0),                 -- used when no account balance is available
  principal bigint,                                             -- loans: the original amount
  term_months integer,                                          -- loans
  started_on date,
  priority integer NOT NULL DEFAULT 100,
  paid_off_on date,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE trips (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  destination text NOT NULL DEFAULT '',
  starts_on date NOT NULL,
  ends_on date NOT NULL CHECK (ends_on >= starts_on),
  tag text NOT NULL CHECK (tag = lower(tag) AND length(tag) BETWEEN 1 AND 40),
  goal_id uuid,
  soft_target bigint CHECK (soft_target IS NULL OR soft_target >= 0),
  currency text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  archived_at timestamptz
);

CREATE TABLE tax_settings (
  id integer PRIMARY KEY CHECK (id = 1),
  enabled boolean NOT NULL DEFAULT false,
  set_aside_bp integer NOT NULL DEFAULT 0 CHECK (set_aside_bp BETWEEN 0 AND 10000),
  reminder_dates jsonb NOT NULL DEFAULT '[]'
);

CREATE TABLE mileage_log (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  on_date date NOT NULL,
  miles_e1 integer NOT NULL CHECK (miles_e1 > 0),             -- tenths of a mile
  purpose text NOT NULL DEFAULT '' CHECK (length(purpose) <= 200),
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Soft targets: informational, never an input to the plan.
CREATE TABLE soft_targets (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  scope text NOT NULL CHECK (scope IN ('category', 'group', 'tag', 'trip')),
  ref text NOT NULL,
  period text NOT NULL DEFAULT 'monthly' CHECK (period IN ('monthly', 'rolling30')),
  amount bigint NOT NULL CHECK (amount > 0),
  alert_pct integer NOT NULL DEFAULT 90 CHECK (alert_pct BETWEEN 1 AND 200),
  created_at timestamptz NOT NULL DEFAULT now(),
  archived_at timestamptz
);

-- +goose Down
DROP TABLE soft_targets, mileage_log, tax_settings, trips, debts, holdings, asset_valuations, manual_assets, fx_rates;
