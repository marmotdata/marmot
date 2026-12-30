-- Agents that Marmot runs itself: a goal written as instructions, done in the background with one person's or service account's access. The tables are named tasks, as the API is. A database that already has these tables is brought up to this schema: tables and indexes are created only when missing, later columns are added, and the constraints that changed, the function and the trigger are replaced.

-- An older form of these tables held event triggers and webhooks differently, and only the release that changed them knows how to carry their rows over.
DO $$
BEGIN
    IF to_regclass('task_webhooks') IS NOT NULL OR EXISTS (
        SELECT 1 FROM pg_attribute
         WHERE NOT attisdropped
           AND ((attrelid = to_regclass('tasks') AND attname IN ('alert', 'events', 'event_filter'))
             OR (attrelid = to_regclass('task_trigger_events') AND attname = 'origin'))) THEN
        RAISE EXCEPTION 'the tasks tables in this database are from an older release: upgrade to the previous release first, start it once, then upgrade to this one';
    END IF;
END $$;

-- An agent has no access of its own. run_as_* names whose access every run looks up afresh, and it is written again on every change to the definition, so nobody can edit an agent and have it run with someone else's access.
CREATE TABLE IF NOT EXISTS tasks (
    id                    UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    name                  VARCHAR(255) NOT NULL,
    description           TEXT NOT NULL DEFAULT '',
    prompt                TEXT NOT NULL,
    enabled               BOOLEAN NOT NULL DEFAULT true,
    disabled_reason       TEXT NOT NULL DEFAULT '',
    trigger_type          VARCHAR(20) NOT NULL,
    run_at                TIMESTAMPTZ,
    cron                  VARCHAR(255) NOT NULL DEFAULT '',
    cooldown_seconds      INTEGER NOT NULL DEFAULT 300,
    run_as_type           VARCHAR(20) NOT NULL,
    run_as_id             TEXT NOT NULL,
    run_as_name           VARCHAR(255) NOT NULL DEFAULT '',
    sources               TEXT[] NOT NULL DEFAULT '{}',
    max_steps             INTEGER NOT NULL,
    max_queries           INTEGER NOT NULL,
    max_rows              INTEGER NOT NULL,
    max_tokens            BIGINT NOT NULL,
    timeout_seconds       INTEGER NOT NULL,
    next_run_at           TIMESTAMPTZ,
    created_by            VARCHAR(255) NOT NULL DEFAULT '',
    updated_by            VARCHAR(255) NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- Its changes can be paused on their own, by a person or by the circuit breaker, while it goes on answering questions.
    actions_paused        BOOLEAN NOT NULL DEFAULT false,
    actions_paused_reason TEXT NOT NULL DEFAULT '',
    actions_paused_by     VARCHAR(255) NOT NULL DEFAULT '',
    actions_paused_at     TIMESTAMPTZ,
    -- Which events start it: where they come from, which ones and which of that kind's sources.
    on_event              JSONB,
    -- With many events, coalesce folds what arrives while it waits or runs into one run, queue runs once for each up to queue_limit waiting, and ignore drops what arrives meanwhile.
    concurrency           VARCHAR(10) NOT NULL DEFAULT 'coalesce',
    queue_limit           SMALLINT NOT NULL DEFAULT 10,
    CONSTRAINT tasks_trigger_type_check CHECK (trigger_type IN ('once', 'schedule', 'event', 'manual')),
    CONSTRAINT tasks_run_as_type_check CHECK (run_as_type IN ('user', 'service_account')),
    CONSTRAINT tasks_concurrency_check CHECK (concurrency IN ('coalesce', 'queue', 'ignore')),
    CONSTRAINT tasks_queue_limit_check CHECK (queue_limit BETWEEN 1 AND 50)
);
-- The model connection it was given, or empty for the instance's default. There is no foreign key: a connection can also come from the config file, and one that is gone must stop the agent rather than hand its data to another model.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS model_connection_id TEXT NOT NULL DEFAULT '';

