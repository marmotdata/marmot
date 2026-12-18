-- Community plugins: the exact version an administrator approved for each, a record of every approval, update, refusal and removal, and the private endpoints, local paths and resource limits each pipeline's owner allowed one to use.
CREATE TABLE IF NOT EXISTS community_plugins (
    plugin_id VARCHAR(255) PRIMARY KEY,
    version VARCHAR(128) NOT NULL,
    digest VARCHAR(128) NOT NULL,
    oci_repository TEXT NOT NULL,
    source_repository VARCHAR(255) NOT NULL,
    signer_workflow VARCHAR(255) NOT NULL,
    owner_id VARCHAR(32) NOT NULL,
    repository_id VARCHAR(32) NOT NULL,
    tier VARCHAR(32) NOT NULL,
    permissions JSONB NOT NULL DEFAULT '{}'::jsonb,
    manifest TEXT NOT NULL DEFAULT '',
    tools_digest VARCHAR(128) NOT NULL DEFAULT '',
    triggers_digest VARCHAR(128) NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    disabled_reason TEXT NOT NULL DEFAULT '',
    approved_by VARCHAR(255) NOT NULL,
    approved_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS community_plugin_events (
    id BIGSERIAL PRIMARY KEY,
    plugin_id VARCHAR(255) NOT NULL,
    action VARCHAR(32) NOT NULL,
    version VARCHAR(128) NOT NULL DEFAULT '',
    digest VARCHAR(128) NOT NULL DEFAULT '',
    actor VARCHAR(255) NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_community_plugin_events_plugin ON community_plugin_events (plugin_id, created_at DESC);

CREATE TABLE IF NOT EXISTS community_plugin_allowances (
    pipeline_name VARCHAR(255) NOT NULL,
    plugin_id VARCHAR(255) NOT NULL,
    hosts JSONB NOT NULL DEFAULT '[]'::jsonb,
    paths JSONB NOT NULL DEFAULT '[]'::jsonb,
    memory_bytes BIGINT NOT NULL DEFAULT 0,
    processes BIGINT NOT NULL DEFAULT 0,
    updated_by VARCHAR(255) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (pipeline_name, plugin_id)
);

INSERT INTO permissions (name, description, resource_type, action) VALUES
    ('manage_community_plugins', 'Approve, update and remove community plugins', 'plugins', 'manage')
ON CONFLICT DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM roles r, permissions p
WHERE r.name = 'admin' AND p.name = 'manage_community_plugins'
ON CONFLICT DO NOTHING;

---- create above / drop below ----

DELETE FROM role_permissions
 WHERE permission_id IN (SELECT id FROM permissions WHERE name = 'manage_community_plugins');
DELETE FROM permissions WHERE name = 'manage_community_plugins';

DROP TABLE IF EXISTS community_plugin_allowances;
DROP INDEX IF EXISTS idx_community_plugin_events_plugin;
DROP TABLE IF EXISTS community_plugin_events;
DROP TABLE IF EXISTS community_plugins;
