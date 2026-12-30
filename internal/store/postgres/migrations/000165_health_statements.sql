-- What a connected source says is wrong now, so that Marmot can tell it with since when and how fresh that is. health_reads holds the sources that are read again and again, and a source that isn't there isn't read.
CREATE TABLE IF NOT EXISTS health_reads (
    source       VARCHAR(255) PRIMARY KEY,
    provider     VARCHAR(20) NOT NULL,
    -- When the last read that worked began. Null until there is one.
    read_at      TIMESTAMPTZ,
    -- Whether that read brought everything. One cut short says nothing about what it doesn't hold.
    complete     BOOLEAN NOT NULL DEFAULT TRUE,
    next_read_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    failures     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS health_statements (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source      VARCHAR(255) NOT NULL REFERENCES health_reads(source) ON DELETE CASCADE,
    fingerprint VARCHAR(200) NOT NULL,
    -- Null when the source's labels name nothing in the catalog, or more than one thing.
    asset_id    VARCHAR(255) REFERENCES assets(id) ON DELETE CASCADE,
    way         VARCHAR(20) NOT NULL DEFAULT 'watched',
    code        VARCHAR(40) NOT NULL,
    -- The source's own words, which anybody who can write to the source may have written.
    name        TEXT NOT NULL DEFAULT '',
    quote       TEXT NOT NULL DEFAULT '',
    since       TIMESTAMPTZ NOT NULL,
    read_at     TIMESTAMPTZ NOT NULL,
    ended_at    TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS health_statements_open_key ON health_statements (source, fingerprint) WHERE ended_at IS NULL;
CREATE INDEX IF NOT EXISTS health_statements_asset_idx ON health_statements (asset_id);
CREATE INDEX IF NOT EXISTS health_statements_ended_idx ON health_statements (source, ended_at) WHERE ended_at IS NOT NULL;

---- create above / drop below ----

DROP TABLE IF EXISTS health_statements;
DROP TABLE IF EXISTS health_reads;
