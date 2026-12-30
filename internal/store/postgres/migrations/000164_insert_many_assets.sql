-- These functions run for each asset that is saved. A connection keeps their plans, and one made while the tables were small read all of a table for each asset of a large import, so that 20,000 took minutes. Making a new plan each time costs as much as the work itself and still goes by what Postgres last counted. So nothing is left to choose: whole tables are not read, and of the indexes of search_index only its key gives a range of entity_id in order. The range is of one, as Postgres takes no order into account for a value that is equal. Without jit, as a plan that has to sort all the same would seem dear enough for it.
CREATE OR REPLACE FUNCTION search_words_keep(for_type text, for_id text)
 RETURNS void
 LANGUAGE plpgsql
 SET enable_seqscan = off
 SET enable_sort = off
 SET jit = off
AS $function$
BEGIN
    PERFORM 1 FROM search_index WHERE type = for_type AND entity_id BETWEEN for_id AND for_id ORDER BY entity_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    INSERT INTO search_words (of_type, of_id, words) VALUES (for_type, for_id, search_words_of(for_type, for_id))
    ON CONFLICT (of_type, of_id) DO UPDATE SET words = EXCLUDED.words;
END
$function$;

CREATE OR REPLACE FUNCTION search_words_of(for_type text, for_id text)
 RETURNS tsvector
 LANGUAGE plpgsql
 STABLE
 SET enable_seqscan = off
 SET enable_sort = off
 SET jit = off
AS $function$
DECLARE
    result  record;
    page    tsvector;
    page_of text;
    held    record;
    names   tsvector;
    words   tsvector;
BEGIN
    SELECT search_text, tags, mrn, name INTO result FROM search_index WHERE type = for_type AND entity_id BETWEEN for_id AND for_id ORDER BY entity_id;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    words := result.search_text;
    IF for_type = 'asset' THEN
        words := setweight(to_tsvector('english', asset_path_words(result.mrn, result.name)), 'D') || words;
    END IF;
    words := words || setweight(to_tsvector('english', array_to_string(COALESCE(result.tags, '{}'), ' ')), 'B');
    IF for_type = 'asset' THEN
        SELECT asset_column_words(schema) AS columns, asset_comment(metadata) AS comment, asset_column_comments(schema) AS column_comments INTO held FROM assets WHERE id = for_id;
        words := words || setweight(to_tsvector('english', COALESCE((SELECT left(string_agg(description, ' '), 200000) FROM asset_field_annotations WHERE asset_id = for_id), '')), 'C');
        names := setweight(to_tsvector('english', COALESCE(held.columns, '')), 'D');
        words := words || names || names || setweight(to_tsvector('english', COALESCE(held.comment, '')), 'C');
    END IF;
    page_of := CASE WHEN for_type = 'asset' THEN result.mrn ELSE for_id END;
    FOR page IN SELECT search_text FROM doc_pages WHERE entity_type = for_type AND entity_id = page_of LOOP
        words := words || setweight(page, 'C');
    END LOOP;
    IF for_type = 'asset' THEN
        words := words || strip(to_tsvector('english', COALESCE(held.column_comments, '')));
    END IF;
    RETURN words;
EXCEPTION WHEN program_limit_exceeded THEN
    RETURN words;
END
$function$;

CREATE OR REPLACE FUNCTION document_words_keep(for_id text)
 RETURNS void
 LANGUAGE plpgsql
 SET enable_seqscan = off
 SET enable_sort = off
 SET jit = off
AS $function$
DECLARE
    result  record;
    doc     record;
    held    tsvector;
    writers text[] := '{}';
    all_open boolean := true;
