-- +goose Up
-- Sync (S15): connections (the access URL is stored encrypted and never leaves
-- the server), the persisted request budget, sync runs, coverage and balances.
CREATE TABLE connections (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  provider text NOT NULL DEFAULT 'simplefin',
  access_sealed bytea NOT NULL,                       -- the access URL, encrypted
  budget_key text NOT NULL,                           -- a fingerprint of the access URL, for the request budget
  bridge_host text NOT NULL,
  status text NOT NULL DEFAULT 'ok' CHECK (status IN ('ok', 'auth_failed', 'subscription', 'paused')),
  last_ok_at timestamptz,
  last_error text NOT NULL DEFAULT '',
  window_days integer NOT NULL DEFAULT 45,            -- the window the bridge recommended
  backfill_done boolean NOT NULL DEFAULT false,
  backfill_cursor date,                               -- how far back the walk has reached
  created_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);

-- the token bucket: one row per request, over a rolling window (ADR-0020)
CREATE TABLE provider_budget (
  id bigserial PRIMARY KEY,
  key text NOT NULL,
  taken_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX provider_budget_key ON provider_budget (key, taken_at);

CREATE TABLE provider_pause (
  key text PRIMARY KEY,
  paused_until timestamptz NOT NULL
);

CREATE TABLE sync_runs (
  id bigserial PRIMARY KEY,
  connection_id uuid REFERENCES connections(id),
  kind text NOT NULL CHECK (kind IN ('scheduled', 'manual', 'backfill', 'claim')),
  slot text NOT NULL DEFAULT '',
  started_at timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  window_start timestamptz,
  window_end timestamptz,
  requested_pending boolean NOT NULL DEFAULT false,
  requests integer NOT NULL DEFAULT 0,
  errlist jsonb NOT NULL DEFAULT '[]',
  result text NOT NULL DEFAULT '',
  inserted integer NOT NULL DEFAULT 0,
  updated integer NOT NULL DEFAULT 0
);
CREATE INDEX sync_runs_started ON sync_runs (started_at DESC);

-- what each account's data covers (S13)
CREATE TABLE account_coverage (
  account_id uuid PRIMARY KEY REFERENCES accounts(id),
  earliest_date date,
  last_success_at timestamptz,
  gap_from date,                                      -- a stretch the bridge could not return
  gap_to date
);

CREATE TABLE balance_snapshots (
  id bigserial PRIMARY KEY,
  account_id uuid NOT NULL REFERENCES accounts(id),
  balance bigint,
  available bigint,
  balance_date timestamptz,
  pulled_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX balance_snapshots_account ON balance_snapshots (account_id, pulled_at DESC);

-- ingest: a retired row is a pending item that posted (carried over) or never did
ALTER TABLE raw_transactions ADD COLUMN retired_at timestamptz;
ALTER TABLE raw_transactions ADD COLUMN retired_reason text NOT NULL DEFAULT '';
ALTER TABLE raw_transactions ADD COLUMN retired_into uuid REFERENCES raw_transactions(id);
ALTER TABLE raw_transactions ADD COLUMN possible_duplicate_of uuid REFERENCES raw_transactions(id);
ALTER TABLE accounts ADD COLUMN disconnected_at timestamptz;

-- +goose Down
ALTER TABLE accounts DROP COLUMN disconnected_at;
ALTER TABLE raw_transactions DROP COLUMN possible_duplicate_of, DROP COLUMN retired_into, DROP COLUMN retired_reason, DROP COLUMN retired_at;
DROP TABLE balance_snapshots, account_coverage, sync_runs, provider_pause, provider_budget, connections;