-- The tools and events that were switched off when it was saved, which is why it is paused. Empty when it is on or paused for anything else.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS paused_for JSONB NOT NULL DEFAULT '[]';

-- Names that only differ in case or Unicode form are the same name.
CREATE UNIQUE INDEX IF NOT EXISTS tasks_name_key ON tasks (lower(normalize(name, NFKC)));
CREATE INDEX IF NOT EXISTS tasks_due_idx ON tasks (next_run_at) WHERE enabled AND next_run_at IS NOT NULL;

-- One row per run. Runs are durable work items: the scheduler and events insert them as pending, a replica claims one by turning it to running, and a run whose heartbeat stops is failed, never run again.
CREATE TABLE IF NOT EXISTS task_runs (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    task_id          UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    status           VARCHAR(20) NOT NULL DEFAULT 'pending',
    triggered_by     VARCHAR(20) NOT NULL,
    trigger_detail   JSONB,
    requested_by     VARCHAR(255) NOT NULL DEFAULT '',
    scheduled_for    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    run_as_type      VARCHAR(20) NOT NULL DEFAULT '',
    run_as_id        TEXT NOT NULL DEFAULT '',
    run_as_name      VARCHAR(255) NOT NULL DEFAULT '',
    model            VARCHAR(100) NOT NULL DEFAULT '',
    error_code       VARCHAR(50) NOT NULL DEFAULT '',
    error            TEXT NOT NULL DEFAULT '',
    -- How the agent says it went: completed, partial, not_completed or declined, and empty when it handed in nothing.
    outcome          VARCHAR(20) NOT NULL DEFAULT '',
    result           JSONB,
    steps_used       INTEGER NOT NULL DEFAULT 0,
    queries_used     INTEGER NOT NULL DEFAULT 0,
    input_tokens     BIGINT NOT NULL DEFAULT 0,
    output_tokens    BIGINT NOT NULL DEFAULT 0,
    cancel_requested BOOLEAN NOT NULL DEFAULT false,
    claimed_by       VARCHAR(255) NOT NULL DEFAULT '',
    heartbeat_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at       TIMESTAMPTZ,
    finished_at      TIMESTAMPTZ,
    CONSTRAINT task_runs_status_check CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'cancelled')),
    CONSTRAINT task_runs_triggered_by_check CHECK (triggered_by IN ('once', 'schedule', 'event', 'manual'))
);
-- Which model connection answered. The run outlives the connection, whose name is kept beside its id.
ALTER TABLE task_runs ADD COLUMN IF NOT EXISTS connection_id TEXT;
ALTER TABLE task_runs ADD COLUMN IF NOT EXISTS connection_name TEXT NOT NULL DEFAULT '';
-- What the run's tokens cost by its model's prices when it ended. NULL where the model had no prices.
ALTER TABLE task_runs ADD COLUMN IF NOT EXISTS estimated_cost_usd DOUBLE PRECISION;

