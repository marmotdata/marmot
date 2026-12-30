-- A source may say that something is wrong without saying since when, and which kinds of thing it could not read.
ALTER TABLE health_statements ADD COLUMN IF NOT EXISTS since_known BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE health_reads ADD COLUMN IF NOT EXISTS not_read TEXT[] NOT NULL DEFAULT '{}';

---- create above / drop below ----

ALTER TABLE health_reads DROP COLUMN IF EXISTS not_read;
ALTER TABLE health_statements DROP COLUMN IF EXISTS since_known;
