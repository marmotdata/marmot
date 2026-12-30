-- What people wrote on an asset a run removed, one row for each row that went with it, so that it comes back whole. Nothing here refers to a row elsewhere, and nothing goes with removed_assets, which the release before this one clears by itself.
CREATE TABLE IF NOT EXISTS removed_rows (
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    asset_id   VARCHAR(255) NOT NULL,
    table_name TEXT         NOT NULL,
    kept       JSONB        NOT NULL,
    removed_at TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_removed_rows_asset ON removed_rows (asset_id);
-- A run asks by MRN whether what it is about to create is put away.
CREATE INDEX IF NOT EXISTS idx_removed_rows_mrn ON removed_rows ((kept->>'mrn')) WHERE table_name = 'removed_assets';
-- Also by one it had before.
CREATE INDEX IF NOT EXISTS idx_removed_rows_old_mrns ON removed_rows USING gin ((kept->'old_mrns')) WITH (fastupdate = off) WHERE table_name = 'removed_assets';
-- What comes back asks whether an entry is also about something else that is still away.
CREATE INDEX IF NOT EXISTS idx_removed_rows_entry ON removed_rows ((kept->>'entry_id')) WHERE table_name = 'knowledge_links';

-- Why Marmot tagged an asset as sensitive: a digest of what people wrote on the earlier asset of_id, which is put away. Without asset_id a person took the tag off the asset with that mrn, so that this no longer puts it on there.
CREATE TABLE IF NOT EXISTS removed_marks (
    asset_id VARCHAR(255),
    of_id    VARCHAR(255) NOT NULL,
    said     TEXT         NOT NULL,
    mrn      TEXT
);
CREATE INDEX IF NOT EXISTS idx_removed_marks_asset ON removed_marks (asset_id);
CREATE INDEX IF NOT EXISTS idx_removed_marks_of ON removed_marks (of_id);

---- create above / drop below ----

DROP TABLE IF EXISTS removed_marks;
DROP TABLE IF EXISTS removed_rows;
