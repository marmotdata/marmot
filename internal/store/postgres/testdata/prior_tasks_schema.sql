-- A database that already has these tables: their schema before the migration whose name ends _agents.sql, kept as the statements that built it so that TestAgentsMigrationMatchesAFreshDatabase starts from what such a database holds.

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
    CONSTRAINT tasks_trigger_type_check CHECK (trigger_type IN ('once', 'schedule', 'event', 'manual')),
    CONSTRAINT tasks_run_as_type_check CHECK (run_as_type IN ('user', 'service_account'))
);

CREATE UNIQUE INDEX IF NOT EXISTS tasks_name_key ON tasks (lower(normalize(name, NFKC)));
CREATE INDEX IF NOT EXISTS tasks_due_idx ON tasks (next_run_at) WHERE enabled AND next_run_at IS NOT NULL;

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

CREATE INDEX IF NOT EXISTS task_runs_task_idx ON task_runs (task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS task_runs_pending_idx ON task_runs (scheduled_for) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS task_runs_running_idx ON task_runs (heartbeat_at) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS task_runs_created_idx ON task_runs (created_at);
CREATE INDEX IF NOT EXISTS task_runs_finished_idx ON task_runs (finished_at DESC) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS task_runs_pending_event_idx ON task_runs (task_id, created_at)
    WHERE status = 'pending' AND triggered_by = 'event';
CREATE UNIQUE INDEX IF NOT EXISTS task_runs_slot_key ON task_runs (task_id, scheduled_for)
    WHERE triggered_by IN ('once', 'schedule');
CREATE UNIQUE INDEX IF NOT EXISTS task_runs_running_key ON task_runs (task_id)
    WHERE status = 'running';
CREATE UNIQUE INDEX IF NOT EXISTS task_runs_pending_manual_key ON task_runs (task_id)
    WHERE status = 'pending' AND triggered_by = 'manual';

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
    CONSTRAINT task_run_steps_seq_key UNIQUE (run_id, seq)
);

ALTER TABLE tasks
    ADD COLUMN actions_paused        BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN actions_paused_reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN actions_paused_by     VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN actions_paused_at     TIMESTAMPTZ;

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
    CONSTRAINT task_action_bindings_risk_check CHECK (risk BETWEEN 0 AND 3),
    CONSTRAINT task_action_bindings_approvals_check CHECK (
        approvals BETWEEN 0 AND 8
        AND ((risk = 0 AND approvals = 0) OR (risk > 0 AND approvals >= 1))
        AND (risk < 3 OR approvals >= 2))
);

ALTER TABLE task_run_steps ADD COLUMN output TEXT;

ALTER TABLE tasks ADD COLUMN alert JSONB;

CREATE TABLE IF NOT EXISTS task_trigger_events (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    origin           VARCHAR(20) NOT NULL,
    fingerprint      TEXT NOT NULL,
    bucket           TIMESTAMPTZ NOT NULL,
    source           VARCHAR(255) NOT NULL DEFAULT '',
    trigger          VARCHAR(100) NOT NULL DEFAULT '',
    target_kind      VARCHAR(100) NOT NULL DEFAULT '',
    target_namespace VARCHAR(253) NOT NULL DEFAULT '',
    target_name      VARCHAR(253) NOT NULL DEFAULT '',
    facts            JSONB NOT NULL DEFAULT '{}',
    detail           TEXT NOT NULL DEFAULT '',
    labels           JSONB NOT NULL DEFAULT '{}',
    observed_at      TIMESTAMPTZ NOT NULL,
    received_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    enrolment        TEXT NOT NULL DEFAULT '',
    CONSTRAINT task_trigger_events_key UNIQUE (fingerprint, bucket)
);

CREATE INDEX IF NOT EXISTS task_trigger_events_received_idx ON task_trigger_events (received_at);

