---- tern: disable-tx ----

-- Each search looks at the partitioned tables, which are few among the assets.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_assets_partitioned ON assets (id) WHERE type = 'Table' AND metadata ? 'partition_key';

---- create above / drop below ----

DROP INDEX IF EXISTS idx_assets_partitioned;
