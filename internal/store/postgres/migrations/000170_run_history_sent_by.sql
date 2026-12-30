-- Which writer of assets sent an event of a run, as asset_contributions names it, so that a result can be told apart from one that somebody else sent for a job they don't describe. It is empty for an event that came in before this column was here.
ALTER TABLE run_history ADD COLUMN IF NOT EXISTS sent_by TEXT;

---- create above / drop below ----

ALTER TABLE run_history DROP COLUMN IF EXISTS sent_by;