BEGIN
    SELECT name, mrn, description INTO result FROM search_index WHERE type = 'asset' AND entity_id BETWEEN for_id AND for_id ORDER BY entity_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    held := setweight(to_tsvector('english', concat_ws(' ', result.name, translate(result.name, '/#._', '    '), left(result.description, 100000))), 'A');
    FOR doc IN SELECT left(d.content, 200000) AS content, document_plugin(d.source) AS plugin, (document_plugin(d.source) = '' OR COALESCE(d.open_as_of = d.updated_at, false)) AS open FROM documentation d WHERE d.mrn = result.mrn ORDER BY d.source LOOP
        writers := writers || doc.plugin;
        all_open := all_open AND doc.open;
        BEGIN
            held := held || to_tsvector('english', doc.content);
        EXCEPTION WHEN program_limit_exceeded THEN
            NULL;
        END;
    END LOOP;
    IF writers = '{}' THEN
        DELETE FROM document_words WHERE of_type = 'asset' AND of_id = for_id;
        RETURN;
    END IF;
    INSERT INTO document_words (of_type, of_id, words, plugins, open) VALUES ('asset', for_id, held, writers, all_open)
    ON CONFLICT (of_type, of_id) DO UPDATE SET words = EXCLUDED.words, plugins = EXCLUDED.plugins, open = EXCLUDED.open;
END
$function$;

CREATE OR REPLACE FUNCTION document_open_on_document()
 RETURNS trigger
 LANGUAGE plpgsql
 SET enable_seqscan = off
 SET enable_sort = off
 SET jit = off
AS $function$
DECLARE
    for_id text;
BEGIN
    SELECT id INTO for_id FROM assets WHERE mrn = NEW.mrn;
    SELECT entity_id INTO for_id FROM search_index WHERE type = 'asset' AND entity_id BETWEEN for_id AND for_id ORDER BY entity_id FOR NO KEY UPDATE;
    UPDATE document_words w SET open = now.open
    FROM (SELECT bool_and(document_plugin(d.source) = '' OR COALESCE(d.open_as_of = d.updated_at, false)) AS open
          FROM documentation d WHERE d.mrn = NEW.mrn) now
    WHERE w.of_type = 'asset' AND w.of_id = for_id AND w.open IS DISTINCT FROM now.open;
    RETURN NULL;
END
$function$;

CREATE OR REPLACE FUNCTION asset_partitions_marks(changed_id text)
 RETURNS void
 LANGUAGE sql
 SET enable_seqscan = off
 SET enable_sort = off
 SET jit = off
AS $function$
    SELECT asset_partitions_refresh(ARRAY[a.mrn::text]) FROM assets a
    WHERE a.id BETWEEN changed_id AND changed_id AND a.type = 'Table' AND (a.metadata ? 'partition_key' OR EXISTS (SELECT 1 FROM asset_partitions p WHERE p.asset_id = changed_id))
    ORDER BY a.id
$function$;

-- What these look for has one index, or several that begin alike
ALTER FUNCTION document_words_on_index() SET enable_seqscan = off;
ALTER FUNCTION document_words_on_document() SET enable_seqscan = off;
ALTER FUNCTION knowledge_assets_sync() SET enable_seqscan = off;
ALTER FUNCTION knowledge_unconfirmed_stays_stub() SET enable_seqscan = off;
ALTER FUNCTION marmot_resolve_asset_mrn(TEXT) SET enable_seqscan = off;

-- For the foreign keys to search_index Postgres before 19 makes a plan of its own, which on a new installation read every asset for each. The functions that write these tables hold the row of search_index, so only what goes with a deleted one is left to do.
SET LOCAL lock_timeout = '3s';
-- A save holds search_index before it writes to the other two, so they are taken in that order, or Postgres would stop the save or this
LOCK TABLE search_index, search_words, document_words IN ACCESS EXCLUSIVE MODE;
ALTER TABLE search_words DROP CONSTRAINT IF EXISTS search_words_of_type_of_id_fkey;
ALTER TABLE document_words DROP CONSTRAINT IF EXISTS document_words_of_type_of_id_fkey;

CREATE OR REPLACE FUNCTION search_name_words_on_delete()
 RETURNS trigger
 LANGUAGE plpgsql
 SET enable_hashjoin TO 'off'
 SET enable_mergejoin TO 'off'
 SET enable_seqscan TO 'off'
