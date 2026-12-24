-- approval_reason_read is set when approval_reason is only what the run read before it asked. params is what the change was given that an approval in advance was made from; NULL is a rule from before this was kept, which never covers a run that read such data. leads_to is what that change was planned to lead to.
ALTER TABLE task_action_proposals ADD COLUMN IF NOT EXISTS approval_reason_read BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE action_rules ADD COLUMN IF NOT EXISTS params JSONB;
ALTER TABLE action_rules ADD COLUMN IF NOT EXISTS leads_to JSONB;

---- create above / drop below ----

ALTER TABLE action_rules DROP COLUMN IF EXISTS params;
ALTER TABLE action_rules DROP COLUMN IF EXISTS leads_to;
ALTER TABLE task_action_proposals DROP COLUMN IF EXISTS approval_reason_read;
