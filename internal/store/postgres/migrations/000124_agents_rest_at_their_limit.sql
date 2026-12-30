-- Until when an agent starts no runs because its monthly limit is spent. A time that has passed means nothing.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS limit_reached_until TIMESTAMPTZ;

---- create above / drop below ----

ALTER TABLE tasks DROP COLUMN IF EXISTS limit_reached_until;