AS $function$
BEGIN
    -- OFFSET 0 has the words worked out first, so that each is looked up by the whole key
    DELETE FROM search_name_words s
    USING (SELECT w, search_name_trgms(o.name) AS n, o.type, o.entity_id FROM removed o, search_name_words_of(o.name) w OFFSET 0) gone
    WHERE s.word = gone.w AND s.trgms = gone.n AND s.of_type = gone.type AND s.of_id = gone.entity_id;
    DELETE FROM search_words s USING removed o WHERE s.of_type = o.type AND s.of_id = o.entity_id;
    DELETE FROM document_words s USING removed o WHERE s.of_type = o.type AND s.of_id = o.entity_id;
    RETURN NULL;
END
$function$;

-- Postgres expects many more words in a name than there are, and read every word there is for each new name
ALTER FUNCTION search_name_words_on_rename() SET enable_seqscan = off SET enable_hashjoin = off SET enable_mergejoin = off;

-- It compared each updated asset with each row of asset_tags and search_index, as deleting them did
CREATE OR REPLACE FUNCTION sync_asset_search_on_update()
 RETURNS trigger
 LANGUAGE plpgsql
 SET enable_seqscan = off
AS $function$
DECLARE
    changed TEXT[];
    stubs   TEXT[];
BEGIN
    SELECT array_agg(id) INTO changed FROM deleted;
    DELETE FROM asset_tags WHERE asset_id = ANY (changed);

    -- Insert new data
    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        asset_type, primary_provider, providers, tags, url_path, mrn,
        created_by, created_at, metadata
    )
    SELECT
        'asset', id, name, COALESCE(user_description, description),
        search_text, updated_at,
        type, providers[1], providers, tags,
        '/discover/' || COALESCE(SUBSTRING(mrn FROM '^mrn://asset/(.+)$'), LOWER(type) || '/unknown/' || id),
        mrn,
        created_by, created_at, metadata
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name, description = EXCLUDED.description,
        search_text = EXCLUDED.search_text, updated_at = EXCLUDED.updated_at,
        asset_type = EXCLUDED.asset_type, primary_provider = EXCLUDED.primary_provider,
        providers = EXCLUDED.providers, tags = EXCLUDED.tags, url_path = EXCLUDED.url_path,
        mrn = EXCLUDED.mrn,
        created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    INSERT INTO asset_tags (asset_id, tag)
    SELECT id, unnest(tags)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    ON CONFLICT DO NOTHING;

    -- Only what the update changed is counted, in one order, so that updates of different assets don't wait for each other's commit.
    INSERT INTO summary_counts (dimension, key, count)
    SELECT dimension, key, SUM(n)
    FROM (
        SELECT 'entity_type' AS dimension, 'asset' AS key, -1 AS n FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'entity_type', 'asset', 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), 1 FROM inserted WHERE is_stub = FALSE
    ) changes
    WHERE key IS NOT NULL
    GROUP BY dimension, key
    HAVING SUM(n) <> 0
    ORDER BY dimension, key
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    SELECT array_agg(id) INTO stubs FROM inserted WHERE is_stub = TRUE;
    IF stubs IS NOT NULL THEN
        -- Planned anew each time, for the list it is given
        EXECUTE 'DELETE FROM search_index WHERE type = ''asset'' AND entity_id = ANY ($1)' USING stubs;
    END IF;

    RETURN NULL;
END;
$function$;

---- create above / drop below ----

