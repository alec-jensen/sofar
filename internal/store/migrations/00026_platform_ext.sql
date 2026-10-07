-- +goose Up
-- Platform: API tokens, webhooks, sessions metadata, login history, passkeys, assistant (M11).

CREATE TABLE api_tokens (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  token_hash text NOT NULL UNIQUE,                  -- sha256 of the token; the token itself is shown once
  prefix text NOT NULL,                             -- the first characters, so the owner can tell tokens apart
  scopes text[] NOT NULL,
  rate_per_min integer NOT NULL DEFAULT 120 CHECK (rate_per_min BETWEEN 1 AND 6000),
  expires_at timestamptz,
  last_used_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz
);

CREATE TABLE webhooks (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  url text NOT NULL,
  secret_sealed text NOT NULL,                      -- sealed with the encryption key, never returned
  events text[] NOT NULL,
  allow_private boolean NOT NULL DEFAULT false,
  enabled boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);

CREATE TABLE webhook_deliveries (
  id bigserial PRIMARY KEY,
  webhook_id uuid NOT NULL REFERENCES webhooks(id),
  event text NOT NULL,
  payload jsonb NOT NULL,
  attempts integer NOT NULL DEFAULT 0,
  state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'delivered', 'failed')),
  next_at timestamptz NOT NULL DEFAULT now(),
  last_status integer,
  last_error text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  delivered_at timestamptz
);
CREATE INDEX webhook_deliveries_due ON webhook_deliveries (next_at) WHERE state = 'pending';

CREATE TABLE login_history (
  id bigserial PRIMARY KEY,
  at timestamptz NOT NULL DEFAULT now(),
  kind text NOT NULL CHECK (kind IN ('login', 'failed', 'passkey', 'oidc', 'panic', 'logout')),
  ip_hint text NOT NULL DEFAULT '',
  user_agent text NOT NULL DEFAULT '',
  new_device boolean NOT NULL DEFAULT false
);

CREATE TABLE trusted_devices (
  fingerprint text PRIMARY KEY,                     -- hash of the user agent family and the owner's confirmation
  label text NOT NULL DEFAULT '',
  first_seen_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE passkeys (
  id bytea PRIMARY KEY,                             -- the credential id
  label text NOT NULL DEFAULT '',
  credential jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz
);

ALTER TABLE sessions ADD COLUMN stepped_up_at timestamptz;

CREATE TABLE assistant_audit (
  id bigserial PRIMARY KEY,
  at timestamptz NOT NULL DEFAULT now(),
  kind text NOT NULL,                               -- prompt, tool, suggest
  scope text NOT NULL,
  detail jsonb NOT NULL
);
CREATE TRIGGER assistant_audit_no_change BEFORE UPDATE OR DELETE ON assistant_audit
  FOR EACH ROW EXECUTE FUNCTION audit_log_append_only();

-- +goose Down
DROP TABLE assistant_audit, passkeys, trusted_devices, login_history, webhook_deliveries, webhooks, api_tokens;
ALTER TABLE sessions DROP COLUMN stepped_up_at;
