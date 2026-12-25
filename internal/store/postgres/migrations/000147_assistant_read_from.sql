-- Where each result in the assistant's history came from, so that it can be judged again when a table is tagged after it was read.
ALTER TABLE assistant_conversations ADD COLUMN IF NOT EXISTS read_from JSONB NOT NULL DEFAULT '[]';

---- create above / drop below ----

ALTER TABLE assistant_conversations DROP COLUMN IF EXISTS read_from;