CREATE OR REPLACE FUNCTION sync_asset_search_on_update()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    DELETE FROM asset_tags WHERE asset_id IN (SELECT id FROM deleted);

    -- Insert new data
    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        asset_type, primary_provider, providers, tags, url_path, mrn,
        created_by, created_at, metadata
    )
    SELECT
        'asset', id, name, COALESCE(user_description, description),
        search_text, updated_at,
        type, providers[1], providers, tags,
        '/discover/' || COALESCE(SUBSTRING(mrn FROM '^mrn://asset/(.+)$'), LOWER(type) || '/unknown/' || id),
        mrn,
        created_by, created_at, metadata
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name, description = EXCLUDED.description,
        search_text = EXCLUDED.search_text, updated_at = EXCLUDED.updated_at,
        asset_type = EXCLUDED.asset_type, primary_provider = EXCLUDED.primary_provider,
        providers = EXCLUDED.providers, tags = EXCLUDED.tags, url_path = EXCLUDED.url_path,
        mrn = EXCLUDED.mrn,
        created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    INSERT INTO asset_tags (asset_id, tag)
    SELECT id, unnest(tags)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    ON CONFLICT DO NOTHING;

    -- Only what the update changed is counted, in one order, so that updates of different assets don't wait for each other's commit.
    INSERT INTO summary_counts (dimension, key, count)
    SELECT dimension, key, SUM(n)
    FROM (
        SELECT 'entity_type' AS dimension, 'asset' AS key, -1 AS n FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'entity_type', 'asset', 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), 1 FROM inserted WHERE is_stub = FALSE
    ) changes
    WHERE key IS NOT NULL
    GROUP BY dimension, key
    HAVING SUM(n) <> 0
    ORDER BY dimension, key
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    DELETE FROM search_index
    WHERE type = 'asset' AND entity_id IN (SELECT id FROM inserted WHERE is_stub = TRUE);

    RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION search_name_words_on_delete()
 RETURNS trigger
 LANGUAGE plpgsql
 SET enable_hashjoin TO 'off'
 SET enable_mergejoin TO 'off'
 SET enable_seqscan TO 'off'
AS $function$
BEGIN
    -- OFFSET 0 has the words worked out first, so that each is looked up by the whole key
    DELETE FROM search_name_words s
    USING (SELECT w, search_name_trgms(o.name) AS n, o.type, o.entity_id FROM removed o, search_name_words_of(o.name) w OFFSET 0) gone
    WHERE s.word = gone.w AND s.trgms = gone.n AND s.of_type = gone.type AND s.of_id = gone.entity_id;
    RETURN NULL;
END
$function$;

SET LOCAL lock_timeout = '3s';
LOCK TABLE search_index, search_words, document_words IN SHARE ROW EXCLUSIVE MODE;
DELETE FROM search_words WHERE NOT EXISTS (SELECT 1 FROM search_index WHERE type = of_type AND entity_id = of_id);
ALTER TABLE search_words ADD FOREIGN KEY (of_type, of_id) REFERENCES search_index (type, entity_id) ON DELETE CASCADE;
DELETE FROM document_words WHERE NOT EXISTS (SELECT 1 FROM search_index WHERE type = of_type AND entity_id = of_id);
ALTER TABLE document_words ADD FOREIGN KEY (of_type, of_id) REFERENCES search_index (type, entity_id) ON DELETE CASCADE;

ALTER FUNCTION search_name_words_on_rename() RESET enable_seqscan RESET enable_hashjoin RESET enable_mergejoin;
ALTER FUNCTION marmot_resolve_asset_mrn(TEXT) RESET enable_seqscan;
ALTER FUNCTION knowledge_unconfirmed_stays_stub() RESET enable_seqscan;
ALTER FUNCTION knowledge_assets_sync() RESET enable_seqscan;
ALTER FUNCTION document_words_on_document() RESET enable_seqscan;
ALTER FUNCTION document_words_on_index() RESET enable_seqscan;

CREATE OR REPLACE FUNCTION asset_partitions_marks(changed_id text)
 RETURNS void
 LANGUAGE sql
AS $function$
    SELECT asset_partitions_refresh(ARRAY[a.mrn::text]) FROM assets a
    WHERE a.id = changed_id AND a.type = 'Table' AND (a.metadata ? 'partition_key' OR EXISTS (SELECT 1 FROM asset_partitions p WHERE p.asset_id = a.id))
$function$;

CREATE OR REPLACE FUNCTION document_open_on_document()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
DECLARE
    for_id text;
BEGIN
    SELECT entity_id INTO for_id FROM search_index WHERE type = 'asset' AND entity_id = (SELECT id FROM assets WHERE mrn = NEW.mrn) FOR NO KEY UPDATE;
    UPDATE document_words w SET open = now.open
    FROM (SELECT bool_and(document_plugin(d.source) = '' OR COALESCE(d.open_as_of = d.updated_at, false)) AS open
          FROM documentation d WHERE d.mrn = NEW.mrn) now
    WHERE w.of_type = 'asset' AND w.of_id = for_id AND w.open IS DISTINCT FROM now.open;
    RETURN NULL;
