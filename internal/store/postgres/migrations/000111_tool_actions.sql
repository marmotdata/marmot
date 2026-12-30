-- Changes made through plugin tools: what was asked for, who approved it and what happened. A database that already has these tables is brought up to this schema: tables and indexes are created only when missing, later columns are added, and the constraint, function and trigger are replaced.

-- One row, always: the CHECK and the primary key keep it that way, so the setting can never be missing and read as "not paused".
CREATE TABLE IF NOT EXISTS task_action_settings (
    id             BOOLEAN PRIMARY KEY DEFAULT true,
    actions_paused BOOLEAN NOT NULL DEFAULT false,
    reason         TEXT NOT NULL DEFAULT '',
    updated_by     VARCHAR(255) NOT NULL DEFAULT '',
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT task_action_settings_single CHECK (id)
);
INSERT INTO task_action_settings (id) VALUES (true) ON CONFLICT (id) DO NOTHING;

-- Every write asked for, what it was shown to do, who approved it and what happened. task_id and run_id are links only: a change asked for in chat or over MCP has neither, and the record outlives both, which task_name keeps readable. They have no foreign key here, since tasks may not exist yet; the migration that creates those adds keys that clear a link when its task or run is deleted.
CREATE TABLE IF NOT EXISTS task_action_proposals (
    id                  UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    task_id             UUID,
    run_id              UUID,
    source              VARCHAR(255) NOT NULL,
    action              VARCHAR(63) NOT NULL,
    params              JSONB NOT NULL DEFAULT '{}',
    risk                SMALLINT NOT NULL,
    reversibility       VARCHAR(20) NOT NULL,
    manifest_digest     TEXT NOT NULL,
    -- Who the action runs as and the origin it carries, both fixed when it is asked for.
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
    -- Fixed when the first person approves, so every approver approves the same digest; cleared when the window closes or the change is planned again.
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
        'rejected', 'expired', 'refused', 'undone'))
);

-- approvers names who may approve instead of the pipeline's owner and the admins, as [{"type": "user" | "team", "id": "..."}], and approval_reason says why a change that needs no approval waited for one.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approvers JSONB NOT NULL DEFAULT '[]';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approval_reason TEXT NOT NULL DEFAULT '';
-- approval_rule is which rule decided how many people must approve, worked out again as each person approves. planned_approvers is who could approve when it was planned, so a later approval can show who has gone since. reason_by says who wrote reason: a model or Marmot.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approval_rule VARCHAR(20) NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS planned_approvers JSONB NOT NULL DEFAULT '[]';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS reason_by VARCHAR(20) NOT NULL DEFAULT 'model';

-- version names the plan an approver is shown, a hash worked out each time it is planned. approver_record is who could approve a destructive change at its last approval against when it was planned. undo_asked_by is the user who asked for an undo.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS version TEXT NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approver_record JSONB;
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS undo_asked_by TEXT NOT NULL DEFAULT '';

ALTER TABLE task_action_proposals ALTER COLUMN task_id DROP NOT NULL;
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_task_id_fkey;
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_run_id_fkey;

-- The backstop that survives a bug in the service: no approval only at risk 1, for a change that can be undone. Changes that already ran without approval at risk 2 keep their record under a rule of their own, earlier, which the service gives to nothing new. approvals_required stays at two for risk 3 even when a sole admin approves alone, which approval_rule records.
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_approvals_check;
UPDATE task_action_proposals SET approval_rule = 'earlier' WHERE approvals_required < 1 AND risk = 2 AND reversibility = 'reversible' AND approval_rule = '';
ALTER TABLE task_action_proposals ADD CONSTRAINT task_action_proposals_approvals_check CHECK (
    (approvals_required >= 1 OR (reversibility = 'reversible' AND (risk = 1 OR (risk = 2 AND approval_rule = 'earlier'))))
    AND (risk < 3 OR approvals_required >= 2));

CREATE INDEX IF NOT EXISTS task_action_proposals_task_idx ON task_action_proposals (task_id, proposed_at DESC);
CREATE INDEX IF NOT EXISTS task_action_proposals_run_idx ON task_action_proposals (run_id) WHERE run_id IS NOT NULL;
-- How many changes one chat turn, MCP call or task run has asked for.
CREATE INDEX IF NOT EXISTS task_action_proposals_origin_idx ON task_action_proposals (origin);
CREATE INDEX IF NOT EXISTS task_action_proposals_open_idx ON task_action_proposals (expires_at)
    WHERE status IN ('pending', 'approving');
CREATE INDEX IF NOT EXISTS task_action_proposals_status_idx ON task_action_proposals (status, proposed_at DESC);
CREATE INDEX IF NOT EXISTS task_action_proposals_target_idx ON task_action_proposals (task_id, target_kind, target, executed_at DESC)
    WHERE status = 'succeeded';
-- Marmot words the reason of an undo itself.
UPDATE task_action_proposals SET reason_by = 'marmot' WHERE undo_of IS NOT NULL AND reason_by = 'model';

