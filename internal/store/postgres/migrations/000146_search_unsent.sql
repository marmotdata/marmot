-- Saves use all three tables, so all are taken before anything changes. asset_partitions comes first and in the mode that dropping its column at the end needs, as asking for more of a table halfway is a deadlock with whoever reads it and waits for the others. A transaction left open makes this give up and be tried again, so that nobody waits long behind it.
SET LOCAL lock_timeout = '3s';
LOCK TABLE asset_partitions IN ACCESS EXCLUSIVE MODE;
LOCK TABLE search_index, search_words IN SHARE ROW EXCLUSIVE MODE;

-- What an external search index has not been told yet. Each change is listed with the change itself, so that neither an index that refuses writes nor a server that is killed loses one. Each is a row of its own, so that listing one never waits for another transaction, and the sender drops the repeats. Nothing is listed until a server that uses such an index writes search.external_index to instance_settings.
CREATE TABLE IF NOT EXISTS search_unsent (
    id        BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    type      TEXT NOT NULL,
    entity_id TEXT NOT NULL
);

-- The words of an entry are written anew when its text, tags, columns, comments or pages change, so this hears of new entries and of nearly every change.
CREATE OR REPLACE FUNCTION search_unsent_words() RETURNS TRIGGER AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM instance_settings WHERE key = 'search.external_index') THEN
        INSERT INTO search_unsent (type, entity_id) SELECT of_type, of_id FROM changed;
    END IF;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

-- What an index holds besides the words. This one goes row by row, as its condition then costs next to nothing where nothing changed: a pipeline that finds nothing new only moves an asset's updated_at.
CREATE OR REPLACE FUNCTION search_unsent_fields() RETURNS TRIGGER AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM instance_settings WHERE key = 'search.external_index') THEN
        INSERT INTO search_unsent (type, entity_id) VALUES (NEW.type, NEW.entity_id);
    END IF;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION search_unsent_gone() RETURNS TRIGGER AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM instance_settings WHERE key = 'search.external_index') THEN
        INSERT INTO search_unsent (type, entity_id) SELECT type, entity_id FROM changed;
    END IF;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION search_unsent_partitions() RETURNS TRIGGER AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM instance_settings WHERE key = 'search.external_index') THEN
        INSERT INTO search_unsent (type, entity_id) SELECT 'asset', asset_id FROM changed;
    END IF;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER search_unsent_words_insert AFTER INSERT ON search_words REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION search_unsent_words();
CREATE OR REPLACE TRIGGER search_unsent_words_update AFTER UPDATE ON search_words REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION search_unsent_words();
CREATE OR REPLACE TRIGGER search_unsent_fields AFTER UPDATE ON search_index FOR EACH ROW
    WHEN ((NEW.name, NEW.description, NEW.url_path, NEW.asset_type, NEW.primary_provider, NEW.providers, NEW.created_by, NEW.metadata) IS DISTINCT FROM (OLD.name, OLD.description, OLD.url_path, OLD.asset_type, OLD.primary_provider, OLD.providers, OLD.created_by, OLD.metadata)
        OR NEW.type <> 'asset' AND NEW.updated_at IS DISTINCT FROM OLD.updated_at)
    EXECUTE FUNCTION search_unsent_fields();
CREATE OR REPLACE TRIGGER search_unsent_gone AFTER DELETE ON search_index REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION search_unsent_gone();
CREATE OR REPLACE TRIGGER search_unsent_partitions_insert AFTER INSERT ON asset_partitions REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION search_unsent_partitions();
CREATE OR REPLACE TRIGGER search_unsent_partitions_update AFTER UPDATE ON asset_partitions REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION search_unsent_partitions();
CREATE OR REPLACE TRIGGER search_unsent_partitions_delete AFTER DELETE ON asset_partitions REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION search_unsent_partitions();

-- Partitions had a list of their own, which kept a row without tables for what is no partition any more.
CREATE OR REPLACE FUNCTION asset_partitions_refresh(changed TEXT[]) RETURNS void AS $$
    WITH RECURSIVE below(mrn, level) AS (
        SELECT DISTINCT unnest(changed), 0
        UNION
        SELECT e.target_mrn, b.level + 1
        FROM below b
        JOIN assets t ON t.mrn = b.mrn AND t.type = 'Table'
        JOIN lineage_edges e ON e.source_mrn = b.mrn AND e.type = 'CONTAINS'
        WHERE b.level < 10
    ), affected AS (
        SELECT DISTINCT a.id, a.mrn FROM below b JOIN assets a ON a.mrn = b.mrn
    ), up(id, mrn, level) AS (
        SELECT id, mrn, 0 FROM affected WHERE EXISTS (SELECT 1 FROM assets a WHERE a.id = affected.id AND a.type = 'Table')
        UNION
        SELECT u.id, t.mrn, u.level + 1
        FROM up u
        JOIN lineage_edges e ON e.target_mrn = u.mrn AND e.type = 'CONTAINS'
        JOIN assets t ON t.mrn = e.source_mrn AND t.type = 'Table' AND t.metadata ? 'partition_key'
        WHERE u.level < 10
    ), found AS (
        SELECT id, array_agg(table_id ORDER BY level, table_id) AS tables FROM (
            SELECT u.id, t.id::text AS table_id, min(u.level) AS level FROM up u JOIN assets t ON t.mrn = u.mrn WHERE u.level > 0 AND t.id <> u.id GROUP BY u.id, t.id
        ) each GROUP BY id
    ), placed AS (
        SELECT f.id, f.tables, NOT COALESCE(a.tags, '{}') <@ COALESCE(t.tags, '{}') OR NOT COALESCE(a.providers, '{}') <@ COALESCE(t.providers, '{}') OR EXISTS (
            SELECT 1 FROM asset_owners o WHERE o.asset_id = a.id AND NOT EXISTS (
                SELECT 1 FROM asset_owners x WHERE x.asset_id = t.id AND x.user_id IS NOT DISTINCT FROM o.user_id AND x.team_id IS NOT DISTINCT FROM o.team_id)) AS own
        FROM found f JOIN assets a ON a.id = f.id JOIN assets t ON t.id = f.tables[1]
    ), gone AS (
        DELETE FROM asset_partitions p USING affected a WHERE p.asset_id = a.id AND NOT EXISTS (SELECT 1 FROM found f WHERE f.id = a.id)
    )
    INSERT INTO asset_partitions (asset_id, tables, own) SELECT id, tables, own FROM placed
    ON CONFLICT (asset_id) DO UPDATE SET tables = EXCLUDED.tables, own = EXCLUDED.own WHERE (asset_partitions.tables, asset_partitions.own) IS DISTINCT FROM (EXCLUDED.tables, EXCLUDED.own)
