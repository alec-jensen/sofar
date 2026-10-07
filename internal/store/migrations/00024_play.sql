-- +goose Up
-- The grove (S19.25). Every table here is the play layer's own; it only ever reads the budget tables.

CREATE TABLE play_settings (
  id integer PRIMARY KEY CHECK (id = 1),
  level text NOT NULL DEFAULT 'full' CHECK (level IN ('off', 'quiet', 'full')),
  enabled_on date,                                  -- play starts from here; earlier days earn nothing
  components jsonb NOT NULL DEFAULT '{"grove":true,"growth":true,"quests":true,"badges":true,"streaks":true,"celebrations":true,"haptics":true,"recap":true}',
  intensity integer NOT NULL DEFAULT 2 CHECK (intensity BETWEEN 0 AND 3),
  taper boolean NOT NULL DEFAULT true,
  notifications boolean NOT NULL DEFAULT false,
  tended_week_days integer NOT NULL DEFAULT 4 CHECK (tended_week_days BETWEEN 1 AND 7),
  rest_until date,                                  -- rest mode: weeks up to here pause the streak
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE play_xp_events (
  id bigserial PRIMARY KEY,
  day date NOT NULL,
  action text NOT NULL,
  ref text NOT NULL DEFAULT '',
  base integer NOT NULL,                            -- the table's value
  growth integer NOT NULL,                          -- after diminishing returns and the daily cap
  UNIQUE (day, action, ref)
);
CREATE INDEX play_xp_day ON play_xp_events (day);

CREATE TABLE play_days (
  day date PRIMARY KEY,
  new_txns integer NOT NULL,
  reviewed integer NOT NULL,
  deliberate integer NOT NULL,
  tended boolean NOT NULL
);

CREATE TABLE play_weeks (
  week_start date PRIMARY KEY,                       -- the Monday, home time
  tended_days integer NOT NULL DEFAULT 0,
  tended boolean NOT NULL DEFAULT false,
  rest boolean NOT NULL DEFAULT false,
  frozen boolean NOT NULL DEFAULT false,
  closed boolean NOT NULL DEFAULT false,
  streak_after integer NOT NULL DEFAULT 0
);

CREATE TABLE play_state (
  id integer PRIMARY KEY CHECK (id = 1),
  streak integer NOT NULL DEFAULT 0,
  longest integer NOT NULL DEFAULT 0,
  freezes integer NOT NULL DEFAULT 0,
  tended_weeks_total integer NOT NULL DEFAULT 0,
  since_freeze integer NOT NULL DEFAULT 0,           -- tended weeks since the last freeze was earned
  settled_through date
);

CREATE TABLE play_awards (
  key text PRIMARY KEY,
  family text NOT NULL,
  title text NOT NULL,
  evidence text NOT NULL,                            -- "earned oct 2026: your first goal reached 100%"
  detail jsonb NOT NULL DEFAULT '{}',
  secret boolean NOT NULL DEFAULT false,
  earned_on date NOT NULL
);

CREATE TABLE play_quests (
  week_start date NOT NULL,
  kind text NOT NULL,
  title text NOT NULL,
  state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'rotated')),
  done_on date,
  user_defined boolean NOT NULL DEFAULT false,
  PRIMARY KEY (week_start, kind)
);

CREATE TABLE grove_state (
  id integer PRIMARY KEY CHECK (id = 1),
  state jsonb NOT NULL,
  computed_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE cancellations ADD COLUMN verified_on date;

-- +goose Down
ALTER TABLE cancellations DROP COLUMN verified_on;
DROP TABLE grove_state, play_quests, play_awards, play_state, play_weeks, play_days, play_xp_events, play_settings;