END
$function$;

CREATE OR REPLACE FUNCTION document_words_keep(for_id text)
 RETURNS void
 LANGUAGE plpgsql
AS $function$
DECLARE
    result  record;
    doc     record;
    held    tsvector;
    writers text[] := '{}';
    all_open boolean := true;
BEGIN
    SELECT name, mrn, description INTO result FROM search_index WHERE type = 'asset' AND entity_id = for_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    held := setweight(to_tsvector('english', concat_ws(' ', result.name, translate(result.name, '/#._', '    '), left(result.description, 100000))), 'A');
    FOR doc IN SELECT left(d.content, 200000) AS content, document_plugin(d.source) AS plugin, (document_plugin(d.source) = '' OR COALESCE(d.open_as_of = d.updated_at, false)) AS open FROM documentation d WHERE d.mrn = result.mrn ORDER BY d.source LOOP
        writers := writers || doc.plugin;
        all_open := all_open AND doc.open;
        BEGIN
            held := held || to_tsvector('english', doc.content);
        EXCEPTION WHEN program_limit_exceeded THEN
            NULL;
        END;
    END LOOP;
    IF writers = '{}' THEN
        DELETE FROM document_words WHERE of_type = 'asset' AND of_id = for_id;
        RETURN;
    END IF;
    INSERT INTO document_words (of_type, of_id, words, plugins, open) VALUES ('asset', for_id, held, writers, all_open)
    ON CONFLICT (of_type, of_id) DO UPDATE SET words = EXCLUDED.words, plugins = EXCLUDED.plugins, open = EXCLUDED.open;
END
$function$;

CREATE OR REPLACE FUNCTION search_words_of(for_type text, for_id text)
 RETURNS tsvector
 LANGUAGE plpgsql
 STABLE
AS $function$
DECLARE
    result  record;
    page    tsvector;
    page_of text;
    held    record;
    names   tsvector;
    words   tsvector;
BEGIN
    SELECT search_text, tags, mrn, name INTO result FROM search_index WHERE type = for_type AND entity_id = for_id;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    words := result.search_text;
    IF for_type = 'asset' THEN
        words := setweight(to_tsvector('english', asset_path_words(result.mrn, result.name)), 'D') || words;
    END IF;
    words := words || setweight(to_tsvector('english', array_to_string(COALESCE(result.tags, '{}'), ' ')), 'B');
    IF for_type = 'asset' THEN
        SELECT asset_column_words(schema) AS columns, asset_comment(metadata) AS comment, asset_column_comments(schema) AS column_comments INTO held FROM assets WHERE id = for_id;
        words := words || setweight(to_tsvector('english', COALESCE((SELECT left(string_agg(description, ' '), 200000) FROM asset_field_annotations WHERE asset_id = for_id), '')), 'C');
        names := setweight(to_tsvector('english', COALESCE(held.columns, '')), 'D');
        words := words || names || names || setweight(to_tsvector('english', COALESCE(held.comment, '')), 'C');
    END IF;
    page_of := CASE WHEN for_type = 'asset' THEN result.mrn ELSE for_id END;
    FOR page IN SELECT search_text FROM doc_pages WHERE entity_type = for_type AND entity_id = page_of LOOP
        words := words || setweight(page, 'C');
    END LOOP;
    IF for_type = 'asset' THEN
        words := words || strip(to_tsvector('english', COALESCE(held.column_comments, '')));
    END IF;
    RETURN words;
EXCEPTION WHEN program_limit_exceeded THEN
    RETURN words;
END
$function$;

CREATE OR REPLACE FUNCTION search_words_keep(for_type text, for_id text)
 RETURNS void
 LANGUAGE plpgsql
AS $function$
BEGIN
    PERFORM 1 FROM search_index WHERE type = for_type AND entity_id = for_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    INSERT INTO search_words (of_type, of_id, words) VALUES (for_type, for_id, search_words_of(for_type, for_id))
    ON CONFLICT (of_type, of_id) DO UPDATE SET words = EXCLUDED.words;
END
$function$;
