-- A break-glass tool changes a target directly although something else manages it. reason is why a person approved such a change, in their own words. follow_up is open from when it ran until somebody says the same change was made where the target is defined, or it was undone.
ALTER TABLE task_action_approvals ADD COLUMN IF NOT EXISTS reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS follow_up VARCHAR(10) NOT NULL DEFAULT '' CHECK (follow_up IN ('', 'open', 'done'));

---- create above / drop below ----

ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS follow_up;
ALTER TABLE task_action_approvals DROP COLUMN IF EXISTS reason;