-- The tokens of runs that were deleted, by the month in UTC they started in, so that a month's total does not shrink when an agent is deleted or its old runs are removed.
CREATE TABLE IF NOT EXISTS task_dropped_tokens (
    month  DATE PRIMARY KEY,
    tokens BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS task_runs_task_idx ON task_runs (task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS task_runs_pending_idx ON task_runs (scheduled_for) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS task_runs_running_idx ON task_runs (heartbeat_at) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS task_runs_created_idx ON task_runs (created_at);
CREATE INDEX IF NOT EXISTS task_runs_finished_idx ON task_runs (finished_at DESC) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS task_runs_pending_event_idx ON task_runs (task_id, created_at)
    WHERE status = 'pending' AND triggered_by = 'event';
-- A schedule slot gives one run however many replicas see it due.
CREATE UNIQUE INDEX IF NOT EXISTS task_runs_slot_key ON task_runs (task_id, scheduled_for)
    WHERE triggered_by IN ('once', 'schedule');
-- One run of an agent at a time, whatever claims it.
CREATE UNIQUE INDEX IF NOT EXISTS task_runs_running_key ON task_runs (task_id)
    WHERE status = 'running';
-- Asking for a run while one waits returns the one waiting.
CREATE UNIQUE INDEX IF NOT EXISTS task_runs_pending_manual_key ON task_runs (task_id)
    WHERE status = 'pending' AND triggered_by = 'manual';

-- What the agent did, in order: its messages, its tool calls and Marmot's own notes. Query rows are never kept here: a query step carries the id of its data_queries entry. output is what an observation returned, cut to size, which an approver reads as evidence and which can quote logs, so it is read under the same rule as results.
CREATE TABLE IF NOT EXISTS task_run_steps (
    id          BIGSERIAL PRIMARY KEY,
    run_id      UUID NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
    seq         INTEGER NOT NULL,
    kind        VARCHAR(20) NOT NULL,
    tool        VARCHAR(50) NOT NULL DEFAULT '',
    input       JSONB,
    summary     TEXT NOT NULL DEFAULT '',
    status      VARCHAR(20) NOT NULL DEFAULT 'ok',
    query_id    UUID,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    output      TEXT,
    CONSTRAINT task_run_steps_seq_key UNIQUE (run_id, seq)
);

-- What an agent may use: one row per tool of a pipeline. params narrows the tool's own parameters and is checked when saved never to be wider. risk, reversibility and title are copied from the plugin's manifest at that time to show what was bound, and every use checks the manifest the runner reports now.
CREATE TABLE IF NOT EXISTS task_action_bindings (
    id              UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    task_id         UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    source          VARCHAR(255) NOT NULL,
    action          VARCHAR(63) NOT NULL,
    params          JSONB NOT NULL DEFAULT '{}',
    approvals       INTEGER NOT NULL DEFAULT 0,
    any_target      BOOLEAN NOT NULL DEFAULT false,
    risk            SMALLINT NOT NULL,
    reversibility   VARCHAR(20) NOT NULL,
    title           VARCHAR(255) NOT NULL DEFAULT '',
    manifest_digest TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT task_action_bindings_key UNIQUE (task_id, source, action),
    CONSTRAINT task_action_bindings_risk_check CHECK (risk BETWEEN 0 AND 3)
);
-- Who approves its changes, as [{"type": "user" | "team", "id": "..."}]. Empty means the pipeline's owner and the admins.
ALTER TABLE task_action_bindings ADD COLUMN IF NOT EXISTS approvers JSONB NOT NULL DEFAULT '[]';
-- A read needs no approval, a write needs at least one unless it is reversible and below risk 3, and a write at risk 3 needs at least two. The service checks the same, so this is the backstop that survives a bug there.
ALTER TABLE task_action_bindings DROP CONSTRAINT IF EXISTS task_action_bindings_approvals_check;
ALTER TABLE task_action_bindings ADD CONSTRAINT task_action_bindings_approvals_check CHECK (
    approvals BETWEEN 0 AND 8
    AND ((risk = 0 AND approvals = 0)
        OR (risk > 0 AND (approvals >= 1 OR (risk < 3 AND reversibility = 'reversible'))))
    AND (risk < 3 OR approvals >= 2));

-- Every event that matched an agent, once. A runner that reconnects sends the same condition again, so one with the fingerprint of an event received in the last few minutes is dropped, looked up under a lock on the fingerprint. The key on fingerprint and time bucket is the backstop: the replica whose insert wins handles the event.
CREATE TABLE IF NOT EXISTS task_trigger_events (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    kind             VARCHAR(20) NOT NULL,
    fingerprint      TEXT NOT NULL,
    bucket           TIMESTAMPTZ NOT NULL,
    source           VARCHAR(255) NOT NULL DEFAULT '',
    trigger          VARCHAR(100) NOT NULL DEFAULT '',
    target_kind      VARCHAR(100) NOT NULL DEFAULT '',
    target_namespace VARCHAR(253) NOT NULL DEFAULT '',
    target_name      VARCHAR(253) NOT NULL DEFAULT '',
    facts            JSONB NOT NULL DEFAULT '{}',
    -- Untrusted text from the watched system or the alerting system.
    detail           TEXT NOT NULL DEFAULT '',
    labels           JSONB NOT NULL DEFAULT '{}',
    observed_at      TIMESTAMPTZ NOT NULL,
    received_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    enrolment        TEXT NOT NULL DEFAULT '',
    plugin           VARCHAR(100) NOT NULL DEFAULT '',
    event            VARCHAR(160) NOT NULL DEFAULT '',
    -- What a catalogue or pipelines event was about, as a run is given it.
    payload          JSONB,
    CONSTRAINT task_trigger_events_kind_check CHECK (kind IN ('catalogue', 'pipelines', 'plugin', 'alert')),
    CONSTRAINT task_trigger_events_key UNIQUE (fingerprint, bucket)
);
-- What else a catalogue event is matched by, for one that is decided later.
ALTER TABLE task_trigger_events ADD COLUMN IF NOT EXISTS asset_type TEXT NOT NULL DEFAULT '';
ALTER TABLE task_trigger_events ADD COLUMN IF NOT EXISTS providers TEXT[] NOT NULL DEFAULT '{}';
-- Where the column was renamed, Postgres 18 and later kept the name of its NOT NULL constraint.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'task_trigger_events'::regclass AND conname = 'task_trigger_events_origin_not_null') THEN
        ALTER TABLE task_trigger_events RENAME CONSTRAINT task_trigger_events_origin_not_null TO task_trigger_events_kind_not_null;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS task_trigger_events_received_idx ON task_trigger_events (received_at);

-- What each event did for each agent: started a run, or why not. held is a flood kept back for a person to look at, and released and discarded are what they decided.
CREATE TABLE IF NOT EXISTS task_trigger_matches (
    event_id   UUID NOT NULL REFERENCES task_trigger_events(id) ON DELETE CASCADE,
    task_id    UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    target_key TEXT NOT NULL,
    outcome    VARCHAR(20) NOT NULL,
    run_id     UUID REFERENCES task_runs(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (event_id, task_id)
);
-- An event waits from the moment it is recorded until it is decided. One that cannot be, because something the decision rests on could not be read, is tried again at next_try_at with the reason kept, and failed once it has waited too long.
ALTER TABLE task_trigger_matches ADD COLUMN IF NOT EXISTS next_try_at TIMESTAMPTZ;
ALTER TABLE task_trigger_matches ADD COLUMN IF NOT EXISTS reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_trigger_matches DROP CONSTRAINT IF EXISTS task_trigger_matches_outcome_check;
ALTER TABLE task_trigger_matches ADD CONSTRAINT task_trigger_matches_outcome_check CHECK (outcome IN (
    'waiting', 'started', 'coalesced', 'cooldown', 'busy', 'queue_full', 'held', 'released', 'discarded',
    'paused', 'breaker', 'resolved', 'disabled', 'failed'));
CREATE INDEX IF NOT EXISTS task_trigger_matches_waiting_idx ON task_trigger_matches (next_try_at) WHERE outcome = 'waiting';
CREATE INDEX IF NOT EXISTS task_trigger_matches_task_idx ON task_trigger_matches (task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS task_trigger_matches_held_idx ON task_trigger_matches (task_id, created_at)
    WHERE outcome = 'held';
CREATE INDEX IF NOT EXISTS task_trigger_matches_repeat_idx ON task_trigger_matches (task_id, target_key, created_at DESC)
    WHERE outcome IN ('started', 'coalesced');
-- Deleting old runs clears run_id here, which without this reads the whole table once for each run.
CREATE INDEX IF NOT EXISTS task_trigger_matches_run_idx ON task_trigger_matches (run_id) WHERE run_id IS NOT NULL;

-- Alerting systems and webhooks that may start agents, set up once for the instance. endpoint_id is the part of the URL nobody can guess and the secret is sent or signed with on every request. It is kept as its SHA-256, and also encrypted with the server's key where a signature needs the secret itself.
CREATE TABLE IF NOT EXISTS task_alert_sources (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    name             VARCHAR(100) NOT NULL,
    provider         VARCHAR(20) NOT NULL,
    endpoint_id      VARCHAR(64) NOT NULL,
    secret_sha256    BYTEA NOT NULL,
    secret_encrypted TEXT NOT NULL DEFAULT '',
    created_by       VARCHAR(255) NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rotated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
ALTER TABLE task_alert_sources DROP CONSTRAINT IF EXISTS task_alert_sources_provider_check;
ALTER TABLE task_alert_sources ADD CONSTRAINT task_alert_sources_provider_check
    CHECK (provider IN ('alertmanager', 'grafana', 'datadog', 'generic'));
-- Agents name their alert sources, so a name is one source whatever its case.
CREATE UNIQUE INDEX IF NOT EXISTS task_alert_sources_name_key ON task_alert_sources (lower(name));
CREATE UNIQUE INDEX IF NOT EXISTS task_alert_sources_endpoint_key ON task_alert_sources (endpoint_id);

-- Signatures of webhook requests already accepted, so that a captured request cannot be sent again while its timestamp still counts. One is kept only a little longer than that.
CREATE TABLE IF NOT EXISTS task_webhook_signatures (
    source_id  UUID NOT NULL REFERENCES task_alert_sources(id) ON DELETE CASCADE,
    signature  BYTEA NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (source_id, signature)
);
CREATE INDEX IF NOT EXISTS task_webhook_signatures_expires_idx ON task_webhook_signatures (expires_at);

-- Alerts read on a timer from a connected source. What each source had firing at its last read is kept, so a restart or another replica taking over does not start agents again for alerts already seen.
CREATE TABLE IF NOT EXISTS task_alert_watches (
    source       VARCHAR(255) PRIMARY KEY,
    provider     VARCHAR(20) NOT NULL,
    -- Null until the first read, which only records what is firing.
    polled_at    TIMESTAMPTZ,
    next_poll_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- Failed reads in a row, which space the next read out.
    failures     INTEGER NOT NULL DEFAULT 0,
    last_error   TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS task_alert_watch_alerts (
    source      VARCHAR(255) NOT NULL REFERENCES task_alert_watches(source) ON DELETE CASCADE,
    fingerprint VARCHAR(200) NOT NULL,
    -- The alert as it was when it fired, for the event when it resolves.
    alert       JSONB NOT NULL,
    seen_at     TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (source, fingerprint)
);

-- The record of a change outlives the agent and the run that asked for it, so deleting either clears the link. The log of changes, task_action_events, gets no such key: it is append-only, so clearing a link there would refuse every deletion. Links already left behind by a deleted agent or run are cleared first.
UPDATE task_action_proposals p SET task_id = NULL
 WHERE p.task_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = p.task_id);
UPDATE task_action_proposals p SET run_id = NULL
 WHERE p.run_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM task_runs r WHERE r.id = p.run_id);
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_task_id_fkey;
ALTER TABLE task_action_proposals ADD CONSTRAINT task_action_proposals_task_id_fkey
    FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE SET NULL;
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_run_id_fkey;
ALTER TABLE task_action_proposals ADD CONSTRAINT task_action_proposals_run_id_fkey
    FOREIGN KEY (run_id) REFERENCES task_runs(id) ON DELETE SET NULL;

-- An agent keeps one row in search_index, of type task, with its name and instructions, linking to its page. What it found stays out: an answer can quote data, so it is read only on the agent's own pages. Search returns these rows only to someone who may see agents.
CREATE OR REPLACE FUNCTION search_index_task_trigger()
RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM search_index WHERE type = 'task' AND entity_id = OLD.id::text;
        UPDATE summary_counts SET count = GREATEST(count - 1, 0)
        WHERE dimension = 'entity_type' AND key = 'task';
        RETURN OLD;
    END IF;

    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        tags, url_path, created_by, created_at, metadata
    ) VALUES (
        'task',
        NEW.id::text,
        NEW.name,
        NULLIF(NEW.prompt, ''),
        setweight(to_tsvector('english', COALESCE(NEW.name, '')), 'A') ||
            setweight(to_tsvector('english', COALESCE(NEW.prompt, '')), 'B') ||
            setweight(to_tsvector('english', COALESCE(NEW.description, '')), 'C'),
        NEW.updated_at,
        '{}',
        '/agents/' || NEW.id::text,
        NULLIF(NEW.created_by, ''),
        NEW.created_at,
        jsonb_build_object('trigger', NEW.trigger_type, 'enabled', NEW.enabled)
    )
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name,
        description = EXCLUDED.description,
        search_text = EXCLUDED.search_text,
        updated_at = EXCLUDED.updated_at,
        url_path = EXCLUDED.url_path,
        created_by = EXCLUDED.created_by,
        created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    IF TG_OP = 'INSERT' THEN
        INSERT INTO summary_counts (dimension, key, count) VALUES ('entity_type', 'task', 1)
        ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + 1;
    END IF;

    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- Only what search shows: a run finishing changes when the agent runs next, which search does not hold.
DROP TRIGGER IF EXISTS search_index_task_sync ON tasks;
CREATE TRIGGER search_index_task_sync
AFTER INSERT OR DELETE OR UPDATE OF name, prompt, description, trigger_type, enabled ON tasks
FOR EACH ROW EXECUTE FUNCTION search_index_task_trigger();

INSERT INTO search_index (
    type, entity_id, name, description, search_text, updated_at,
    tags, url_path, created_by, created_at, metadata
)
SELECT 'task', t.id::text, t.name, NULLIF(t.prompt, ''),
    setweight(to_tsvector('english', COALESCE(t.name, '')), 'A') ||
        setweight(to_tsvector('english', COALESCE(t.prompt, '')), 'B') ||
        setweight(to_tsvector('english', COALESCE(t.description, '')), 'C'),
    t.updated_at, '{}', '/agents/' || t.id::text, NULLIF(t.created_by, ''), t.created_at,
    jsonb_build_object('trigger', t.trigger_type, 'enabled', t.enabled)
FROM tasks t
ON CONFLICT (type, entity_id) DO UPDATE SET url_path = EXCLUDED.url_path
    WHERE search_index.url_path IS DISTINCT FROM EXCLUDED.url_path;

INSERT INTO summary_counts (dimension, key, count)
SELECT 'entity_type', 'task', COUNT(*) FROM tasks
ON CONFLICT (dimension, key) DO UPDATE SET count = EXCLUDED.count;

-- Every member may see and create agents, which can do nothing their creator cannot. Reading results is separate, because a result and the record of a run can hold data that someone who may only see the agent should not get. Roles are granted a permission only by the run that creates it, so a grant an admin has removed stays removed.
WITH added AS (
    INSERT INTO permissions (name, description, resource_type, action) VALUES
        ('view_tasks', 'See agents, their runs and what they use', 'tasks', 'view'),
        ('read_tasks', 'Read what every agent found and the record of what it did', 'tasks', 'read'),
        ('manage_tasks', 'Create, edit, delete, run and stop agents', 'tasks', 'manage')
    ON CONFLICT DO NOTHING
    RETURNING id, name
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, a.id FROM roles r, added a
WHERE r.deleted_at IS NULL
  AND (r.name = 'admin' OR (r.name = 'user' AND a.name IN ('view_tasks', 'manage_tasks')))
ON CONFLICT DO NOTHING;

-- What refers to users, teams and assets comes last: each foreign key stops writes to those tables until the migration commits.

-- An agent someone described and has not saved. It runs nothing and lapses.
CREATE TABLE IF NOT EXISTS task_drafts (
    id         UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    input      JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS task_drafts_user_idx ON task_drafts (user_id);
CREATE INDEX IF NOT EXISTS task_drafts_expires_idx ON task_drafts (expires_at);

-- The person who last saved it, who may read its results. An agent saved before this gets the person who created it, else the user it runs as, else the user who last saved it, worked out only when the column is added so that an owner since removed is not replaced.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'tasks'::regclass AND attname = 'owner_user_id' AND NOT attisdropped) THEN
        ALTER TABLE tasks ADD COLUMN owner_user_id UUID REFERENCES users(id) ON DELETE SET NULL;
        UPDATE tasks t SET owner_user_id = COALESCE(
            (SELECT u.id FROM users u WHERE 'user:' || replace(u.username, ':', '%3A') = t.created_by),
            (SELECT u.id FROM users u WHERE t.run_as_type = 'user' AND u.id::text = t.run_as_id),
            (SELECT u.id FROM users u WHERE 'user:' || replace(u.username, ':', '%3A') = t.updated_by));
    END IF;
END $$;

-- The service account that last saved it, when no person did: automation manages the agents it creates. An agent saved before this gets the account it runs as when that account also last saved it, matched by both id and name because a removed account's name can be taken again. Accounts are removed by marking them, so the reference is only cleared when the row itself goes.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'tasks'::regclass AND attname = 'owner_service_account_id' AND NOT attisdropped) THEN
        ALTER TABLE tasks ADD COLUMN owner_service_account_id UUID REFERENCES service_accounts(id) ON DELETE SET NULL;
        UPDATE tasks t SET owner_service_account_id = sa.id
          FROM service_accounts sa
         WHERE t.owner_user_id IS NULL AND sa.deleted_at IS NULL
           AND t.run_as_type = 'service_account' AND t.run_as_id = sa.id::text
           AND t.updated_by = 'service_account:' || replace(sa.name, ':', '%3A');
    END IF;
END $$;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_owner_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_owner_check CHECK (num_nonnulls(owner_user_id, owner_service_account_id) <= 1);

-- Who the agent reports to: one user or one team, or nobody. Deleting them leaves the agent reporting to nobody, and gives nobody else the place.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS reports_to_user_id UUID REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS reports_to_team_id UUID REFERENCES teams(id) ON DELETE SET NULL;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_reports_to_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_reports_to_check CHECK (num_nonnulls(reports_to_user_id, reports_to_team_id) <= 1);

-- The catalogue asset that stands for the agent, in lineage for example. Search leaves that asset out, since the agent has a row of its own.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS asset_id VARCHAR(255) REFERENCES assets(id) ON DELETE SET NULL;
CREATE UNIQUE INDEX IF NOT EXISTS tasks_asset_key ON tasks (asset_id) WHERE asset_id IS NOT NULL;

-- The draft it was saved from, so that a conversation which showed the draft can show the agent. The draft itself is gone by then.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS draft_id UUID;
CREATE INDEX IF NOT EXISTS tasks_draft_idx ON tasks (draft_id) WHERE draft_id IS NOT NULL;

---- create above / drop below ----

-- Removes every agent, its runs and its results, also where the tables were there before this migration. The changes agents made stay on record. An unexpected dependant stops the migration rather than being dropped with them.
DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name IN ('view_tasks', 'read_tasks', 'manage_tasks'));
DELETE FROM permissions WHERE name IN ('view_tasks', 'read_tasks', 'manage_tasks');
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_run_id_fkey;
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_task_id_fkey;
DROP TABLE IF EXISTS task_drafts;
DROP TABLE IF EXISTS task_alert_watch_alerts;
DROP TABLE IF EXISTS task_alert_watches;
DROP TABLE IF EXISTS task_webhook_signatures;
DROP TABLE IF EXISTS task_alert_sources;
DROP TABLE IF EXISTS task_trigger_matches;
DROP TABLE IF EXISTS task_trigger_events;
DROP TABLE IF EXISTS task_action_bindings;
DROP TABLE IF EXISTS task_run_steps;
DROP TABLE IF EXISTS task_dropped_tokens;
DROP TABLE IF EXISTS task_runs;
DROP TABLE IF EXISTS tasks;
DROP FUNCTION IF EXISTS search_index_task_trigger();
DELETE FROM search_index WHERE type = 'task';
DELETE FROM summary_counts WHERE dimension = 'entity_type' AND key = 'task';
