-- +goose Up
-- One row per notification key, so a push is sent at most once per key (a day, a month, a week).
CREATE TABLE notifications_sent (
  key text PRIMARY KEY,
  kind text NOT NULL,
  sent_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notifications_sent_kind ON notifications_sent (kind, sent_at DESC);

-- +goose Down
DROP TABLE notifications_sent;