$$ LANGUAGE sql;
DELETE FROM asset_partitions WHERE tables = '{}';
ALTER TABLE asset_partitions DROP COLUMN IF EXISTS sent;

---- create above / drop below ----

-- The previous release finds this mark and fills the index anew
INSERT INTO instance_settings (key, value) SELECT 'search.missed_change', to_jsonb(gen_random_uuid()::text) WHERE EXISTS (SELECT 1 FROM search_unsent)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;

ALTER TABLE asset_partitions ADD COLUMN IF NOT EXISTS sent BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX IF NOT EXISTS idx_asset_partitions_unsent ON asset_partitions (asset_id) WHERE NOT sent;
CREATE OR REPLACE FUNCTION asset_partitions_refresh(changed TEXT[]) RETURNS void AS $$
    WITH RECURSIVE below(mrn, level) AS (
        SELECT DISTINCT unnest(changed), 0
        UNION
        SELECT e.target_mrn, b.level + 1
        FROM below b
        JOIN assets t ON t.mrn = b.mrn AND t.type = 'Table'
        JOIN lineage_edges e ON e.source_mrn = b.mrn AND e.type = 'CONTAINS'
        WHERE b.level < 10
    ), affected AS (
        SELECT DISTINCT a.id, a.mrn FROM below b JOIN assets a ON a.mrn = b.mrn
    ), up(id, mrn, level) AS (
        SELECT id, mrn, 0 FROM affected WHERE EXISTS (SELECT 1 FROM assets a WHERE a.id = affected.id AND a.type = 'Table')
        UNION
        SELECT u.id, t.mrn, u.level + 1
        FROM up u
        JOIN lineage_edges e ON e.target_mrn = u.mrn AND e.type = 'CONTAINS'
        JOIN assets t ON t.mrn = e.source_mrn AND t.type = 'Table' AND t.metadata ? 'partition_key'
        WHERE u.level < 10
    ), found AS (
        SELECT id, array_agg(table_id ORDER BY level, table_id) AS tables FROM (
            SELECT u.id, t.id::text AS table_id, min(u.level) AS level FROM up u JOIN assets t ON t.mrn = u.mrn WHERE u.level > 0 AND t.id <> u.id GROUP BY u.id, t.id
        ) each GROUP BY id
    ), placed AS (
        SELECT f.id, f.tables, NOT COALESCE(a.tags, '{}') <@ COALESCE(t.tags, '{}') OR NOT COALESCE(a.providers, '{}') <@ COALESCE(t.providers, '{}') OR EXISTS (
            SELECT 1 FROM asset_owners o WHERE o.asset_id = a.id AND NOT EXISTS (
                SELECT 1 FROM asset_owners x WHERE x.asset_id = t.id AND x.user_id IS NOT DISTINCT FROM o.user_id AND x.team_id IS NOT DISTINCT FROM o.team_id)) AS own
        FROM found f JOIN assets a ON a.id = f.id JOIN assets t ON t.id = f.tables[1]
    ), gone AS (
        UPDATE asset_partitions p SET tables = '{}', own = FALSE, sent = FALSE FROM affected a WHERE p.asset_id = a.id AND p.tables <> '{}' AND NOT EXISTS (SELECT 1 FROM found f WHERE f.id = a.id)
    )
    INSERT INTO asset_partitions (asset_id, tables, own) SELECT id, tables, own FROM placed
    ON CONFLICT (asset_id) DO UPDATE SET tables = EXCLUDED.tables, own = EXCLUDED.own, sent = FALSE WHERE (asset_partitions.tables, asset_partitions.own) IS DISTINCT FROM (EXCLUDED.tables, EXCLUDED.own)
$$ LANGUAGE sql;

DROP TRIGGER IF EXISTS search_unsent_partitions_delete ON asset_partitions;
DROP TRIGGER IF EXISTS search_unsent_partitions_update ON asset_partitions;
DROP TRIGGER IF EXISTS search_unsent_partitions_insert ON asset_partitions;
DROP TRIGGER IF EXISTS search_unsent_gone ON search_index;
DROP TRIGGER IF EXISTS search_unsent_fields ON search_index;
DROP TRIGGER IF EXISTS search_unsent_words_update ON search_words;
DROP TRIGGER IF EXISTS search_unsent_words_insert ON search_words;
DROP FUNCTION IF EXISTS search_unsent_partitions();
DROP FUNCTION IF EXISTS search_unsent_gone();
DROP FUNCTION IF EXISTS search_unsent_fields();
DROP FUNCTION IF EXISTS search_unsent_words();
DROP TABLE IF EXISTS search_unsent;
DELETE FROM instance_settings WHERE key = 'search.external_index';
