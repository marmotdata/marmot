-- A documentation page is shown on the asset whose stored MRN it carries, below a parent of the same asset. Pages were also kept under an asset's id or an earlier form of its MRN, or below another asset's page, and then no page of Marmot showed them. Each goes to its own asset here. None is deleted, merged or renamed.

-- An entry with more text than a search index takes, as one can have once its pages are back, keeps the search text it had, so that it and its pages can still be edited. A new one is found by its name.
CREATE OR REPLACE FUNCTION knowledge_entries_derive() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.state_rank := knowledge_state_rank(NEW.status);
    BEGIN
        NEW.search_text := knowledge_search_text(NEW.asset_id, NEW.fields);
    EXCEPTION WHEN program_limit_exceeded THEN
        NEW.search_text := COALESCE(NEW.search_text, (SELECT setweight(to_tsvector('simple', COALESCE(name, '')), 'A') FROM assets WHERE id = NEW.asset_id));
    END;
    RETURN NEW;
END;
$$;

-- Moving a page is not an edit of it, so the date it shows stays.
ALTER TABLE doc_pages DISABLE TRIGGER doc_pages_updated_at;

DO $$
DECLARE
    fuller text[];
    moved int;
    freed int;
    circled int;
    unowned int;
BEGIN
    -- A position can be the highest there is, which nothing can follow. The pages of an asset or product with one near it are numbered afresh, in the order they had.
    UPDATE doc_pages p SET position = n.place
    FROM (SELECT id, row_number() OVER own - 1 AS place, max(position) OVER (PARTITION BY entity_type, entity_id) AS top FROM doc_pages
        WINDOW own AS (PARTITION BY entity_type, entity_id ORDER BY position, id)) n
    WHERE p.id = n.id AND n.top > 2000000000
        AND (EXISTS (SELECT 1 FROM assets WHERE p.entity_type = 'asset' AND mrn = p.entity_id)
          OR EXISTS (SELECT 1 FROM data_products d WHERE p.entity_type = 'data_product' AND d.id::text = p.entity_id));

    -- They go after the pages the asset has already, in the order they had.
    WITH home AS (
        SELECT p.id, a.mrn, row_number() OVER (PARTITION BY a.mrn ORDER BY p.position, p.id)
            + (SELECT COALESCE(max(q.position)::bigint, -1) FROM doc_pages q WHERE q.entity_type = 'asset' AND q.entity_id = a.mrn) AS place
        FROM doc_pages p
        JOIN LATERAL (
            SELECT mrn FROM assets
            WHERE mrn IS NOT NULL AND (id IN (p.entity_id, lower(p.entity_id)) OR mrn = marmot_resolve_asset_mrn(p.entity_id))
            ORDER BY id = p.entity_id DESC LIMIT 1) a ON true
        WHERE p.entity_type = 'asset' AND NOT EXISTS (SELECT 1 FROM assets WHERE mrn = p.entity_id)),
    gone_home AS (
        UPDATE doc_pages p SET entity_id = home.mrn, position = home.place
        FROM home WHERE p.id = home.id RETURNING home.mrn)
    SELECT count(*), array_agg(DISTINCT mrn) INTO moved, fuller FROM gone_home;

    -- A knowledge entry is searched by its pages too, so one that gained some reads them again.
    UPDATE knowledge_entries k SET updated_at = k.updated_at FROM assets a WHERE a.id = k.asset_id AND a.mrn = ANY(fuller);

    WITH home AS (
        SELECT p.id, d.id::text AS product, row_number() OVER (PARTITION BY d.id ORDER BY p.position, p.id)
            + (SELECT COALESCE(max(q.position)::bigint, -1) FROM doc_pages q WHERE q.entity_type = 'data_product' AND q.entity_id = d.id::text) AS place
        FROM doc_pages p JOIN data_products d ON d.id::text = lower(p.entity_id)
        WHERE p.entity_type = 'data_product' AND p.entity_id <> lower(p.entity_id))
    UPDATE doc_pages p SET entity_id = home.product, position = home.place FROM home WHERE p.id = home.id;
    GET DIAGNOSTICS circled = ROW_COUNT;
    moved := moved + circled;

    -- A page of an asset or product below a page of another one comes to the top level of its own.
    WITH astray AS (
        SELECT p.id, row_number() OVER (PARTITION BY p.entity_type, p.entity_id ORDER BY p.position, p.id)
            + (SELECT COALESCE(max(q.position)::bigint, -1) FROM doc_pages q WHERE q.entity_type = p.entity_type AND q.entity_id = p.entity_id AND q.parent_id IS NULL) AS place
        FROM doc_pages p JOIN doc_pages up ON up.id = p.parent_id
        WHERE (up.entity_type, up.entity_id) IS DISTINCT FROM (p.entity_type, p.entity_id)
          AND (p.entity_type = 'asset' AND EXISTS (SELECT 1 FROM assets WHERE mrn = p.entity_id)
            OR p.entity_type = 'data_product' AND EXISTS (SELECT 1 FROM data_products d WHERE d.id::text = p.entity_id)))
    UPDATE doc_pages p SET parent_id = NULL, position = astray.place
    FROM astray WHERE p.id = astray.id;
    GET DIAGNOSTICS freed = ROW_COUNT;

    -- So does one page of each ring of pages that lie below one another, which nothing leads to.
    WITH RECURSIVE below AS (
        SELECT id AS page, parent_id AS above FROM doc_pages WHERE parent_id IS NOT NULL
        UNION SELECT b.page, p.parent_id FROM below b JOIN doc_pages p ON p.id = b.above WHERE p.parent_id IS NOT NULL),
    ring AS (SELECT page FROM below WHERE page = above)
    UPDATE doc_pages p SET parent_id = NULL
    FROM ring WHERE p.id = ring.page
        AND (EXISTS (SELECT 1 FROM assets WHERE p.entity_type = 'asset' AND mrn = p.entity_id)
          OR EXISTS (SELECT 1 FROM data_products d WHERE p.entity_type = 'data_product' AND d.id::text = p.entity_id))
        AND NOT EXISTS (SELECT 1 FROM below b JOIN ring r ON r.page = b.above WHERE b.page = ring.page AND b.above < ring.page);
    GET DIAGNOSTICS circled = ROW_COUNT;
    freed := freed + circled;

    SELECT count(*) INTO unowned FROM doc_pages p
    WHERE NOT EXISTS (SELECT 1 FROM assets WHERE p.entity_type = 'asset' AND mrn = p.entity_id)
      AND NOT EXISTS (SELECT 1 FROM data_products d WHERE p.entity_type = 'data_product' AND d.id::text = p.entity_id);

    IF moved + freed + unowned > 0 THEN
        RAISE INFO 'Documentation pages: % moved to the asset or data product they are about, % brought to the top level, % left where they are because what they are about does not exist', moved, freed, unowned;
    END IF;
    IF moved > 0 THEN
        RAISE INFO 'If you use Elasticsearch, choose Reindex search under Settings → System to find assets and data products by the pages that moved';
    END IF;
END
$$;

ALTER TABLE doc_pages ENABLE TRIGGER doc_pages_updated_at;

---- create above / drop below ----

-- The pages stay where they are: that is where every release shows them.
CREATE OR REPLACE FUNCTION knowledge_entries_derive() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.state_rank := knowledge_state_rank(NEW.status);
    NEW.search_text := knowledge_search_text(NEW.asset_id, NEW.fields);
    RETURN NEW;
END;
$$;
