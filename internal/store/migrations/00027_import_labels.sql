-- +goose Up
-- The category a migration file gave a row, after the owner mapped it to one of theirs (S19.5). It is never a label:
-- the suggester offers it as a pre-selected suggestion and the owner still reviews the row.
CREATE TABLE import_labels (
  txn_id uuid PRIMARY KEY REFERENCES raw_transactions(id),
  category_id text NOT NULL REFERENCES categories(id),
  source_label text NOT NULL,
  batch_id bigint REFERENCES import_batches(id)
);

-- +goose Down
DROP TABLE import_labels;
