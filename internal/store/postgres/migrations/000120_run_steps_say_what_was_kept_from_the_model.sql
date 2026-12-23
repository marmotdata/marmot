-- A step can hold what the run's own model was not told, such as what a plugin says of a change, so the run's class does not cover it. Empty means that the step holds no more than its run.
ALTER TABLE task_run_steps ADD COLUMN IF NOT EXISTS held_class TEXT NOT NULL DEFAULT '';
UPDATE task_run_steps SET held_class = 'untraced' WHERE tool = 'propose_action';

---- create above / drop below ----

ALTER TABLE task_run_steps DROP COLUMN IF EXISTS held_class;
