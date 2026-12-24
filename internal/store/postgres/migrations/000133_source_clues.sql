-- What a pipeline saw that can point to a source nobody has connected, such as a container that runs a database. Each run of the pipeline replaces its own. A row without a pipeline is a thing a person ignored, which stays when the thing goes and comes back.
CREATE TABLE IF NOT EXISTS source_clues (
    id          BIGINT       GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    schedule_id UUID         REFERENCES ingestion_schedules(id) ON DELETE CASCADE,
    asset_id    VARCHAR(255) REFERENCES assets(id) ON DELETE CASCADE,
    kind        TEXT         NOT NULL CHECK (kind IN ('container', 'ignored')),
    -- thing names what was seen the same way in every run and pipeline, such as container:nas/shop-db.
    thing       TEXT         NOT NULL,
    facts       JSONB        NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CHECK ((kind = 'ignored') = (schedule_id IS NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS source_clues_thing_idx ON source_clues (schedule_id, thing) NULLS NOT DISTINCT;
CREATE INDEX IF NOT EXISTS source_clues_asset_idx ON source_clues (asset_id);

---- create above / drop below ----

DROP TABLE IF EXISTS source_clues;
