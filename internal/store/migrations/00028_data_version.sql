-- +goose Up
-- data_version counts changes to anything a recompute or the hero screen reads. A change to any of these tables bumps
-- it once per statement, in the same transaction as the change, so a reader can ask "has anything changed since I
-- last looked?" with one tiny query instead of loading ten years of history to find out (A9.8).
CREATE TABLE data_version (
  id integer PRIMARY KEY CHECK (id = 1),
  n bigint NOT NULL
);
INSERT INTO data_version (id, n) VALUES (1, 1);

-- +goose StatementBegin
CREATE FUNCTION bump_data_version() RETURNS trigger AS $$
BEGIN
  UPDATE data_version SET n = n + 1 WHERE id = 1;
  RETURN NULL;
END $$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER events_version AFTER INSERT OR UPDATE OR DELETE ON events FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER events_version_truncate AFTER TRUNCATE ON events FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER raw_transactions_version AFTER INSERT OR UPDATE OR DELETE ON raw_transactions FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER raw_transactions_version_truncate AFTER TRUNCATE ON raw_transactions FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER links_version AFTER INSERT OR UPDATE OR DELETE ON links FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER links_version_truncate AFTER TRUNCATE ON links FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER txn_splits_version AFTER INSERT OR UPDATE OR DELETE ON txn_splits FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER txn_splits_version_truncate AFTER TRUNCATE ON txn_splits FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER transaction_overlays_version AFTER INSERT OR UPDATE OR DELETE ON transaction_overlays FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER transaction_overlays_version_truncate AFTER TRUNCATE ON transaction_overlays FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER hidden_tombstones_version AFTER INSERT OR UPDATE OR DELETE ON hidden_tombstones FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER hidden_tombstones_version_truncate AFTER TRUNCATE ON hidden_tombstones FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER category_groups_version AFTER INSERT OR UPDATE OR DELETE ON category_groups FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER category_groups_version_truncate AFTER TRUNCATE ON category_groups FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER categories_version AFTER INSERT OR UPDATE OR DELETE ON categories FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER categories_version_truncate AFTER TRUNCATE ON categories FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER recurring_items_version AFTER INSERT OR UPDATE OR DELETE ON recurring_items FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER recurring_items_version_truncate AFTER TRUNCATE ON recurring_items FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER recurring_suppressions_version AFTER INSERT OR UPDATE OR DELETE ON recurring_suppressions FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER recurring_suppressions_version_truncate AFTER TRUNCATE ON recurring_suppressions FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER recurring_links_version AFTER INSERT OR UPDATE OR DELETE ON recurring_links FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER recurring_links_version_truncate AFTER TRUNCATE ON recurring_links FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER goals_version AFTER INSERT OR UPDATE OR DELETE ON goals FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER goals_version_truncate AFTER TRUNCATE ON goals FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER accounts_version AFTER INSERT OR UPDATE OR DELETE ON accounts FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER accounts_version_truncate AFTER TRUNCATE ON accounts FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER config_versions_version AFTER INSERT OR UPDATE OR DELETE ON config_versions FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER config_versions_version_truncate AFTER TRUNCATE ON config_versions FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER import_batches_version AFTER INSERT OR UPDATE OR DELETE ON import_batches FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER import_batches_version_truncate AFTER TRUNCATE ON import_batches FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER tax_settings_version AFTER INSERT OR UPDATE OR DELETE ON tax_settings FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER tax_settings_version_truncate AFTER TRUNCATE ON tax_settings FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
-- settings holds a lot that has nothing to do with the numbers (cursors, preferences), and some of it changes every
-- minute, so only the keys a recompute reads count
CREATE TRIGGER settings_version_ins AFTER INSERT OR UPDATE ON settings FOR EACH ROW WHEN (NEW.key IN ('home_currency', 'recurring_occurrence_threshold')) EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER settings_version_del AFTER DELETE ON settings FOR EACH ROW WHEN (OLD.key IN ('home_currency', 'recurring_occurrence_threshold')) EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER settings_version_truncate AFTER TRUNCATE ON settings FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER receivables_version AFTER INSERT OR UPDATE OR DELETE ON receivables FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER receivables_version_truncate AFTER TRUNCATE ON receivables FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER fx_rates_version AFTER INSERT OR UPDATE OR DELETE ON fx_rates FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();
CREATE TRIGGER fx_rates_version_truncate AFTER TRUNCATE ON fx_rates FOR EACH STATEMENT EXECUTE FUNCTION bump_data_version();

