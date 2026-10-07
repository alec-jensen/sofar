-- +goose Up
-- Which legacy row became which new row, so the importer is idempotent.
CREATE TABLE legacy_import_map (
  kind text NOT NULL,
  legacy_id text NOT NULL,
  new_id text NOT NULL,
  imported_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (kind, legacy_id)
);

-- +goose Down
DROP TABLE legacy_import_map;
