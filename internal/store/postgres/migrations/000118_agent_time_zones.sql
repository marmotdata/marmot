-- The time zone an agent's schedule is read in, so that 9:00 stays 9:00 there when the clocks change. Empty is UTC, which every schedule was in before.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS time_zone TEXT NOT NULL DEFAULT '';

---- create above / drop below ----

ALTER TABLE tasks DROP COLUMN IF EXISTS time_zone;
