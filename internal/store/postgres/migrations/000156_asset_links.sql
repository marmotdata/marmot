-- What an asset is reached or named by, and what it names that another asset may answer to, each as one writer of the asset sent it. Rows go with that writer's contribution, whichever way it goes.
CREATE TABLE IF NOT EXISTS asset_identifiers (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    asset_id VARCHAR(255) NOT NULL,
    writer TEXT NOT NULL,
    -- relation is empty on what the asset answers to, and evidence with it
    relation VARCHAR(32) NOT NULL DEFAULT '',
    evidence VARCHAR(32) NOT NULL DEFAULT '',
    kind VARCHAR(16) NOT NULL,
    value VARCHAR(512) NOT NULL,
    -- scope is the place the value means something in, empty when that is everywhere
    scope VARCHAR(200) NOT NULL DEFAULT '',
    -- unplaced is set on a pointer whose value means something in one place only and whose source did not say in which
    unplaced BOOLEAN NOT NULL DEFAULT FALSE,
    -- standing is 1 for a run this server executed with a core plugin, 2 for one sent to it and 3 for a community plugin's
    standing SMALLINT NOT NULL,
    -- shared is set where one run found two things under the MRN of the asset, so that none of them is linked
    shared BOOLEAN NOT NULL DEFAULT FALSE,
    CONSTRAINT asset_identifiers_once UNIQUE (asset_id, writer, relation, kind, scope, value),
    CONSTRAINT asset_identifiers_writer FOREIGN KEY (asset_id, writer) REFERENCES asset_contributions (asset_id, writer) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_asset_identifiers_value ON asset_identifiers (value, kind, id);
CREATE INDEX IF NOT EXISTS idx_asset_identifiers_writer ON asset_identifiers (writer);
CREATE INDEX IF NOT EXISTS idx_asset_identifiers_scope ON asset_identifiers (scope, writer, standing) WHERE relation = '' AND scope <> '';

-- A pointer and the one answer to it. A link goes with either.
CREATE TABLE IF NOT EXISTS asset_links (
    pointer_id BIGINT PRIMARY KEY REFERENCES asset_identifiers (id) ON DELETE CASCADE,
    answer_id BIGINT NOT NULL REFERENCES asset_identifiers (id) ON DELETE CASCADE,
    made_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_asset_links_answer ON asset_links (answer_id, pointer_id);

-- Where a source runs: what its last run reached it at, the scope that shows and the one somebody said.
CREATE TABLE IF NOT EXISTS source_places (
    writer TEXT PRIMARY KEY,
    reached_at TEXT[] NOT NULL DEFAULT '{}',
    found_scope VARCHAR(200) NOT NULL DEFAULT '',
    -- found_standing is the standing of whoever answers there, or 0
    found_standing SMALLINT NOT NULL DEFAULT 0,
    said_scope VARCHAR(200) NOT NULL DEFAULT '',
    -- said_over is the found scope that whoever said it saw and knew to be wrong
    said_over VARCHAR(200) NOT NULL DEFAULT '',
    said_by TEXT NOT NULL DEFAULT '',
    said_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_source_places_reached ON source_places USING gin (reached_at);

-- Identifiers that came, went or moved to another asset since links were last made, and what other writers say of the same assets, which may now be two things.
CREATE TABLE IF NOT EXISTS asset_identifier_changes (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind VARCHAR(16) NOT NULL,
    value VARCHAR(512) NOT NULL,
    -- after_pointer is the last pointer at the identifier that was joined, or 0 where all are to be
    after_pointer BIGINT NOT NULL DEFAULT 0,
    not_before TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE OR REPLACE FUNCTION marmot_note_identifiers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO asset_identifier_changes (kind, value)
    SELECT kind, value FROM changed
    UNION
    SELECT i.kind, i.value FROM (SELECT DISTINCT asset_id, writer, relation FROM changed) c JOIN asset_identifiers i ON i.asset_id = c.asset_id AND i.relation = c.relation
        WHERE i.writer <> c.writer OR EXISTS (SELECT 1 FROM asset_identifiers o WHERE o.asset_id = i.asset_id AND o.relation = i.relation AND o.writer <> i.writer);
    RETURN NULL;
END
$$;

DROP TRIGGER IF EXISTS asset_identifiers_added ON asset_identifiers;
CREATE TRIGGER asset_identifiers_added AFTER INSERT ON asset_identifiers REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION marmot_note_identifiers();
DROP TRIGGER IF EXISTS asset_identifiers_moved ON asset_identifiers;
CREATE TRIGGER asset_identifiers_moved AFTER UPDATE ON asset_identifiers REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION marmot_note_identifiers();
DROP TRIGGER IF EXISTS asset_identifiers_gone ON asset_identifiers;
CREATE TRIGGER asset_identifiers_gone AFTER DELETE ON asset_identifiers REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION marmot_note_identifiers();

-- A deleted pipeline may leave its assets, but nobody looks any more whether they still answer.
CREATE OR REPLACE FUNCTION marmot_forget_schedule_identifiers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM asset_identifiers WHERE right(writer, 46) = '#schedule:' || OLD.id::text;
    DELETE FROM source_places WHERE right(writer, 46) = '#schedule:' || OLD.id::text;
    RETURN NULL;
END
$$;
DROP TRIGGER IF EXISTS ingestion_schedules_forget_identifiers ON ingestion_schedules;
CREATE TRIGGER ingestion_schedules_forget_identifiers AFTER DELETE ON ingestion_schedules FOR EACH ROW EXECUTE FUNCTION marmot_forget_schedule_identifiers();

---- create above / drop below ----

DROP TRIGGER IF EXISTS ingestion_schedules_forget_identifiers ON ingestion_schedules;
DROP TABLE IF EXISTS asset_links;
DROP TABLE IF EXISTS asset_identifiers;
DROP TABLE IF EXISTS source_places;
DROP TABLE IF EXISTS asset_identifier_changes;
DROP FUNCTION IF EXISTS marmot_note_identifiers();
DROP FUNCTION IF EXISTS marmot_forget_schedule_identifiers();
