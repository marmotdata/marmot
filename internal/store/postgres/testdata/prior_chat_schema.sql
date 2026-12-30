-- A database that already has these tables: their schema before the migration whose name ends _chat.sql, kept as the statements that built it so that TestChatMigrationMatchesAFreshDatabase starts from what such a database holds. connections stands for whatever kept the bots' credentials there.

CREATE TABLE IF NOT EXISTS connections (
    id VARCHAR(40) PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS chat_destinations (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id         UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    provider        VARCHAR(20) NOT NULL,
    connection_id   VARCHAR(40) NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    channel_id      VARCHAR(64) NOT NULL,
    channel_name    VARCHAR(255) NOT NULL DEFAULT '',
    events          TEXT[] NOT NULL,
    task_ids        UUID[] NOT NULL DEFAULT '{}',
    include_results BOOLEAN NOT NULL DEFAULT FALSE,
    enabled         BOOLEAN NOT NULL DEFAULT TRUE,
    last_sent_at    TIMESTAMPTZ,
    last_error      TEXT,
    owner_id        UUID REFERENCES users(id) ON DELETE SET NULL,
    created_by      VARCHAR(255) NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_destinations_provider_check CHECK (provider IN ('discord', 'slack')),
    CONSTRAINT chat_destinations_channel_key UNIQUE (team_id, connection_id, channel_id)
);
CREATE INDEX IF NOT EXISTS chat_destinations_enabled_idx
    ON chat_destinations (provider) WHERE enabled;
CREATE TABLE IF NOT EXISTS chat_account_links (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider         VARCHAR(20) NOT NULL,
    workspace_id     VARCHAR(64) NOT NULL,
    workspace_name   VARCHAR(255) NOT NULL DEFAULT '',
    external_user_id VARCHAR(64) NOT NULL,
    external_name    VARCHAR(255) NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_account_links_provider_check CHECK (provider IN ('discord', 'slack')),
    CONSTRAINT chat_account_links_account_key UNIQUE (provider, workspace_id, external_user_id)
);

CREATE INDEX IF NOT EXISTS chat_account_links_user_idx ON chat_account_links (user_id);
CREATE TABLE IF NOT EXISTS chat_link_codes (
    code_sha256 BYTEA PRIMARY KEY,
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    VARCHAR(20) NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS chat_link_codes_expiry_idx ON chat_link_codes (expires_at);
CREATE TABLE IF NOT EXISTS chat_proposal_claims (
    proposal_id UUID PRIMARY KEY REFERENCES task_action_proposals(id) ON DELETE CASCADE,
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    VARCHAR(20) NOT NULL,
    claimed_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS chat_link_events (
    id                        BIGSERIAL PRIMARY KEY,
    user_id                   UUID NOT NULL,
    action                    VARCHAR(20) NOT NULL,
    method                    VARCHAR(20) NOT NULL,
    provider                  VARCHAR(20) NOT NULL,
    workspace_id              VARCHAR(64) NOT NULL,
    external_user_id          VARCHAR(64) NOT NULL,
    external_name             VARCHAR(255) NOT NULL DEFAULT '',
    replaced_external_user_id VARCHAR(64),
    previous_user_id          UUID,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_link_events_action_check CHECK (action IN ('linked', 'unlinked')),
    CONSTRAINT chat_link_events_method_check CHECK (method IN ('sign_in', 'code', 'chat', 'marmot'))
);

CREATE INDEX IF NOT EXISTS chat_link_events_user_idx ON chat_link_events (user_id, created_at DESC);

CREATE OR REPLACE FUNCTION chat_link_events_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'chat_link_events is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS chat_link_events_append_only ON chat_link_events;
CREATE TRIGGER chat_link_events_append_only
BEFORE UPDATE OR DELETE ON chat_link_events
FOR EACH ROW EXECUTE FUNCTION chat_link_events_append_only();
