-- +goose Up
-- Splits, tags, receipts and order itemization (S19.6).

-- Typed tags. A tag with no row here is free-form.
CREATE TABLE tag_defs (
  name text PRIMARY KEY CHECK (name = lower(name) AND length(name) BETWEEN 1 AND 40),
  kind text NOT NULL DEFAULT 'free' CHECK (kind IN ('free', 'trip', 'tax_deductible', 'reimbursable', 'project')),
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Receipts. The file lives in its own table so listing never loads it, and so a
-- retention purge can drop the file and keep what was read from it.
CREATE TABLE receipts (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  filename text NOT NULL,
  mime text NOT NULL,
  size integer NOT NULL,
  sha256 text NOT NULL UNIQUE,
  uploaded_at timestamptz NOT NULL DEFAULT now(),
  merchant text NOT NULL DEFAULT '',
  receipt_date date,
  total bigint,                                  -- cents, positive
  items jsonb NOT NULL DEFAULT '[]',             -- [{desc, amount}]
  source text NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'ocr')),
  txn_id uuid REFERENCES raw_transactions(id),
  match_state text NOT NULL DEFAULT 'unmatched' CHECK (match_state IN ('unmatched', 'suggested', 'confirmed')),
  suggested_txn_id uuid REFERENCES raw_transactions(id),
  file_purged_at timestamptz
);
CREATE INDEX receipts_txn ON receipts (txn_id);

CREATE TABLE receipt_files (
  receipt_id uuid PRIMARY KEY REFERENCES receipts(id) ON DELETE CASCADE,
  data bytea NOT NULL
);

-- What the owner decided each kind of item is, learned only from confirmed itemizations.
CREATE TABLE item_categories (
  item_key text PRIMARY KEY,
  category_id text NOT NULL REFERENCES categories(id),
  n integer NOT NULL DEFAULT 1,
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- Order history lines (an Amazon order CSV), matched to the charges that paid for them.
CREATE TABLE order_lines (
  id bigserial PRIMARY KEY,
  order_id text NOT NULL,
  ordered_on date NOT NULL,
  title text NOT NULL,
  amount bigint NOT NULL CHECK (amount >= 0),    -- cents, what this line cost with tax
  charge_txn_id uuid REFERENCES raw_transactions(id),
  state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'matched', 'itemized')),
  seq integer NOT NULL DEFAULT 0,                 -- the nth identical line of an order, so a re-import adds nothing
  UNIQUE (order_id, title, amount, ordered_on, seq)
);
CREATE INDEX order_lines_charge ON order_lines (charge_txn_id);

-- +goose Down
DROP TABLE order_lines, item_categories, receipt_files, receipts, tag_defs;
