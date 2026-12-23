-- How a change through a tool reaches its target: directly, or through what defines it. target_mrn is the catalog's asset for the target and for_target the asset a change to a repository is meant for, both empty when not known. path_evidence is what the catalog said manages it when it was planned, as [{"from", "says", "about", "ref"}]. A change from before this has an empty path.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS path VARCHAR(20) NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS path_evidence JSONB NOT NULL DEFAULT '[]';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS target_mrn TEXT NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS for_target TEXT NOT NULL DEFAULT '';

---- create above / drop below ----

ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS for_target;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS target_mrn;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS path_evidence;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS path;
