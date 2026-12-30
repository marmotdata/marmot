-- What Marmot measured of a table's columns by itself, one row for each column, kind of measurement and source, which the next one replaces. A row with an empty field_path is about the table: when it was last looked at, and why not when that failed. A schema cannot hold these, since plugins rewrite it on every run. statement and query_id say what was run.
CREATE TABLE IF NOT EXISTS asset_facts (
    asset_id    VARCHAR(255) NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    schema_name VARCHAR(255) NOT NULL DEFAULT '',
    field_path  TEXT         NOT NULL,
    kind        VARCHAR(20)  NOT NULL,
    fact        JSONB        NOT NULL,
    column_type TEXT         NOT NULL DEFAULT '',
    source      VARCHAR(255) NOT NULL,
    statement   TEXT         NOT NULL DEFAULT '',
    query_id    UUID,
    measured_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    PRIMARY KEY (asset_id, schema_name, field_path, kind, source)
);

-- For deleting what is too old and all that is of one source.
CREATE INDEX IF NOT EXISTS idx_asset_facts_source ON asset_facts (source, measured_at);

-- Whether Marmot measures a source's tables after a pipeline run. NULL is nobody having chosen, which the server's own default then decides.
ALTER TABLE ingestion_schedules ADD COLUMN IF NOT EXISTS check_tables BOOLEAN;

---- create above / drop below ----

ALTER TABLE ingestion_schedules DROP COLUMN IF EXISTS check_tables;
DROP TABLE IF EXISTS asset_facts;
