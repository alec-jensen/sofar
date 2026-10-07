-- +goose Up
-- Subscription and bill intelligence (S19.10): cancellations to verify, a cancel guide the owner keeps,
-- and negotiations with their outcomes. Trials live in `trials` (migration 00019).

CREATE TABLE cancellations (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  merchant_key text NOT NULL,
  item_id uuid,
  cancelled_on date NOT NULL,
  state text NOT NULL DEFAULT 'watching' CHECK (state IN ('watching', 'verified', 'charged', 'closed')),
  last_charge_on date,
  last_charge_amount bigint,
  note text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE cancel_guides (
  name text PRIMARY KEY CHECK (name = lower(name) AND length(name) BETWEEN 1 AND 80),
  url text NOT NULL DEFAULT '',
  phone text NOT NULL DEFAULT '',
  steps text NOT NULL DEFAULT '' CHECK (length(steps) <= 4000),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE negotiations (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  item_id uuid,
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  started_on date NOT NULL,
  old_amount bigint NOT NULL CHECK (old_amount >= 0),
  asked_amount bigint NOT NULL DEFAULT 0 CHECK (asked_amount >= 0),
  outcome text NOT NULL DEFAULT 'open' CHECK (outcome IN ('open', 'won', 'partial', 'lost')),
  new_amount bigint,
  note text NOT NULL DEFAULT '' CHECK (length(note) <= 2000),
  closed_on date
);

-- +goose Down
DROP TABLE negotiations, cancel_guides, cancellations;
