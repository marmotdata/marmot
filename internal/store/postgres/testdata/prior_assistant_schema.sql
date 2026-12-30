-- A database that already has these tables: their schema before 000109_assistant.sql, kept as the statements that built it so that TestAssistantMigrationMatchesAFreshDatabase starts from what such a database holds.

CREATE TABLE IF NOT EXISTS assistant_conversations (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title       TEXT NOT NULL DEFAULT '',
    nonce       TEXT NOT NULL,
    history     JSONB NOT NULL DEFAULT '[]',
    held        JSONB NOT NULL DEFAULT '[]',
    busy_until  TIMESTAMPTZ,
    busy_token  TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS assistant_conversations_user_idx ON assistant_conversations (user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_messages (
    id              BIGSERIAL PRIMARY KEY,
    conversation_id UUID NOT NULL REFERENCES assistant_conversations(id) ON DELETE CASCADE,
    role            VARCHAR(20) NOT NULL,
    body            JSONB NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT assistant_messages_role_check CHECK (role IN ('user', 'assistant', 'step', 'action', 'navigate', 'error'))
);

CREATE INDEX IF NOT EXISTS assistant_messages_conversation_idx ON assistant_messages (conversation_id, id);

CREATE TABLE IF NOT EXISTS assistant_turns (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID,
    user_id         UUID NOT NULL,
    model           TEXT NOT NULL,
    steps           INTEGER NOT NULL DEFAULT 0,
    input_tokens    BIGINT NOT NULL DEFAULT 0,
    output_tokens   BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    status          VARCHAR(20) NOT NULL DEFAULT 'running',
    started_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at     TIMESTAMPTZ,
    CONSTRAINT assistant_turns_status_check CHECK (status IN ('running', 'done', 'waiting', 'failed', 'cancelled'))
);

CREATE INDEX IF NOT EXISTS assistant_turns_started_idx ON assistant_turns (started_at);

CREATE TABLE IF NOT EXISTS assistant_actions (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES assistant_conversations(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tool_call_id    TEXT NOT NULL,
    operation       TEXT NOT NULL,
    method          VARCHAR(10) NOT NULL,
    path            TEXT NOT NULL,
    body            TEXT,
    summary         TEXT NOT NULL DEFAULT '',
    reason          TEXT NOT NULL DEFAULT '',
    destructive     BOOLEAN NOT NULL DEFAULT FALSE,
    digest          TEXT NOT NULL,
    status          VARCHAR(20) NOT NULL DEFAULT 'pending',
    response_status INTEGER,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at      TIMESTAMPTZ NOT NULL,
    decided_at      TIMESTAMPTZ,
    CONSTRAINT assistant_actions_status_check CHECK (status IN ('pending', 'running', 'done', 'failed', 'rejected', 'expired', 'dismissed'))
);

CREATE INDEX IF NOT EXISTS assistant_actions_conversation_idx ON assistant_actions (conversation_id, status);

CREATE TABLE IF NOT EXISTS assistant_events (
    id              BIGSERIAL PRIMARY KEY,
    user_id         UUID NOT NULL,
    conversation_id UUID,
    action_id       UUID,
    kind            VARCHAR(30) NOT NULL,
    detail          JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS assistant_events_user_idx ON assistant_events (user_id, created_at DESC);

CREATE OR REPLACE FUNCTION assistant_events_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'assistant_events is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS assistant_events_append_only ON assistant_events;
CREATE TRIGGER assistant_events_append_only
BEFORE UPDATE OR DELETE ON assistant_events
FOR EACH ROW EXECUTE FUNCTION assistant_events_append_only();

INSERT INTO permissions (name, description, resource_type, action) VALUES
    ('use_assistant', 'Ask Marmot, the assistant, which acts with your own access', 'assistant', 'use')
ON CONFLICT (resource_type, action) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM roles r, permissions p
WHERE r.name IN ('admin', 'user') AND r.deleted_at IS NULL
  AND p.name = 'use_assistant'
ON CONFLICT (role_id, permission_id) DO NOTHING;

ALTER TABLE assistant_messages DROP CONSTRAINT IF EXISTS assistant_messages_role_check;
ALTER TABLE assistant_messages ADD CONSTRAINT assistant_messages_role_check
    CHECK (role IN ('user', 'assistant', 'step', 'action', 'navigate', 'items', 'error'));

CREATE INDEX IF NOT EXISTS assistant_conversations_updated_idx ON assistant_conversations (updated_at);

INSERT INTO permissions (name, description, resource_type, action) VALUES
    ('manage_assistant', 'Change how Ask Marmot works for everyone, such as how long conversations are kept', 'assistant', 'manage')
ON CONFLICT (resource_type, action) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM roles r, permissions p
WHERE r.name = 'admin' AND r.deleted_at IS NULL
  AND p.name = 'manage_assistant'
ON CONFLICT (role_id, permission_id) DO NOTHING;

ALTER TABLE assistant_messages DROP CONSTRAINT IF EXISTS assistant_messages_role_check;
ALTER TABLE assistant_messages ADD CONSTRAINT assistant_messages_role_check
    CHECK (role IN ('user', 'assistant', 'step', 'action', 'navigate', 'items', 'query', 'error'));

ALTER TABLE assistant_actions ADD COLUMN IF NOT EXISTS display JSONB;
ALTER TABLE assistant_actions ADD COLUMN IF NOT EXISTS undo JSONB;
ALTER TABLE assistant_actions ADD COLUMN IF NOT EXISTS undone_at TIMESTAMPTZ;