CREATE TABLE IF NOT EXISTS task_trigger_matches (
    event_id   UUID NOT NULL REFERENCES task_trigger_events(id) ON DELETE CASCADE,
    task_id    UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    target_key TEXT NOT NULL,
    outcome    VARCHAR(20) NOT NULL,
    run_id     UUID REFERENCES task_runs(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (event_id, task_id),
    CONSTRAINT task_trigger_matches_outcome_check CHECK (outcome IN (
        'started', 'coalesced', 'cooldown', 'busy', 'queue_full', 'held', 'released', 'discarded',
        'paused', 'breaker', 'resolved', 'disabled'))
);

CREATE TABLE IF NOT EXISTS task_alert_sources (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    name             VARCHAR(100) NOT NULL,
    provider         VARCHAR(20) NOT NULL,
    endpoint_id      VARCHAR(64) NOT NULL,
    secret_sha256    BYTEA NOT NULL,
    secret_encrypted TEXT NOT NULL DEFAULT '',
    created_by       VARCHAR(255) NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rotated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT task_alert_sources_provider_check CHECK (provider IN ('alertmanager', 'grafana', 'datadog'))
);

CREATE UNIQUE INDEX IF NOT EXISTS task_alert_sources_name_key ON task_alert_sources (lower(name));
CREATE UNIQUE INDEX IF NOT EXISTS task_alert_sources_endpoint_key ON task_alert_sources (endpoint_id);

ALTER TABLE tasks RENAME COLUMN alert TO on_event;
ALTER TABLE tasks
    ADD COLUMN concurrency VARCHAR(10) NOT NULL DEFAULT 'coalesce',
    ADD COLUMN queue_limit SMALLINT NOT NULL DEFAULT 10;
ALTER TABLE tasks ADD CONSTRAINT tasks_concurrency_check CHECK (concurrency IN ('coalesce', 'queue', 'ignore'));
ALTER TABLE tasks ADD CONSTRAINT tasks_queue_limit_check CHECK (queue_limit BETWEEN 1 AND 50);

ALTER TABLE task_trigger_events RENAME COLUMN origin TO kind;
ALTER TABLE task_trigger_events
    ADD COLUMN plugin VARCHAR(100) NOT NULL DEFAULT '',
    ADD COLUMN event VARCHAR(160) NOT NULL DEFAULT '',
    ADD COLUMN payload JSONB;
ALTER TABLE task_trigger_events ADD CONSTRAINT task_trigger_events_kind_check
    CHECK (kind IN ('catalogue', 'pipelines', 'plugin', 'alert'));

CREATE INDEX IF NOT EXISTS task_trigger_matches_task_idx ON task_trigger_matches (task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS task_trigger_matches_held_idx ON task_trigger_matches (task_id, created_at)
    WHERE outcome = 'held';
CREATE INDEX IF NOT EXISTS task_trigger_matches_repeat_idx ON task_trigger_matches (task_id, target_key, created_at DESC)
    WHERE outcome IN ('started', 'coalesced');

CREATE TABLE IF NOT EXISTS task_alert_watches (
    source       VARCHAR(255) PRIMARY KEY,
    provider     VARCHAR(20) NOT NULL,
    polled_at    TIMESTAMPTZ,
    next_poll_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    failures     INTEGER NOT NULL DEFAULT 0,
    last_error   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS task_alert_watch_alerts (
    source      VARCHAR(255) NOT NULL REFERENCES task_alert_watches(source) ON DELETE CASCADE,
    fingerprint VARCHAR(200) NOT NULL,
    alert       JSONB NOT NULL,
    seen_at     TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (source, fingerprint)
);

ALTER TABLE task_action_bindings ADD COLUMN approvers JSONB NOT NULL DEFAULT '[]';
ALTER TABLE task_action_bindings DROP CONSTRAINT task_action_bindings_approvals_check;
ALTER TABLE task_action_bindings ADD CONSTRAINT task_action_bindings_approvals_check CHECK (
    approvals BETWEEN 0 AND 8
    AND ((risk = 0 AND approvals = 0)
        OR (risk > 0 AND (approvals >= 1 OR (risk < 3 AND reversibility = 'reversible'))))
    AND (risk < 3 OR approvals >= 2));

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
        '/tasks/' || NEW.id::text,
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

CREATE TRIGGER search_index_task_sync
AFTER INSERT OR DELETE OR UPDATE OF name, prompt, description, trigger_type, enabled ON tasks
FOR EACH ROW EXECUTE FUNCTION search_index_task_trigger();

INSERT INTO summary_counts (dimension, key, count) VALUES ('entity_type', 'task', 0);
