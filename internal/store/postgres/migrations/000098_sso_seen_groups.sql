-- The group names each single sign-on provider has sent at sign-in and
-- when each was last sent, so adding a group mapping can suggest the exact
-- names that arrive. No user is recorded. Rows not seen for 90 days are pruned at sign-in.
CREATE TABLE IF NOT EXISTS sso_seen_groups (
    provider     VARCHAR(50) NOT NULL,
    group_name   TEXT NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (provider, group_name)
);

CREATE INDEX IF NOT EXISTS idx_sso_seen_groups_last_seen_at ON sso_seen_groups (last_seen_at);

---- create above / drop below ----

DROP TABLE IF EXISTS sso_seen_groups;
