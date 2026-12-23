-- Asking Marmot and hearing from its agents in chat: the bots it is connected to, the chat accounts people linked, the channels it posts to and answers in, and the state of its conversations there. A database that already has these tables is brought up to this schema: tables and indexes are created only when missing, later columns are added, and constraints, functions and triggers are replaced. No table lists the platforms there are, so adding one needs no migration.

-- One bot in one workspace. Tokens are encrypted with the server's key and never returned. A provided bot comes from the configuration, which is the only place its tokens are kept, so the two cannot come to differ.
CREATE TABLE IF NOT EXISTS chat_connections (
    id                  VARCHAR(40) PRIMARY KEY,
    provider            VARCHAR(20) NOT NULL,
    name                VARCHAR(100) NOT NULL,
    workspace_id        VARCHAR(64) NOT NULL,
    workspace_name      VARCHAR(255) NOT NULL DEFAULT '',
    bot_user_id         VARCHAR(64) NOT NULL DEFAULT '',
    bot_name            VARCHAR(255) NOT NULL DEFAULT '',
    -- Where a conversation with the bot is opened, on a platform that has such an address.
    bot_url             TEXT NOT NULL DEFAULT '',
    bot_token_encrypted TEXT,
    app_token_encrypted TEXT,
    -- Marmot's address as the browser of whoever connected it saw it, for links in messages when server.root_url is not set.
    link_base           TEXT NOT NULL DEFAULT '',
    enabled             BOOLEAN NOT NULL DEFAULT TRUE,
    provided            BOOLEAN NOT NULL DEFAULT FALSE,
    -- Where listening carries on from on a platform that is polled. token_key is a hash of the tokens in use, and the cursor starts again when it changes.
    cursor              BIGINT NOT NULL DEFAULT 0,
    token_key           VARCHAR(64) NOT NULL DEFAULT '',
    last_ok_at          TIMESTAMPTZ,
    last_error          TEXT NOT NULL DEFAULT '',
    created_by          VARCHAR(255) NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_connections_workspace_key UNIQUE (provider, workspace_id),
    CONSTRAINT chat_connections_provided_check CHECK (NOT provided OR (bot_token_encrypted IS NULL AND app_token_encrypted IS NULL))
);

-- Who connected a bot, changed its tokens or removed it. No foreign keys: the record outlives the bot and the person.
CREATE TABLE IF NOT EXISTS chat_connection_events (
    id            BIGSERIAL PRIMARY KEY,
    connection_id VARCHAR(40) NOT NULL,
    provider      VARCHAR(20) NOT NULL,
    workspace_id  VARCHAR(64) NOT NULL,
    action        VARCHAR(20) NOT NULL,
    -- Empty when the configuration did it.
    actor_user_id UUID,
    actor         VARCHAR(255) NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_connection_events_action_check CHECK (action IN ('connected', 'token_changed', 'changed', 'removed'))
);
CREATE INDEX IF NOT EXISTS chat_connection_events_connection_idx ON chat_connection_events (connection_id, id DESC);

CREATE OR REPLACE FUNCTION chat_connection_events_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'chat_connection_events is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS chat_connection_events_append_only ON chat_connection_events;
CREATE TRIGGER chat_connection_events_append_only
BEFORE UPDATE OR DELETE ON chat_connection_events
FOR EACH ROW EXECUTE FUNCTION chat_connection_events_append_only();
DROP TRIGGER IF EXISTS chat_connection_events_no_truncate ON chat_connection_events;
CREATE TRIGGER chat_connection_events_no_truncate
BEFORE TRUNCATE ON chat_connection_events
FOR EACH STATEMENT EXECUTE FUNCTION chat_connection_events_append_only();

-- Which replica listens to the bots: one row, and one replica for all of them, so that two bots sharing a token, or one whose token changes, are never listened to twice. The holder extends its lease while it listens and stops by its own clock before the lease lapses, which also holds behind a pooler that would not keep a session's lock.
CREATE TABLE IF NOT EXISTS chat_listener (
    id         BOOLEAN PRIMARY KEY DEFAULT TRUE,
    holder     VARCHAR(64) NOT NULL,
    -- The connections it hears from now, so that any replica can say which are listening.
    connected  TEXT[] NOT NULL DEFAULT '{}',
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT chat_listener_single CHECK (id)
);

