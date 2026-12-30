-- Until when somebody may have read a table at its source, so that Marmot says that nobody did only of whole months in which it would have known. quiet_since is the last such time and quiet_before the last one before the month that is in. tuples is how many rows were read by the source's counter, which tells of reads it counts no scan for, and read_before is the month of a read before that of last_read.
ALTER TABLE asset_use
    ADD COLUMN IF NOT EXISTS tuples       BIGINT      NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS quiet_since  TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS quiet_before TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS read_before  DATE;

-- Until now it could be a month too late.
UPDATE asset_use SET last_read = NULL;

---- create above / drop below ----

ALTER TABLE asset_use
    DROP COLUMN IF EXISTS tuples,
    DROP COLUMN IF EXISTS quiet_since,
    DROP COLUMN IF EXISTS quiet_before,
    DROP COLUMN IF EXISTS read_before;
