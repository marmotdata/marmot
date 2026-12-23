-- stop_seq goes up each time everything is stopped, so a server that waits for a runner sees a stop that was lifted again before it looked.
ALTER TABLE task_action_settings ADD COLUMN IF NOT EXISTS stop_seq BIGINT NOT NULL DEFAULT 0;

---- create above / drop below ----

ALTER TABLE task_action_settings DROP COLUMN IF EXISTS stop_seq;