-- The channels a bot was added to, on a platform that tells of each as it happens and cannot list them.
CREATE TABLE IF NOT EXISTS chat_channels (
    connection_id VARCHAR(40) NOT NULL,
    channel_id    VARCHAR(64) NOT NULL,
    name          VARCHAR(255) NOT NULL DEFAULT '',
    seen_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (connection_id, channel_id)
);

-- Events and button presses already taken in, so that one delivered twice is handled once.
CREATE TABLE IF NOT EXISTS chat_seen (
    connection_id VARCHAR(40) NOT NULL,
    event_id      VARCHAR(128) NOT NULL,
    seen_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (connection_id, event_id)
);
CREATE INDEX IF NOT EXISTS chat_seen_seen_idx ON chat_seen (seen_at);

-- Wrong link codes sent from a chat account, which is locked out for a while after too many. Kept here so that a restart, or another replica taking over, does not start the count again.
CREATE TABLE IF NOT EXISTS chat_link_attempts (
    provider         VARCHAR(20) NOT NULL,
    workspace_id     VARCHAR(64) NOT NULL,
    external_user_id VARCHAR(64) NOT NULL,
    failures         INTEGER NOT NULL,
    expires_at       TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (provider, workspace_id, external_user_id)
);
CREATE INDEX IF NOT EXISTS chat_link_attempts_expires_idx ON chat_link_attempts (expires_at);

-- Who linked which chat account, and when, kept after the link is gone. A person has one linked account per workspace: linking another replaces it, and the row says which one it replaced. user_id has no foreign key so the history outlives the user.
CREATE TABLE IF NOT EXISTS chat_link_events (
    id                        BIGSERIAL PRIMARY KEY,
    user_id                   UUID NOT NULL,
    action                    VARCHAR(20) NOT NULL,
    method                    VARCHAR(20) NOT NULL,
    provider                  VARCHAR(20) NOT NULL,
    workspace_id              VARCHAR(64) NOT NULL,
    external_user_id          VARCHAR(64) NOT NULL,
    external_name             VARCHAR(255) NOT NULL DEFAULT '',
    -- The account this user had linked here before, when linking replaced it.
    replaced_external_user_id VARCHAR(64),
    -- The Marmot user the account was linked to before, when it moved.
    previous_user_id          UUID,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_link_events_action_check CHECK (action IN ('linked', 'unlinked'))
);
-- The administrator who removed someone else's link.
ALTER TABLE chat_link_events ADD COLUMN IF NOT EXISTS actor_user_id UUID;
ALTER TABLE chat_link_events DROP CONSTRAINT IF EXISTS chat_link_events_method_check;
ALTER TABLE chat_link_events ADD CONSTRAINT chat_link_events_method_check CHECK (method IN ('sign_in', 'code', 'chat', 'marmot', 'admin'));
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
-- A row trigger does not see TRUNCATE.
DROP TRIGGER IF EXISTS chat_link_events_no_truncate ON chat_link_events;
CREATE TRIGGER chat_link_events_no_truncate
BEFORE TRUNCATE ON chat_link_events
FOR EACH STATEMENT EXECUTE FUNCTION chat_link_events_append_only();

