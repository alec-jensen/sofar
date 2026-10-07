-- +goose Up
-- Credit card float (S19.1): what a card will take out of cash, and when. The
-- provider rarely sends these, so the owner can enter them.
CREATE TABLE card_terms (
  account_id uuid PRIMARY KEY REFERENCES accounts(id),
  statement_balance bigint NOT NULL DEFAULT 0 CHECK (statement_balance >= 0),
  current_balance bigint NOT NULL DEFAULT 0 CHECK (current_balance >= 0),
  min_due bigint NOT NULL DEFAULT 0 CHECK (min_due >= 0),
  due_date date,
  credit_limit bigint CHECK (credit_limit IS NULL OR credit_limit > 0),
  source text NOT NULL DEFAULT 'user' CHECK (source IN ('user', 'provider')),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE card_terms;
