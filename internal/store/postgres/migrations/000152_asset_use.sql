-- How much the tables of a source are used by its own counters, so that Marmot measures those first. It is a number for each table and says nothing of who used it or how. Each reading replaces all rows of its source, and they go with the table, the source and the switch that lets Marmot count.
CREATE TABLE IF NOT EXISTS asset_use (
    schedule_id UUID             NOT NULL REFERENCES ingestion_schedules(id) ON DELETE CASCADE,
    asset_id    VARCHAR(255)     NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    counter     BIGINT           NOT NULL,
    per_day     DOUBLE PRECISION NOT NULL DEFAULT 0,
    read_at     TIMESTAMPTZ      NOT NULL,
    unsure      BOOLEAN          NOT NULL DEFAULT false,
    -- since is when the watch began that nothing broke, seen how many scans others made from then on and last_read the first day of the month of the last of them. mark is what the counter is of, and another one breaks the watch.
    since       TIMESTAMPTZ      NOT NULL,
    seen        BIGINT           NOT NULL DEFAULT 0,
    last_read   DATE,
    -- clean_at is when the counter was last read after a run in which Marmot did not scan the table itself. A watch without that for long says nothing.
    clean_at    TIMESTAMPTZ      NOT NULL,
    mark        TEXT             NOT NULL,
    PRIMARY KEY (schedule_id, asset_id)
);

-- For deleting an asset.
CREATE INDEX IF NOT EXISTS idx_asset_use_asset ON asset_use (asset_id);

---- create above / drop below ----

DROP TABLE IF EXISTS asset_use;