-- Everyone may link their own chat account, and an administrator connects the bots. Roles are granted a permission only by the run that creates it, so a grant an admin has removed stays removed.
WITH added AS (
    INSERT INTO permissions (name, description, resource_type, action) VALUES
        ('link_chat', 'Link your own chat accounts and ask Marmot from them', 'chat', 'link'),
        ('manage_chat', 'Connect chat bots, choose the channels they answer in and remove linked accounts', 'chat', 'manage')
    ON CONFLICT DO NOTHING
    RETURNING id, name
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, a.id FROM roles r, added a
WHERE r.deleted_at IS NULL
  AND (r.name = 'admin' OR (r.name = 'user' AND a.name = 'link_chat'))
ON CONFLICT DO NOTHING;

-- What refers to users, teams, agents and conversations comes last: each foreign key stops writes to those tables until the migration commits.

-- A channel a team chose. events says which agent events it hears and task_ids narrows them to some agents, empty meaning all. include_results lets the start of a result into the channel. owner_id is whoever last saved it: every post is checked against what they may see now.
CREATE TABLE IF NOT EXISTS chat_destinations (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id         UUID NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    provider        VARCHAR(20) NOT NULL,
    connection_id   VARCHAR(40) NOT NULL REFERENCES chat_connections(id) ON DELETE CASCADE,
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
    CONSTRAINT chat_destinations_channel_key UNIQUE (team_id, connection_id, channel_id)
);
ALTER TABLE chat_destinations DROP CONSTRAINT IF EXISTS chat_destinations_provider_check;
-- Whether Marmot answers questions there, with only what every member of the team may see. A channel answers for one team, so there is never a choice of audience.
ALTER TABLE chat_destinations ADD COLUMN IF NOT EXISTS answers BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX IF NOT EXISTS chat_destinations_enabled_idx ON chat_destinations (provider) WHERE enabled;
CREATE UNIQUE INDEX IF NOT EXISTS chat_destinations_answers_key ON chat_destinations (connection_id, channel_id) WHERE answers;

-- A chat account proven to belong to a Marmot user, who made a code in Marmot and sent it from the account, which the platform vouches for. Never matched by name.
CREATE TABLE IF NOT EXISTS chat_account_links (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider         VARCHAR(20) NOT NULL,
    workspace_id     VARCHAR(64) NOT NULL,
    workspace_name   VARCHAR(255) NOT NULL DEFAULT '',
    external_user_id VARCHAR(64) NOT NULL,
    external_name    VARCHAR(255) NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_account_links_account_key UNIQUE (provider, workspace_id, external_user_id)
);
ALTER TABLE chat_account_links DROP CONSTRAINT IF EXISTS chat_account_links_provider_check;
CREATE INDEX IF NOT EXISTS chat_account_links_user_idx ON chat_account_links (user_id);

-- Codes waiting to be sent from a chat account. Only a hash is kept, each is used once and expires within minutes.
CREATE TABLE IF NOT EXISTS chat_link_codes (
    code_sha256 BYTEA PRIMARY KEY,
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    VARCHAR(20) NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS chat_link_codes_expiry_idx ON chat_link_codes (expires_at);

-- Who said in chat that they would look at a change. A claim decides nothing.
CREATE TABLE IF NOT EXISTS chat_proposal_claims (
    proposal_id UUID PRIMARY KEY REFERENCES task_action_proposals(id) ON DELETE CASCADE,
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    VARCHAR(20) NOT NULL,
    claimed_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One person's conversation in one thread of a chat. Each person who asks in a shared thread has their own, because a conversation belongs to one person.
CREATE TABLE IF NOT EXISTS chat_threads (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    connection_id        VARCHAR(40) NOT NULL,
    channel_id           VARCHAR(64) NOT NULL,
    thread_key           VARCHAR(128) NOT NULL DEFAULT '',
    user_id              UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id      UUID REFERENCES assistant_conversations(id) ON DELETE CASCADE,
    -- The team the channel answered for and what that team might do when the conversation last ran. It starts again when either has changed, since what it read was for another audience. NULL is a direct message, so a thread goes with its team rather than turn into one.
    audience_team_id     UUID REFERENCES teams(id) ON DELETE CASCADE,
    audience_permissions TEXT[] NOT NULL DEFAULT '{}',
    -- Extended while a turn runs, so a thread has one turn at a time on any replica; a turn that died leaves it to lapse. lock_token is which turn holds it.
    locked_until         TIMESTAMPTZ,
    lock_token           TEXT,
    last_message_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chat_threads_key UNIQUE (connection_id, channel_id, thread_key, user_id)
);
CREATE INDEX IF NOT EXISTS chat_threads_conversation_idx ON chat_threads (conversation_id) WHERE conversation_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS chat_threads_user_idx ON chat_threads (user_id);
CREATE INDEX IF NOT EXISTS chat_threads_team_idx ON chat_threads (audience_team_id) WHERE audience_team_id IS NOT NULL;

-- Marmot's own messages: which conversation, run or change each belongs to, so that a reply finds it and the message can be edited when that changes.
CREATE TABLE IF NOT EXISTS chat_posts (
    connection_id VARCHAR(40) NOT NULL,
    channel_id    VARCHAR(64) NOT NULL,
    message_id    VARCHAR(64) NOT NULL,
    thread_id     UUID REFERENCES chat_threads(id) ON DELETE CASCADE,
    kind          VARCHAR(20) NOT NULL,
    ref           TEXT NOT NULL DEFAULT '',
    state         VARCHAR(20) NOT NULL DEFAULT 'done',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (connection_id, channel_id, message_id),
    CONSTRAINT chat_posts_kind_check CHECK (kind IN ('answer', 'report', 'proposal')),
    CONSTRAINT chat_posts_state_check CHECK (state IN ('streaming', 'done'))
);
CREATE INDEX IF NOT EXISTS chat_posts_created_idx ON chat_posts (created_at);
CREATE INDEX IF NOT EXISTS chat_posts_thread_idx ON chat_posts (thread_id) WHERE thread_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS chat_posts_ref_idx ON chat_posts (kind, ref) WHERE ref <> '';
-- Answers a replica that stopped left half written.
CREATE INDEX IF NOT EXISTS chat_posts_streaming_idx ON chat_posts (created_at) WHERE state = 'streaming';

-- What a button in a message means. The button itself carries only the id. user_id is the one person who may press it, NULL for anyone the change allows. version is the exact plan a change was shown with: a decision holds for that one alone.
CREATE TABLE IF NOT EXISTS chat_buttons (
    id            VARCHAR(32) PRIMARY KEY,
    connection_id VARCHAR(40) NOT NULL,
    kind          VARCHAR(20) NOT NULL,
    ref           TEXT NOT NULL,
    version       TEXT NOT NULL DEFAULT '',
    user_id       UUID REFERENCES users(id) ON DELETE CASCADE,
    expires_at    TIMESTAMPTZ NOT NULL,
    used_at       TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS chat_buttons_expires_idx ON chat_buttons (expires_at);
CREATE INDEX IF NOT EXISTS chat_buttons_user_idx ON chat_buttons (user_id) WHERE user_id IS NOT NULL;

-- Where a conversation was started, empty for Marmot itself.
ALTER TABLE assistant_conversations ADD COLUMN IF NOT EXISTS surface VARCHAR(20) NOT NULL DEFAULT '';

-- An agent may report to a channel in place of a person or a team. Removing the channel leaves it reporting to nobody.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS reports_to_chat_destination_id UUID REFERENCES chat_destinations(id) ON DELETE SET NULL;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_reports_to_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_reports_to_check CHECK (num_nonnulls(reports_to_user_id, reports_to_team_id, reports_to_chat_destination_id) <= 1);

---- create above / drop below ----

-- Removes every chat connection, link and channel and the record of them, also where the tables were there before this migration. Conversations stay. An unexpected dependant stops the migration rather than being dropped with them.
DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name IN ('link_chat', 'manage_chat'));
DELETE FROM permissions WHERE name IN ('link_chat', 'manage_chat');
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_reports_to_check;
ALTER TABLE tasks DROP COLUMN IF EXISTS reports_to_chat_destination_id;
ALTER TABLE tasks ADD CONSTRAINT tasks_reports_to_check CHECK (num_nonnulls(reports_to_user_id, reports_to_team_id) <= 1);
ALTER TABLE assistant_conversations DROP COLUMN IF EXISTS surface;
DROP TABLE IF EXISTS chat_buttons;
DROP TABLE IF EXISTS chat_posts;
DROP TABLE IF EXISTS chat_threads;
DROP TABLE IF EXISTS chat_proposal_claims;
DROP TABLE IF EXISTS chat_link_codes;
DROP TABLE IF EXISTS chat_account_links;
DROP TABLE IF EXISTS chat_destinations;
DROP TABLE IF EXISTS chat_link_events;
DROP FUNCTION IF EXISTS chat_link_events_append_only();
DROP TABLE IF EXISTS chat_link_attempts;
DROP TABLE IF EXISTS chat_seen;
DROP TABLE IF EXISTS chat_channels;
DROP TABLE IF EXISTS chat_listener;
DROP TABLE IF EXISTS chat_connection_events;
DROP FUNCTION IF EXISTS chat_connection_events_append_only();
DROP TABLE IF EXISTS chat_connections;
