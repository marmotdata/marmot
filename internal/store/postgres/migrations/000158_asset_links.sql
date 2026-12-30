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
CREATE INDEX IF NOT EXISTS idx_asset_identifiers_answers ON asset_identifiers (value, kind) WHERE relation = '';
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

-- Identifiers whose links are to be looked at again. One waits once, however often it changes meanwhile, and not at all once nothing has it.
CREATE TABLE IF NOT EXISTS asset_identifier_changes (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind VARCHAR(16) NOT NULL,
    value VARCHAR(512) NOT NULL,
    -- after_pointer is the last pointer at the identifier that was joined, or 0 where all are to be
    after_pointer BIGINT NOT NULL DEFAULT 0,
    not_before TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- wanted is set when its turn came while somebody still held it, so that nobody else holds it
    wanted BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_asset_identifier_changes_value ON asset_identifier_changes (value, kind);

-- The source in a writer. The name of a pipeline may hold a # or a slash, as may a zone.
CREATE OR REPLACE FUNCTION marmot_writer_source(writer TEXT) RETURNS TEXT LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT COALESCE(substring(writer FROM '^run:.*/([^/#]*)#(?:schedule|user|service_account):'), split_part(writer, '/', -1))
$$;

-- Neither this nor the trigger reads a whole table, even one so new that it still seems empty.
-- Has identifiers looked at again. Nobody waits for anybody here: one that waits already is held until this transaction ends, so that it isn't taken before what changed can be seen, and one that is being taken is noted anew.
CREATE OR REPLACE FUNCTION marmot_look_again(kinds TEXT[], vals TEXT[]) RETURNS VOID LANGUAGE sql SET enable_seqscan = off AS $$
    WITH named AS (SELECT DISTINCT kind, value FROM unnest(kinds, vals) n(kind, value)),
    waiting AS MATERIALIZED (
        SELECT q.kind, q.value FROM asset_identifier_changes q JOIN named n ON n.kind = q.kind AND n.value = q.value
        WHERE q.after_pointer = 0 AND NOT q.wanted AND q.not_before <= clock_timestamp() FOR KEY SHARE OF q SKIP LOCKED)
    INSERT INTO asset_identifier_changes (kind, value) SELECT kind, value FROM named EXCEPT SELECT kind, value FROM waiting
$$;

-- Notes what changed. What another pipeline says of the same asset and source is only noted where that makes the two mean one thing that were two, or two that were one: neither happens while its standing is the same and something stays that both say, or while both say something and nothing in common.
CREATE OR REPLACE FUNCTION marmot_note_identifiers() RETURNS trigger LANGUAGE plpgsql SET enable_seqscan = off AS $$
DECLARE
    kinds TEXT[];
    vals TEXT[];
BEGIN
    -- One pair of pipelines at a time, since a join of everything touched with everything there is planned by guesses that a table which just grew makes very wrong. The value is not looked up by its index, as very many may name the same one
    WITH touched AS MATERIALIZED (
        SELECT asset_id, writer, relation, kind, marmot_writer_source(writer) AS source, array_agg(id) AS ids, array_agg(value) AS vals, array_agg(scope) AS scopes, array_agg(unplaced) AS unplaceds, array_agg(standing) AS standings
        FROM changed GROUP BY asset_id, writer, relation, kind),
    turned AS (
        SELECT t.asset_id, t.writer, t.relation, t.kind, o.writer AS other
        FROM touched t
        CROSS JOIN LATERAL (
            SELECT DISTINCT i.writer FROM asset_identifiers i
            WHERE i.asset_id = t.asset_id AND i.relation = t.relation AND i.kind = t.kind AND i.writer <> t.writer AND marmot_writer_source(i.writer) = t.source) o
        CROSS JOIN LATERAL (
            SELECT TG_OP = 'UPDATE' OR min(w.standing) <> max(w.standing) OR NOT COALESCE(CASE WHEN bool_or(w.stays) THEN bool_or(w.stays AND s.surely) OR NOT bool_or(s.maybe) ELSE bool_or(s.surely) END, false) AS it
            FROM (
                SELECT i.value, i.scope, i.unplaced, i.standing, true AS stays FROM asset_identifiers i
                WHERE i.asset_id = t.asset_id AND i.writer = t.writer AND i.relation = t.relation AND i.kind = t.kind AND i.id <> ALL (t.ids)
                UNION ALL SELECT v.*, false FROM unnest(t.vals, t.scopes, t.unplaceds, t.standings) v) w
            CROSS JOIN LATERAL (
                SELECT count(*) > 0 AS maybe, bool_or(i.scope = w.scope AND NOT i.unplaced AND NOT w.unplaced) AS surely FROM asset_identifiers i
                WHERE i.asset_id = t.asset_id AND i.writer = o.writer AND i.relation = t.relation AND i.kind = t.kind AND i.value || '' = w.value) s) turns
        WHERE turns.it),
    named AS (
        SELECT kind, value FROM changed
        UNION
        SELECT i.kind, i.value FROM turned t JOIN asset_identifiers i ON i.asset_id = t.asset_id AND i.relation = t.relation AND i.kind = t.kind AND i.writer IN (t.writer, t.other))
    SELECT array_agg(n.kind), array_agg(n.value) INTO kinds, vals FROM named n
    WHERE EXISTS (SELECT 1 FROM asset_identifiers i WHERE i.kind = n.kind AND i.value = n.value) OR (n.kind = 'host' AND n.value IN (SELECT unnest(reached_at) FROM source_places));
    PERFORM marmot_look_again(kinds, vals);

    IF TG_OP = 'UPDATE' THEN
        SELECT array_agg(i.kind), array_agg(i.value) INTO kinds, vals
        FROM (SELECT DISTINCT asset_id, relation, kind FROM was) w JOIN asset_identifiers i ON i.asset_id = w.asset_id AND i.relation = w.relation AND i.kind = w.kind;
        PERFORM marmot_look_again(kinds, vals);
    ELSIF TG_OP = 'DELETE' THEN
        DELETE FROM asset_identifier_changes WHERE id IN (
            SELECT q.id FROM asset_identifier_changes q JOIN (SELECT DISTINCT kind, value FROM changed) c ON c.kind = q.kind AND c.value = q.value
            WHERE NOT EXISTS (SELECT 1 FROM asset_identifiers i WHERE i.kind = c.kind AND i.value = c.value) AND NOT (c.kind = 'host' AND c.value IN (SELECT unnest(reached_at) FROM source_places))
            FOR UPDATE OF q SKIP LOCKED);
    END IF;
    RETURN NULL;
END
$$;

DROP TRIGGER IF EXISTS asset_identifiers_added ON asset_identifiers;
CREATE TRIGGER asset_identifiers_added AFTER INSERT ON asset_identifiers REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION marmot_note_identifiers();
DROP TRIGGER IF EXISTS asset_identifiers_moved ON asset_identifiers;
CREATE TRIGGER asset_identifiers_moved AFTER UPDATE ON asset_identifiers REFERENCING OLD TABLE AS was NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION marmot_note_identifiers();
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
DROP FUNCTION IF EXISTS marmot_look_again(TEXT[], TEXT[]);
DROP FUNCTION IF EXISTS marmot_writer_source(TEXT);
