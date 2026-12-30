-- Which tables a partition is in, the nearest first, so that a search that finds a partitioned table need not list its partitions as well. A partition is a table that a table with the metadata field partition_key contains.
CREATE TABLE IF NOT EXISTS asset_partitions (
    asset_id VARCHAR(255) PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
    tables   TEXT[] NOT NULL,
    -- Whether it has a tag, a provider or an owner that the table around it lacks. A search shows it beside its table then, or nobody would find it by them.
    own      BOOLEAN NOT NULL DEFAULT FALSE,
    -- Whether an external search index has been told. A row of a table that is no partition any more stays, without tables, so that the index hears of that too.
    sent     BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_asset_partitions_tables ON asset_partitions USING gin (tables);
CREATE INDEX IF NOT EXISTS idx_asset_partitions_unsent ON asset_partitions (asset_id) WHERE NOT sent;

-- Writes anew what tables the given assets, and everything contained in them, are partitions of. Ten levels are as deep as lineage looks.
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

CREATE OR REPLACE FUNCTION asset_partitions_edges() RETURNS TRIGGER AS $$
DECLARE
    changed TEXT[];
BEGIN
    IF TG_OP <> 'DELETE' THEN
        SELECT array_agg(DISTINCT n.target_mrn) INTO changed FROM new_edges n JOIN assets t ON t.mrn = n.source_mrn AND t.type = 'Table' WHERE n.type = 'CONTAINS';
    END IF;
    IF TG_OP <> 'INSERT' THEN
        SELECT COALESCE(changed, '{}') || array_agg(DISTINCT o.target_mrn) INTO changed FROM old_edges o JOIN assets a ON a.mrn = o.target_mrn JOIN asset_partitions p ON p.asset_id = a.id WHERE o.type = 'CONTAINS';
    END IF;
    IF cardinality(changed) > 0 THEN
        PERFORM asset_partitions_refresh(changed);
    END IF;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION asset_partitions_table() RETURNS TRIGGER AS $$
BEGIN
    PERFORM asset_partitions_refresh(ARRAY[NEW.mrn::text]);
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

-- A table's tags, providers and owners decide which of its partitions have others.
CREATE OR REPLACE FUNCTION asset_partitions_marks(changed_id TEXT) RETURNS void AS $$
    SELECT asset_partitions_refresh(ARRAY[a.mrn::text]) FROM assets a
    WHERE a.id = changed_id AND a.type = 'Table' AND (a.metadata ? 'partition_key' OR EXISTS (SELECT 1 FROM asset_partitions p WHERE p.asset_id = a.id))
$$ LANGUAGE sql;

CREATE OR REPLACE FUNCTION asset_partitions_tags() RETURNS TRIGGER AS $$
BEGIN
    PERFORM asset_partitions_marks(NEW.id);
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION asset_partitions_owners() RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        PERFORM asset_partitions_marks(OLD.asset_id);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        PERFORM asset_partitions_marks(NEW.asset_id);
    END IF;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER asset_partitions_tags AFTER UPDATE OF tags, providers ON assets
    FOR EACH ROW WHEN (NEW.type = 'Table' AND (OLD.tags, OLD.providers) IS DISTINCT FROM (NEW.tags, NEW.providers)) EXECUTE FUNCTION asset_partitions_tags();
CREATE OR REPLACE TRIGGER asset_partitions_owners AFTER INSERT OR UPDATE OR DELETE ON asset_owners
    FOR EACH ROW EXECUTE FUNCTION asset_partitions_owners();
CREATE OR REPLACE TRIGGER asset_partitions_edges_insert AFTER INSERT ON lineage_edges
    REFERENCING NEW TABLE AS new_edges FOR EACH STATEMENT EXECUTE FUNCTION asset_partitions_edges();
CREATE OR REPLACE TRIGGER asset_partitions_edges_update AFTER UPDATE ON lineage_edges
    REFERENCING OLD TABLE AS old_edges NEW TABLE AS new_edges FOR EACH STATEMENT EXECUTE FUNCTION asset_partitions_edges();
CREATE OR REPLACE TRIGGER asset_partitions_edges_delete AFTER DELETE ON lineage_edges
    REFERENCING OLD TABLE AS old_edges FOR EACH STATEMENT EXECUTE FUNCTION asset_partitions_edges();
CREATE OR REPLACE TRIGGER asset_partitions_table AFTER UPDATE OF type, metadata ON assets
    FOR EACH ROW WHEN (COALESCE(OLD.type = 'Table' AND OLD.metadata ? 'partition_key', false) <> COALESCE(NEW.type = 'Table' AND NEW.metadata ? 'partition_key', false) OR (OLD.type = 'Table') <> (NEW.type = 'Table'))
    EXECUTE FUNCTION asset_partitions_table();

SELECT asset_partitions_refresh(COALESCE((SELECT array_agg(mrn::text) FROM assets WHERE type = 'Table' AND metadata ? 'partition_key' AND mrn IS NOT NULL), '{}'));

---- create above / drop below ----

DROP TRIGGER IF EXISTS asset_partitions_owners ON asset_owners;
DROP TRIGGER IF EXISTS asset_partitions_tags ON assets;
DROP TRIGGER IF EXISTS asset_partitions_table ON assets;
DROP TRIGGER IF EXISTS asset_partitions_edges_delete ON lineage_edges;
DROP TRIGGER IF EXISTS asset_partitions_edges_update ON lineage_edges;
DROP TRIGGER IF EXISTS asset_partitions_edges_insert ON lineage_edges;
DROP FUNCTION IF EXISTS asset_partitions_owners();
DROP FUNCTION IF EXISTS asset_partitions_tags();
DROP FUNCTION IF EXISTS asset_partitions_marks(TEXT);
DROP FUNCTION IF EXISTS asset_partitions_table();
DROP FUNCTION IF EXISTS asset_partitions_edges();
DROP FUNCTION IF EXISTS asset_partitions_refresh(TEXT[]);
DROP TABLE IF EXISTS asset_partitions;
