-- The link of a page for people outside Marmot, one at most. Only a hash of what the link holds is kept, so nobody can open one with what is in the database.
CREATE TABLE IF NOT EXISTS page_links (
    page_id    UUID PRIMARY KEY REFERENCES pages(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL,
    ends_at    TIMESTAMPTZ NOT NULL,
    openings   BIGINT NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS page_links_ends_at_idx ON page_links (ends_at);

-- A link ends when its page's owner is switched off, and does not open again when they come back.
CREATE OR REPLACE FUNCTION end_page_links_of_owner() RETURNS TRIGGER AS $$
BEGIN
    DELETE FROM page_links USING pages WHERE pages.id = page_links.page_id AND pages.owner_id = NEW.id;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS page_links_end_with_owner ON users;
CREATE TRIGGER page_links_end_with_owner
    AFTER UPDATE OF active ON users
    FOR EACH ROW WHEN (OLD.active AND NOT NEW.active)
    EXECUTE FUNCTION end_page_links_of_owner();

---- create above / drop below ----

DROP TRIGGER IF EXISTS page_links_end_with_owner ON users;
DROP FUNCTION IF EXISTS end_page_links_of_owner();
DROP TABLE IF EXISTS page_links;
