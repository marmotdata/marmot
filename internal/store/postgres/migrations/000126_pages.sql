-- Pages people make from what their data answered. A page is a list of parts drawn by Marmot, beside a stored copy of the results it shows, so looking at one never runs a query.

-- owner_id has no foreign key, so a page is not lost in the moment an account is removed. Nobody opens one whose owner is gone, so it is archived and then deleted like any other page nobody uses.
CREATE TABLE IF NOT EXISTS pages (
    id              UUID PRIMARY KEY,
    owner_id        UUID NOT NULL,
    -- The chat message that asked the question the page answers, so one answer makes one page.
    made_from       BIGINT,
    current_version INTEGER NOT NULL,
    -- The highest version ever given out. A number is never used twice, also after an undo.
    last_version    INTEGER NOT NULL,
    -- Set while the page's queries run, so one page is refreshed once at a time on any replica; a refresh that died leaves it to lapse.
    busy_until      TIMESTAMPTZ,
    last_viewed_at  TIMESTAMPTZ NOT NULL,
    archived_at     TIMESTAMPTZ,
    -- When the owner was told that an archived page is about to be deleted.
    warned_at       TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS pages_owner_idx ON pages (owner_id, last_viewed_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS pages_made_from_idx ON pages (owner_id, made_from) WHERE made_from IS NOT NULL;

-- What one run of a page's queries returned: every statement with its rows, compressed and encrypted, written once and never changed. class and class_why are what Marmot found of the rows' sensitivity then.
CREATE TABLE IF NOT EXISTS page_takes (
    id         UUID PRIMARY KEY,
    page_id    UUID NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
    taken_at   TIMESTAMPTZ NOT NULL,
    class      TEXT NOT NULL,
    class_why  TEXT NOT NULL DEFAULT '',
    results    BYTEA NOT NULL
);

CREATE INDEX IF NOT EXISTS page_takes_page_idx ON page_takes (page_id, taken_at DESC);

-- What a page says and in which order, over one take. An edit writes a new version over the same take, a refresh a new version over a new one.
CREATE TABLE IF NOT EXISTS page_versions (
    page_id    UUID NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
    version    INTEGER NOT NULL,
    take_id    UUID NOT NULL REFERENCES page_takes(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    parts      BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (page_id, version)
);

CREATE INDEX IF NOT EXISTS page_versions_take_idx ON page_versions (take_id);

-- Roles are granted a permission only by the run that creates it, so a grant an admin has removed stays removed.
WITH added AS (
    INSERT INTO permissions (name, description, resource_type, action) VALUES
        ('view_pages', 'Open the pages they made', 'pages', 'view'),
        ('manage_pages', 'Make, change, refresh and delete their own pages', 'pages', 'manage')
    ON CONFLICT DO NOTHING
    RETURNING id
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, a.id FROM roles r, added a
WHERE r.deleted_at IS NULL AND r.name IN ('admin', 'user')
ON CONFLICT DO NOTHING;

---- create above / drop below ----

DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name IN ('view_pages', 'manage_pages'));
DELETE FROM permissions WHERE name IN ('view_pages', 'manage_pages');
DROP TABLE IF EXISTS page_versions;
DROP TABLE IF EXISTS page_takes;
DROP TABLE IF EXISTS pages;
