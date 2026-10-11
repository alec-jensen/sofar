-- +goose Up
-- The grove starts from the day it is turned on (S19.25). Badges for things done earlier are an opt-in, once:
-- baseline is what the counters read when it was first turned on, and backfilled_on is the day the owner asked for the rest.
ALTER TABLE play_settings ADD COLUMN baseline jsonb, ADD COLUMN backfilled_on date;

-- +goose Down
ALTER TABLE play_settings DROP COLUMN baseline, DROP COLUMN backfilled_on;
