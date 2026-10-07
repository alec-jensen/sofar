-- +goose Up
-- Saved searches, smart lists and saved views (S19.4). A view can be pinned as a dashboard card.
CREATE TABLE saved_searches (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  query text NOT NULL CHECK (length(query) <= 500),
  kind text NOT NULL DEFAULT 'search' CHECK (kind IN ('search', 'list', 'view')),
  on_dashboard boolean NOT NULL DEFAULT false,
  sort integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  archived_at timestamptz
);
CREATE UNIQUE INDEX saved_searches_name ON saved_searches (lower(name)) WHERE archived_at IS NULL;

-- +goose Down
DROP TABLE saved_searches;
