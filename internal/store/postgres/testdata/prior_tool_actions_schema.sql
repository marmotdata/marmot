-- A database that already has these tables: their schema before the migration whose name ends _tool_actions.sql, kept as the statements that built it so that TestToolActionsMigrationMatchesAFreshDatabase starts from what such a database holds. tasks and task_runs stand in for the tables theirs referred to.

CREATE TABLE tasks (id UUID PRIMARY KEY DEFAULT uuid_generate_v4(), name VARCHAR(255) NOT NULL DEFAULT '');
CREATE TABLE task_runs (id UUID PRIMARY KEY DEFAULT uuid_generate_v4());

CREATE TABLE IF NOT EXISTS task_action_settings (
    id             BOOLEAN PRIMARY KEY DEFAULT true,
    actions_paused BOOLEAN NOT NULL DEFAULT false,
    reason         TEXT NOT NULL DEFAULT '',
    updated_by     VARCHAR(255) NOT NULL DEFAULT '',
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT task_action_settings_single CHECK (id)
);
INSERT INTO task_action_settings (id) VALUES (true) ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS task_action_proposals (
    id                  UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    task_id             UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    run_id              UUID REFERENCES task_runs(id) ON DELETE SET NULL,
    source              VARCHAR(255) NOT NULL,
    action              VARCHAR(63) NOT NULL,
    params              JSONB NOT NULL DEFAULT '{}',
    risk                SMALLINT NOT NULL,
    reversibility       VARCHAR(20) NOT NULL,
    manifest_digest     TEXT NOT NULL,
    run_as_type         VARCHAR(20) NOT NULL,
    run_as_id           TEXT NOT NULL,
    run_as_name         VARCHAR(255) NOT NULL DEFAULT '',
    actor               VARCHAR(255) NOT NULL,
    origin              VARCHAR(255) NOT NULL,
    reason              TEXT NOT NULL DEFAULT '',
    plan                JSONB,
    target              VARCHAR(512) NOT NULL DEFAULT '',
    target_kind         VARCHAR(100) NOT NULL DEFAULT '',
    trigger_target      JSONB,
    evidence            JSONB NOT NULL DEFAULT '[]',
    status              VARCHAR(20) NOT NULL DEFAULT 'pending',
    approvals_required  INTEGER NOT NULL,
    proposed_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at          TIMESTAMPTZ NOT NULL,
    approval_expires_at TIMESTAMPTZ,
    approval_digest     BYTEA,
    plan_receipt        JSONB,
    execute_receipt     JSONB,
    result              JSONB,
    error_code          VARCHAR(50) NOT NULL DEFAULT '',
    error               TEXT NOT NULL DEFAULT '',
    undo_of             UUID REFERENCES task_action_proposals(id) ON DELETE SET NULL,
    undone_by           UUID REFERENCES task_action_proposals(id) ON DELETE SET NULL,
    refired_at          TIMESTAMPTZ,
    decided_by          VARCHAR(255) NOT NULL DEFAULT '',
    decided_at          TIMESTAMPTZ,
    executed_at         TIMESTAMPTZ,
    finished_at         TIMESTAMPTZ,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT task_action_proposals_status_check CHECK (status IN (
        'pending', 'approving', 'executing', 'succeeded', 'failed', 'stale',
        'rejected', 'expired', 'refused', 'undone')),
    CONSTRAINT task_action_proposals_approvals_check CHECK (approvals_required >= 1 AND (risk < 3 OR approvals_required >= 2))
);

CREATE INDEX IF NOT EXISTS task_action_proposals_task_idx ON task_action_proposals (task_id, proposed_at DESC);
CREATE INDEX IF NOT EXISTS task_action_proposals_run_idx ON task_action_proposals (run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS task_action_proposals_open_idx ON task_action_proposals (expires_at)
    WHERE status IN ('pending', 'approving');
CREATE INDEX IF NOT EXISTS task_action_proposals_status_idx ON task_action_proposals (status, proposed_at DESC);
CREATE INDEX IF NOT EXISTS task_action_proposals_target_idx ON task_action_proposals (task_id, target_kind, target, executed_at DESC)
    WHERE status = 'succeeded';
CREATE UNIQUE INDEX IF NOT EXISTS task_action_proposals_undo_key ON task_action_proposals (undo_of)
    WHERE undo_of IS NOT NULL AND status NOT IN ('failed', 'stale', 'rejected', 'expired', 'refused');

CREATE TABLE IF NOT EXISTS task_action_approvals (
    proposal_id      UUID NOT NULL REFERENCES task_action_proposals(id) ON DELETE CASCADE,
    user_id          UUID NOT NULL,
    username         VARCHAR(255) NOT NULL,
    digest           BYTEA NOT NULL,
    authenticated_at TIMESTAMPTZ NOT NULL,
    approved_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (proposal_id, user_id)
);

CREATE TABLE IF NOT EXISTS task_action_events (
    seq         BIGINT PRIMARY KEY,
    proposal_id UUID,
    task_id     UUID,
    kind        VARCHAR(40) NOT NULL,
    actor       VARCHAR(255) NOT NULL DEFAULT '',
    body        TEXT NOT NULL,
    prev_hash   BYTEA NOT NULL,
    hash        BYTEA NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS task_action_events_proposal_idx ON task_action_events (proposal_id, seq) WHERE proposal_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS task_action_events_task_idx ON task_action_events (task_id, seq) WHERE task_id IS NOT NULL;

CREATE OR REPLACE FUNCTION task_action_events_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'task_action_events is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS task_action_events_append_only ON task_action_events;
CREATE TRIGGER task_action_events_append_only
BEFORE UPDATE OR DELETE ON task_action_events
FOR EACH ROW EXECUTE FUNCTION task_action_events_append_only();

ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approvers JSONB NOT NULL DEFAULT '[]';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approval_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_approvals_check;
ALTER TABLE task_action_proposals ADD CONSTRAINT task_action_proposals_approvals_check CHECK (
    (approvals_required >= 1 OR (risk < 3 AND reversibility = 'reversible'))
    AND (risk < 3 OR approvals_required >= 2));
