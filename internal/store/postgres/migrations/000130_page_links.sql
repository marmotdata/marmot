-- The link of a page for people outside Marmot, one at most. Only a hash of what the link holds is kept, so nobody can open one with what is in the database.
CREATE TABLE IF NOT EXISTS page_links (
    page_id    UUID PRIMARY KEY REFERENCES pages(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL,
    ends_at    TIMESTAMPTZ NOT NULL,
    openings   BIGINT NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS page_links_ends_at_idx ON page_links (ends_at);

---- create above / drop below ----

DROP TABLE IF EXISTS page_links;
