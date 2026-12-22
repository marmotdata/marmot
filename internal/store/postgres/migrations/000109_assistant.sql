-- The assistant each person talks to. This migration holds the whole schema and also brings a database that already has these tables up to it: tables and indexes are created only when missing, later columns are added, and the constraint, function and trigger are replaced.

-- A conversation belongs to one person and nobody else reads it. history is the model's side of the conversation, kept verbatim because a model may require its own earlier replies back unchanged; messages are what the person sees.
CREATE TABLE IF NOT EXISTS assistant_conversations (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title       TEXT NOT NULL DEFAULT '',
    -- Marks outside data in this conversation (llm.WrapData); never shown to anything the conversation reads.
    nonce       TEXT NOT NULL,
    history     JSONB NOT NULL DEFAULT '[]',
    -- Tool results waiting for the person's decision on the changes asked for in the same reply, sent to the model together once all are decided.
    held        JSONB NOT NULL DEFAULT '[]',
    -- Set while a turn runs, so one conversation has one turn at a time on any replica; a turn that died leaves it to lapse.
    busy_until  TIMESTAMPTZ,
    -- Which turn holds it, so a turn that outlived its claim cannot save over the next one's.
    busy_token  TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS assistant_conversations_user_idx ON assistant_conversations (user_id, updated_at DESC);

-- Conversations nobody has written in for the instance's retention period are deleted, found by when they were last written in.
CREATE INDEX IF NOT EXISTS assistant_conversations_updated_idx ON assistant_conversations (updated_at);

CREATE TABLE IF NOT EXISTS assistant_messages (
    id              BIGSERIAL PRIMARY KEY,
    conversation_id UUID NOT NULL REFERENCES assistant_conversations(id) ON DELETE CASCADE,
    role            VARCHAR(20) NOT NULL,
    body            JSONB NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE assistant_messages DROP CONSTRAINT IF EXISTS assistant_messages_role_check;
ALTER TABLE assistant_messages ADD CONSTRAINT assistant_messages_role_check
    CHECK (role IN ('user', 'assistant', 'step', 'action', 'navigate', 'items', 'query', 'notice', 'error'));

CREATE INDEX IF NOT EXISTS assistant_messages_conversation_idx ON assistant_messages (conversation_id, id);

-- One model exchange per row: which model answered and what it used. user_id has no foreign key so usage outlives the person, and connection_id has none so it outlives the connection, whose name is kept beside it.
CREATE TABLE IF NOT EXISTS assistant_turns (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id    UUID,
    user_id            UUID NOT NULL,
    model              TEXT NOT NULL,
    steps              INTEGER NOT NULL DEFAULT 0,
    input_tokens       BIGINT NOT NULL DEFAULT 0,
    output_tokens      BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    status             VARCHAR(20) NOT NULL DEFAULT 'running',
    started_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at        TIMESTAMPTZ,
    CONSTRAINT assistant_turns_status_check CHECK (status IN ('running', 'done', 'waiting', 'failed', 'cancelled'))
);

ALTER TABLE assistant_turns ADD COLUMN IF NOT EXISTS connection_id TEXT;
ALTER TABLE assistant_turns ADD COLUMN IF NOT EXISTS connection_name TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS assistant_turns_started_idx ON assistant_turns (started_at);

-- A change the assistant asked to make, held until its person decides. The request is stored exactly as it will be sent, and digest covers it, so what runs is byte for byte what was shown.
CREATE TABLE IF NOT EXISTS assistant_actions (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES assistant_conversations(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tool_call_id    TEXT NOT NULL,
    operation       TEXT NOT NULL,
    method          VARCHAR(10) NOT NULL,
    path            TEXT NOT NULL,
    -- Text, not JSONB, which would reformat it: this is the exact body that runs.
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

-- display is what a change's card says, built from the request and what the person could read when it was asked for. undo is the request that puts it back, where one can, and undone_at is when the person used it.
ALTER TABLE assistant_actions ADD COLUMN IF NOT EXISTS display JSONB;
ALTER TABLE assistant_actions ADD COLUMN IF NOT EXISTS undo JSONB;
ALTER TABLE assistant_actions ADD COLUMN IF NOT EXISTS undone_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS assistant_actions_conversation_idx ON assistant_actions (conversation_id, status);

-- What the assistant did on each person's behalf: every call it made and every change asked for, approved, refused or run. No content, only what was called and how it ended, and kept after a conversation is deleted.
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

-- Everyone may talk to the assistant, which can do nothing they could not do themselves; the permission is there so an admin can take it away. Roles are granted a permission only by the run that creates it, so a grant an admin has removed stays removed.
WITH added AS (
    INSERT INTO permissions (name, description, resource_type, action) VALUES
        ('use_assistant', 'Ask Marmot, the assistant, which acts with your own access', 'assistant', 'use'),
        ('manage_assistant', 'Change how Ask Marmot works for everyone, such as how long conversations are kept', 'assistant', 'manage')
    ON CONFLICT DO NOTHING
    RETURNING id, name
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, a.id FROM roles r, added a
WHERE r.deleted_at IS NULL
  AND (r.name = 'admin' OR (r.name = 'user' AND a.name = 'use_assistant'))
ON CONFLICT DO NOTHING;

---- create above / drop below ----

-- Removes the assistant whole, every conversation and its record of events included, also where the tables were there before this migration. Nothing outside these five tables refers to them, so each table is dropped after those that refer to it and no CASCADE is needed; an unexpected dependant stops the migration rather than being dropped with them.
DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name IN ('use_assistant', 'manage_assistant'));
DELETE FROM permissions WHERE name IN ('use_assistant', 'manage_assistant');
DROP TABLE IF EXISTS assistant_events;
DROP FUNCTION IF EXISTS assistant_events_append_only();
DROP TABLE IF EXISTS assistant_actions;
DROP TABLE IF EXISTS assistant_turns;
DROP TABLE IF EXISTS assistant_messages;
DROP TABLE IF EXISTS assistant_conversations;
