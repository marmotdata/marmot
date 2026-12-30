-- Who may open a page beside its owner: people and teams.

-- beyond is set when whoever shared it may show data to people who cannot query it themselves. Without it a person sees the page only while they may query what is on it.
CREATE TABLE IF NOT EXISTS page_shares (
    page_id    UUID NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
    user_id    UUID REFERENCES users(id) ON DELETE CASCADE,
    team_id    UUID REFERENCES teams(id) ON DELETE CASCADE,
    beyond     BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    CHECK ((user_id IS NULL) <> (team_id IS NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS page_shares_user_idx ON page_shares (user_id, page_id) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS page_shares_team_idx ON page_shares (team_id, page_id) WHERE team_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS page_shares_page_idx ON page_shares (page_id);

UPDATE permissions SET description = 'Open the pages they made and those shared with them' WHERE name = 'view_pages';

WITH added AS (
    INSERT INTO permissions (name, description, resource_type, action) VALUES
        ('share_pages', 'Share pages with people who cannot query the data on them', 'pages', 'share')
    ON CONFLICT DO NOTHING
    RETURNING id
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, a.id FROM roles r, added a
WHERE r.deleted_at IS NULL AND r.name = 'admin'
ON CONFLICT DO NOTHING;

---- create above / drop below ----

DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name = 'share_pages');
DELETE FROM permissions WHERE name = 'share_pages';
DROP TABLE IF EXISTS page_shares;
