-- What an asset lost when a run no longer found it, which may be a right its login lost, a filter or an outage. When a run finds it again within 90 days it comes back with its id and what is in kept: who follows it, the data products it was put in by hand, the tasks about it and what people took off it. Nothing here refers to a row elsewhere, as any of it may be gone by then. A person who deletes an asset leaves no row.
CREATE TABLE IF NOT EXISTS removed_assets (
    asset_id   VARCHAR(255) PRIMARY KEY,
    mrn        TEXT         NOT NULL,
    old_mrns   TEXT[]       NOT NULL DEFAULT '{}',
    writer     TEXT         NOT NULL,
    created_at TIMESTAMPTZ  NOT NULL,
    removed_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    kept       JSONB        NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_removed_assets_mrn ON removed_assets (mrn);
CREATE INDEX IF NOT EXISTS idx_removed_assets_removed_at ON removed_assets (removed_at);
CREATE INDEX IF NOT EXISTS idx_removed_assets_old_mrns ON removed_assets (asset_id) WHERE old_mrns <> '{}';

-- The lineage people drew to or from such an asset. It is drawn again once both ends are there, in whatever order they come back.
CREATE TABLE IF NOT EXISTS removed_lineage (
    id         UUID         PRIMARY KEY,
    source_id  VARCHAR(255) NOT NULL,
    target_id  VARCHAR(255) NOT NULL,
    edge       JSONB        NOT NULL,
    removed_at TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_removed_lineage_source ON removed_lineage (source_id);
CREATE INDEX IF NOT EXISTS idx_removed_lineage_target ON removed_lineage (target_id);
CREATE INDEX IF NOT EXISTS idx_removed_lineage_removed_at ON removed_lineage (removed_at);

---- create above / drop below ----

DROP TABLE IF EXISTS removed_lineage;
DROP TABLE IF EXISTS removed_assets;