-- An action is undone at most once, and an undo that may have run counts as one that did. The index that was here before let a second undo follow one of those, so where that happened only one keeps its link: one that ran or waits, else the latest. The log still says what each undid.
WITH taken AS (
    SELECT id, row_number() OVER (PARTITION BY undo_of ORDER BY status = 'failed', proposed_at DESC, id) AS n FROM task_action_proposals
     WHERE undo_of IS NOT NULL AND (status NOT IN ('failed', 'stale', 'rejected', 'expired', 'refused') OR error_code IN ('outcome_unknown', 'receipt_unverified', 'interrupted'))
)
UPDATE task_action_proposals p SET undo_of = NULL FROM taken WHERE taken.id = p.id AND taken.n > 1;
DROP INDEX IF EXISTS task_action_proposals_undo_key;
CREATE UNIQUE INDEX task_action_proposals_undo_key ON task_action_proposals (undo_of)
    WHERE undo_of IS NOT NULL AND (status NOT IN ('failed', 'stale', 'rejected', 'expired', 'refused') OR error_code IN ('outcome_unknown', 'receipt_unverified', 'interrupted'));

-- What the task was called when it asked, so its changes can still be read once it is gone. Where tasks are already kept, the changes they made take their names from them.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS task_name VARCHAR(255) NOT NULL DEFAULT '';
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('tasks') AND attname = 'name' AND NOT attisdropped) THEN
        UPDATE task_action_proposals p SET task_name = left(t.name, 255) FROM tasks t WHERE t.id = p.task_id AND p.task_name = '';
    END IF;
END $$;

-- What the plugin called the tool when the change was asked for, empty for one from before this column.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS tool_title TEXT NOT NULL DEFAULT '';

-- The pipeline a change belongs to, since a name can pass to another pipeline, and a keyed hash of the settings it was planned against, NULL when a runner outside Marmot serves it. pipeline_id has no foreign key: the record outlives the pipeline and still says which one it was. A change made before this column takes the pipeline of its name only if that is older than the change.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS pipeline_id UUID;
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS config_hash BYTEA;
UPDATE task_action_proposals p SET pipeline_id = sc.id FROM ingestion_schedules sc
WHERE p.pipeline_id IS NULL AND sc.name = p.source AND sc.created_at <= p.proposed_at;

-- One row per person who approved, with the digest they approved and when they last signed in. The primary key makes one person count once.
CREATE TABLE IF NOT EXISTS task_action_approvals (
    proposal_id      UUID NOT NULL REFERENCES task_action_proposals(id) ON DELETE CASCADE,
    user_id          UUID NOT NULL,
    username         VARCHAR(255) NOT NULL,
    digest           BYTEA NOT NULL,
    authenticated_at TIMESTAMPTZ NOT NULL,
    approved_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (proposal_id, user_id)
);

-- Append-only, hash-chained log of every state change, approval and refusal. Each row's hash is SHA-256 over the previous row's hash and the row's body, which is stored exactly as hashed; seq leaves no gap. No foreign keys: the log outlives what it is about.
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

-- The application never updates or deletes a log row; refusing it here too means a bug or a stray statement cannot either. Someone who owns the table can still drop this, which the hash chain then shows.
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
-- A row trigger does not see TRUNCATE.
DROP TRIGGER IF EXISTS task_action_events_no_truncate ON task_action_events;
CREATE TRIGGER task_action_events_no_truncate
BEFORE TRUNCATE ON task_action_events
FOR EACH STATEMENT EXECUTE FUNCTION task_action_events_append_only();

-- Everyone may use tools and approve, which the service narrows to the pipeline's owner, the admins and anyone named. Roles are granted a permission only by the run that creates it, so a grant an admin has removed stays removed.
WITH added AS (
    INSERT INTO permissions (name, description, resource_type, action) VALUES
        ('use_tools', 'Read and ask for changes through the tools of pipelines that have them switched on', 'tool', 'use'),
        ('approve_tools', 'Approve or reject changes to the pipelines you own, or that name you', 'tool', 'approve'),
        ('manage_tools', 'Switch tools on for a pipeline and pause every change', 'tool', 'manage')
    ON CONFLICT DO NOTHING
    RETURNING id, name
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, a.id FROM roles r, added a
WHERE r.deleted_at IS NULL
  AND (r.name = 'admin' OR (r.name = 'user' AND a.name IN ('use_tools', 'approve_tools')))
ON CONFLICT DO NOTHING;

---- create above / drop below ----

-- Removes every action and its log, also where the tables were there before this migration. Nothing outside these tables refers to them, so an unexpected dependant stops the migration rather than being dropped with them.
DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name IN ('use_tools', 'approve_tools', 'manage_tools'));
DELETE FROM permissions WHERE name IN ('use_tools', 'approve_tools', 'manage_tools');
DROP TABLE IF EXISTS task_action_events;
DROP FUNCTION IF EXISTS task_action_events_append_only();
DROP TABLE IF EXISTS task_action_approvals;
DROP TABLE IF EXISTS task_action_proposals;
DROP TABLE IF EXISTS task_action_settings;
