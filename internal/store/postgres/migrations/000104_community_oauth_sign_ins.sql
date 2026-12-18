-- One-click OAuth sign-in for community plugins: the OAuth app an administrator registered for each sign-in a plugin declares, with its client secret encrypted, and each connection a pipeline made through it, whose refresh token Marmot keeps encrypted and never gives the plugin.
CREATE TABLE IF NOT EXISTS community_oauth_apps (
    plugin_id VARCHAR(255) NOT NULL,
    token_field VARCHAR(128) NOT NULL,
    client_id TEXT NOT NULL,
    client_secret TEXT NOT NULL,
    updated_by VARCHAR(255) NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (plugin_id, token_field)
);

CREATE TABLE IF NOT EXISTS community_oauth_connections (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    plugin_id VARCHAR(255) NOT NULL,
    token_field VARCHAR(128) NOT NULL,
    client_id TEXT NOT NULL,
    refresh_token TEXT NOT NULL DEFAULT '',
    access_token TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ,
    created_by VARCHAR(255) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_community_oauth_connections_plugin ON community_oauth_connections (plugin_id, token_field);

---- create above / drop below ----

DROP INDEX IF EXISTS idx_community_oauth_connections_plugin;
DROP TABLE IF EXISTS community_oauth_connections;
DROP TABLE IF EXISTS community_oauth_apps;
