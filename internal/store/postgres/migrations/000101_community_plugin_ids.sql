-- Community plugins have IDs of the form <owner>/<name>: contributions get a role for them, the two columns that hold a plugin ID in 100 characters are widened and a glossary term's MRN keeps the two parts of such a source apart.

-- A wider check only admits a new value, so a release that never writes it is unaffected.
ALTER TABLE asset_contributions DROP CONSTRAINT IF EXISTS asset_contributions_role_check;
ALTER TABLE asset_contributions ADD CONSTRAINT asset_contributions_role_check CHECK (role IN ('manual', 'native', 'federated', 'community', 'reference'));

-- Widening a varchar rewrites no rows and every value the previous release writes still fits.
ALTER TABLE ingestion_schedules ALTER COLUMN plugin_id TYPE VARCHAR(255);
ALTER TABLE asset_terms ALTER COLUMN source TYPE VARCHAR(255);

-- The source segment of a glossary term's MRN. A community plugin's <owner>/<name> keeps its two parts apart with a colon, which no plugin ID holds, where replacing the slash with a hyphen gave "a/b-c" and "a-b/c" the same MRNs.
CREATE OR REPLACE FUNCTION marmot_glossary_source_segment(source text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN source ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?/[a-z0-9][a-z0-9-]*$' THEN replace(source, '/', ':')
        ELSE marmot_mrn_sanitize_segment(source)
    END
$$;

CREATE OR REPLACE FUNCTION marmot_refresh_glossary_mrns(root uuid) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    t record;
    base text;
    candidate text;
    n int;
    new_mrn text;
BEGIN
    -- Slugs top-down so a child's siblings are settled before it is.
    FOR t IN
        WITH RECURSIVE sub AS (
            SELECT id, parent_term_id, 0 AS depth FROM glossary_terms WHERE id = root
            UNION ALL
            SELECT g.id, g.parent_term_id, s.depth + 1 FROM glossary_terms g JOIN sub s ON g.parent_term_id = s.id WHERE s.depth < 100
        )
        SELECT g.id, g.name, g.source, g.parent_term_id, g.deleted_at, g.created_at FROM sub JOIN glossary_terms g ON g.id = sub.id
        ORDER BY sub.depth, g.created_at, g.id
    LOOP
        base := marmot_mrn_sanitize(t.name);
        IF base = '' THEN base := 'term'; END IF;
        candidate := base;
        n := 2;
        WHILE t.deleted_at IS NULL AND EXISTS (
            SELECT 1 FROM glossary_terms o
            WHERE o.id <> t.id AND o.deleted_at IS NULL AND o.source = t.source
              AND o.parent_term_id IS NOT DISTINCT FROM t.parent_term_id AND o.slug = candidate
              AND (o.created_at, o.id::text) < (t.created_at, t.id::text)
        ) LOOP
            candidate := base || '-' || n;
            n := n + 1;
        END LOOP;
        UPDATE glossary_terms SET slug = candidate WHERE id = t.id AND slug IS DISTINCT FROM candidate;
    END LOOP;

    FOR t IN
        WITH RECURSIVE sub AS (
            SELECT id FROM glossary_terms WHERE id = root
            UNION ALL
            SELECT g.id FROM glossary_terms g JOIN sub s ON g.parent_term_id = s.id
        ),
        paths AS (
            SELECT g.id, ARRAY[g.slug] AS path, g.parent_term_id AS next, 0 AS depth
            FROM glossary_terms g WHERE g.id IN (SELECT id FROM sub)
            UNION ALL
            SELECT p.id, ARRAY[a.slug] || p.path, a.parent_term_id, p.depth + 1
            FROM paths p JOIN glossary_terms a ON a.id = p.next WHERE p.depth < 100
        )
        SELECT p.id, p.path, g.source, g.mrn AS old_mrn FROM paths p JOIN glossary_terms g ON g.id = p.id WHERE p.next IS NULL
    LOOP
        new_mrn := 'mrn://glossary-term/' || marmot_glossary_source_segment(t.source) || '/' || marmot_mrn_join_path(t.path);
        IF t.old_mrn IS DISTINCT FROM new_mrn THEN
            UPDATE glossary_terms SET mrn = new_mrn WHERE id = t.id;
            IF t.old_mrn IS NOT NULL THEN
                INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES (t.old_mrn, 'glossary-term', t.id::text, 'renamed')
                ON CONFLICT (alias) DO UPDATE SET entity_id = EXCLUDED.entity_id, kind = EXCLUDED.kind, reason = EXCLUDED.reason, created_at = NOW();
            END IF;
        END IF;
    END LOOP;
END
$$;

DO $$
DECLARE
    r record;
BEGIN
    FOR r IN SELECT id FROM glossary_terms WHERE source LIKE '%/%' AND parent_term_id IS NULL ORDER BY created_at, id LOOP
        PERFORM marmot_refresh_glossary_mrns(r.id);
    END LOOP;
END
$$;

---- create above / drop below ----

CREATE OR REPLACE FUNCTION marmot_refresh_glossary_mrns(root uuid) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    t record;
    base text;
    candidate text;
    n int;
    new_mrn text;
BEGIN
    -- Slugs top-down so a child's siblings are settled before it is.
    FOR t IN
        WITH RECURSIVE sub AS (
            SELECT id, parent_term_id, 0 AS depth FROM glossary_terms WHERE id = root
            UNION ALL
            SELECT g.id, g.parent_term_id, s.depth + 1 FROM glossary_terms g JOIN sub s ON g.parent_term_id = s.id WHERE s.depth < 100
        )
        SELECT g.id, g.name, g.source, g.parent_term_id, g.deleted_at, g.created_at FROM sub JOIN glossary_terms g ON g.id = sub.id
        ORDER BY sub.depth, g.created_at, g.id
    LOOP
        base := marmot_mrn_sanitize(t.name);
        IF base = '' THEN base := 'term'; END IF;
        candidate := base;
        n := 2;
        WHILE t.deleted_at IS NULL AND EXISTS (
            SELECT 1 FROM glossary_terms o
            WHERE o.id <> t.id AND o.deleted_at IS NULL AND o.source = t.source
              AND o.parent_term_id IS NOT DISTINCT FROM t.parent_term_id AND o.slug = candidate
              AND (o.created_at, o.id::text) < (t.created_at, t.id::text)
        ) LOOP
            candidate := base || '-' || n;
            n := n + 1;
        END LOOP;
        UPDATE glossary_terms SET slug = candidate WHERE id = t.id AND slug IS DISTINCT FROM candidate;
    END LOOP;

    FOR t IN
        WITH RECURSIVE sub AS (
            SELECT id FROM glossary_terms WHERE id = root
            UNION ALL
            SELECT g.id FROM glossary_terms g JOIN sub s ON g.parent_term_id = s.id
        ),
        paths AS (
            SELECT g.id, ARRAY[g.slug] AS path, g.parent_term_id AS next, 0 AS depth
            FROM glossary_terms g WHERE g.id IN (SELECT id FROM sub)
            UNION ALL
            SELECT p.id, ARRAY[a.slug] || p.path, a.parent_term_id, p.depth + 1
            FROM paths p JOIN glossary_terms a ON a.id = p.next WHERE p.depth < 100
        )
        SELECT p.id, p.path, g.source, g.mrn AS old_mrn FROM paths p JOIN glossary_terms g ON g.id = p.id WHERE p.next IS NULL
    LOOP
        new_mrn := 'mrn://glossary-term/' || marmot_mrn_sanitize_segment(t.source) || '/' || marmot_mrn_join_path(t.path);
        IF t.old_mrn IS DISTINCT FROM new_mrn THEN
            UPDATE glossary_terms SET mrn = new_mrn WHERE id = t.id;
            IF t.old_mrn IS NOT NULL THEN
                INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES (t.old_mrn, 'glossary-term', t.id::text, 'renamed')
                ON CONFLICT (alias) DO UPDATE SET entity_id = EXCLUDED.entity_id, kind = EXCLUDED.kind, reason = EXCLUDED.reason, created_at = NOW();
            END IF;
        END IF;
    END LOOP;
END
$$;

DROP FUNCTION IF EXISTS marmot_glossary_source_segment(text);

ALTER TABLE asset_terms ALTER COLUMN source TYPE VARCHAR(100);
ALTER TABLE ingestion_schedules ALTER COLUMN plugin_id TYPE VARCHAR(100);

DELETE FROM asset_contributions WHERE role = 'community';
ALTER TABLE asset_contributions DROP CONSTRAINT IF EXISTS asset_contributions_role_check;
ALTER TABLE asset_contributions ADD CONSTRAINT asset_contributions_role_check CHECK (role IN ('manual', 'native', 'federated', 'reference'));
