-- How a change through a tool reaches its target: directly, or through what defines it. target_mrn is the catalog's asset for the target and for_target the asset a change to a repository is meant for, both empty when not known. path_evidence is what the catalog said manages it when it was planned, as [{"from", "says", "about", "ref"}]. A change from before this has an empty path.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS path VARCHAR(20) NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS path_evidence JSONB NOT NULL DEFAULT '[]';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS target_mrn TEXT NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS for_target TEXT NOT NULL DEFAULT '';

-- What somebody said about changes that are still to come. An allow is one person's approval given in advance, for one tool as it was then, on one target of one pipeline as it was set up then, for at most 30 days. A deny says that a tool, or every tool where action is empty, never changes a target, or anything where target is empty. runs_on is a hash of the pipeline's settings and, for one served from outside Marmot, who served it. 720 hours is 30 days whatever the time zone does. says is the sentence the person agreed to. There are no foreign keys: a rule is a record, and one whose person or pipeline is gone does nothing.
CREATE TABLE IF NOT EXISTS action_rules (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    mode             TEXT NOT NULL CHECK (mode IN ('allow', 'deny')),
    set_by           UUID NOT NULL,
    pipeline_id      UUID NOT NULL,
    action           TEXT NOT NULL DEFAULT '',
    target           TEXT NOT NULL DEFAULT '',
    target_kind      TEXT NOT NULL DEFAULT '',
    target_mrn       TEXT NOT NULL DEFAULT '',
    tool_version     INTEGER,
    tool_digest      TEXT NOT NULL DEFAULT '',
    runs_on          TEXT NOT NULL DEFAULT '',
    says             TEXT NOT NULL,
    authenticated_at TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL,
    expires_at       TIMESTAMPTZ,
    revoked_at       TIMESTAMPTZ,
    revoked_by       TEXT NOT NULL DEFAULT '',
    CONSTRAINT action_rules_allow_check CHECK (mode = 'deny' OR (action <> '' AND target <> '' AND tool_version >= 1 AND tool_digest <> '' AND runs_on <> ''
        AND authenticated_at IS NOT NULL AND expires_at IS NOT NULL AND expires_at <= created_at + INTERVAL '720 hours'))
);
CREATE INDEX IF NOT EXISTS action_rules_live_idx ON action_rules (pipeline_id) WHERE revoked_at IS NULL;

ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS standing_rule_id UUID;
-- The backstop that survives a bug in the service: nothing that destroys or cannot be put back ever runs on an approval given in advance.
ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_standing_check;
ALTER TABLE task_action_proposals ADD CONSTRAINT task_action_proposals_standing_check CHECK (
    approval_rule <> 'standing' OR (standing_rule_id IS NOT NULL AND risk < 3 AND approvals_required = 1 AND reversibility IN ('reversible', 'self_healing')));

---- create above / drop below ----

ALTER TABLE task_action_proposals DROP CONSTRAINT IF EXISTS task_action_proposals_standing_check;
UPDATE task_action_proposals SET approval_rule = 'approvers' WHERE approval_rule = 'standing';
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS standing_rule_id;
DROP TABLE IF EXISTS action_rules;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS for_target;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS target_mrn;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS path_evidence;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS path;
