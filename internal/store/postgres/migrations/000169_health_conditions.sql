-- A source may say that something is wrong without saying since when, and which kinds of thing it could not read. settings is a keyed hash of what the source was last read with, since what another read lacks is only over if it looked at the same things.
ALTER TABLE health_statements ADD COLUMN IF NOT EXISTS since_known BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE health_reads ADD COLUMN IF NOT EXISTS not_read TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE health_reads ADD COLUMN IF NOT EXISTS settings BYTEA;

---- create above / drop below ----

ALTER TABLE health_reads DROP COLUMN IF EXISTS settings;
ALTER TABLE health_reads DROP COLUMN IF EXISTS not_read;
ALTER TABLE health_statements DROP COLUMN IF EXISTS since_known;
