-- +goose Up
-- Saved reports and the dashboard layout (S19.20).
CREATE TABLE saved_reports (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  spec jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  archived_at timestamptz
);
CREATE UNIQUE INDEX saved_reports_name ON saved_reports (lower(name)) WHERE archived_at IS NULL;

CREATE TABLE dashboard_cards (
  position integer PRIMARY KEY,
  kind text NOT NULL,
  ref text NOT NULL DEFAULT '',          -- a saved search or saved report id for those kinds
  enabled boolean NOT NULL DEFAULT true
);

-- +goose Down
DROP TABLE dashboard_cards, saved_reports;
