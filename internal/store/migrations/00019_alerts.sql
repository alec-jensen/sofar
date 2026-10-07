-- +goose Up
-- Alerts and insights (S19.3): the in-app inbox every alert lands in, which
-- channels each one reached, what the owner dismissed or snoozed, and trials.
CREATE TABLE alert_inbox (
  id bigserial PRIMARY KEY,
  alert_id text NOT NULL,
  key text NOT NULL UNIQUE,
  title text NOT NULL,
  body text NOT NULL DEFAULT '',
  severity integer NOT NULL DEFAULT 0,
  ref text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  read_at timestamptz,
  dismissed_at timestamptz,
  snoozed_until timestamptz,
  delivered jsonb NOT NULL DEFAULT '[]',     -- channels it has reached
  held boolean NOT NULL DEFAULT false         -- waiting for quiet hours or the daily limit to pass
);
CREATE INDEX alert_inbox_created ON alert_inbox (created_at DESC);

CREATE TABLE insight_state (
  key text PRIMARY KEY,
  dismissed_at timestamptz,
  snoozed_until timestamptz
);

CREATE TABLE trials (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL,
  merchant_key text NOT NULL DEFAULT '',
  started_on date NOT NULL,
  converts_on date NOT NULL,
  amount bigint NOT NULL CHECK (amount >= 0),
  state text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'converted', 'cancelled')),
  detected boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE trials, insight_state, alert_inbox;