-- The ledger pages newest first by (posted_on, id); without this index every page sorted the whole table.
CREATE INDEX raw_transactions_posted_all_idx ON raw_transactions (posted_on DESC, id DESC);
CREATE INDEX raw_transactions_last_seen_idx ON raw_transactions (last_seen_at);
-- the pending strip, the cash check and "safe to spend after pending" read only the few pending rows
CREATE INDEX raw_transactions_pending_idx ON raw_transactions (id) WHERE pending AND retired_at IS NULL;

-- +goose Down
DROP INDEX raw_transactions_last_seen_idx;
DROP INDEX raw_transactions_pending_idx;
DROP INDEX raw_transactions_posted_all_idx;
DROP TRIGGER events_version ON events;
DROP TRIGGER events_version_truncate ON events;
DROP TRIGGER raw_transactions_version ON raw_transactions;
DROP TRIGGER raw_transactions_version_truncate ON raw_transactions;
DROP TRIGGER links_version ON links;
DROP TRIGGER links_version_truncate ON links;
DROP TRIGGER txn_splits_version ON txn_splits;
DROP TRIGGER txn_splits_version_truncate ON txn_splits;
DROP TRIGGER transaction_overlays_version ON transaction_overlays;
DROP TRIGGER transaction_overlays_version_truncate ON transaction_overlays;
DROP TRIGGER hidden_tombstones_version ON hidden_tombstones;
DROP TRIGGER hidden_tombstones_version_truncate ON hidden_tombstones;
DROP TRIGGER category_groups_version ON category_groups;
DROP TRIGGER category_groups_version_truncate ON category_groups;
DROP TRIGGER categories_version ON categories;
DROP TRIGGER categories_version_truncate ON categories;
DROP TRIGGER recurring_items_version ON recurring_items;
DROP TRIGGER recurring_items_version_truncate ON recurring_items;
DROP TRIGGER recurring_suppressions_version ON recurring_suppressions;
DROP TRIGGER recurring_suppressions_version_truncate ON recurring_suppressions;
DROP TRIGGER recurring_links_version ON recurring_links;
DROP TRIGGER recurring_links_version_truncate ON recurring_links;
DROP TRIGGER goals_version ON goals;
DROP TRIGGER goals_version_truncate ON goals;
DROP TRIGGER accounts_version ON accounts;
DROP TRIGGER accounts_version_truncate ON accounts;
DROP TRIGGER config_versions_version ON config_versions;
DROP TRIGGER config_versions_version_truncate ON config_versions;
DROP TRIGGER import_batches_version ON import_batches;
DROP TRIGGER import_batches_version_truncate ON import_batches;
DROP TRIGGER tax_settings_version ON tax_settings;
DROP TRIGGER tax_settings_version_truncate ON tax_settings;
DROP TRIGGER settings_version_ins ON settings;
DROP TRIGGER settings_version_del ON settings;
DROP TRIGGER settings_version_truncate ON settings;
DROP TRIGGER receivables_version ON receivables;
DROP TRIGGER receivables_version_truncate ON receivables;
DROP TRIGGER fx_rates_version ON fx_rates;
DROP TRIGGER fx_rates_version_truncate ON fx_rates;
DROP FUNCTION bump_data_version();
DROP TABLE data_version;
