-- Search also finds an asset by what its source wrote about it, the comment of a table and of its columns, such as "Invoices, one row each" on inv_hdr, and by what people wrote about its columns. The functions and triggers of search_words read them, so a server of the previous release keeps them too.

-- What the source says of an asset as a whole. Plugins keep it in the metadata when the description says something else or is dbt's.
CREATE OR REPLACE FUNCTION asset_comment(metadata JSONB) RETURNS TEXT
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT COALESCE(left(string_agg(DISTINCT value #>> '{}', ' '), 100000), '')
    FROM jsonb_each(CASE jsonb_typeof(metadata) WHEN 'object' THEN metadata ELSE '{}' END)
    WHERE key IN ('comment', 'comments', 'description', 'catalog_comment') AND jsonb_typeof(value) = 'string'
$$;

-- What the source says of an asset's columns and fields, by the names that asset.Columns reads: in a list of columns, a JSON Schema or an Avro record, at any depth. A column named description holds an object there and not a text. What the BigQuery plugin writes for a type that JSON lacks is no comment.
CREATE OR REPLACE FUNCTION asset_column_comments(schema JSONB) RETURNS TEXT
LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
DECLARE
    key      text;
    raw      text;
    doc      jsonb;
    found    text;
    comments text := '';
BEGIN
    IF schema IS NULL OR jsonb_typeof(schema) <> 'object' THEN
        RETURN '';
    END IF;
    FOR key, raw IN SELECT * FROM jsonb_each_text(schema) LOOP
        CONTINUE WHEN raw IS NULL OR key = 'indexes' OR length(raw) > 4000000 OR ltrim(raw) !~ '^[[{]'
            OR NOT (raw LIKE '%"comment"%' OR raw LIKE '%"description"%' OR raw LIKE '%"doc"%' OR raw LIKE '%"remarks"%');
        BEGIN
            doc := raw::jsonb;
            IF jsonb_typeof(doc) = 'array' AND NOT (raw LIKE '%"fields"%' OR raw LIKE '%"properties"%') THEN
                -- The common case, several times faster than looking at every depth
                SELECT string_agg(concat_ws(' ', c->>'comment', c->>'description', c->>'doc', c->>'remarks'), ' ') INTO found
                FROM jsonb_array_elements(doc) c;
            ELSE
                SELECT string_agg(DISTINCT c #>> '{}', ' ') INTO found
                FROM jsonb_path_query(doc, '$.**{0 to 60} ? (@.type() == "object").keyvalue() ? (@.key == "comment" || @.key == "description" || @.key == "doc" || @.key == "remarks").value ? (@.type() == "string")', silent => true) c
                WHERE c #>> '{}' !~ '^(BigQuery type: .*|Numeric value as string to preserve precision|Geography in WKT format)?$';
            END IF;
        EXCEPTION WHEN OTHERS THEN
            CONTINUE;
        END;
        comments := left(concat_ws(' ', comments, found), 200000);
    END LOOP;
    RETURN comments;
END
$$;

-- As before, with the comments. A column's comment weighs least and counts once however often it repeats a word, so its positions are not kept: a table with a column named customer comes before one whose comments mention it ten times. They come last, so that what no longer fits is theirs.
CREATE OR REPLACE FUNCTION search_words_of(for_type TEXT, for_id TEXT) RETURNS tsvector
LANGUAGE plpgsql STABLE AS $$
DECLARE
    result  record;
    page    tsvector;
    page_of text;
    held    record;
    words   tsvector;
BEGIN
    SELECT search_text, tags, mrn INTO result FROM search_index WHERE type = for_type AND entity_id = for_id;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    words := result.search_text;
    words := words || setweight(to_tsvector('english', array_to_string(COALESCE(result.tags, '{}'), ' ')), 'B');
    IF for_type = 'asset' THEN
        SELECT asset_column_words(schema) AS columns, asset_comment(metadata) AS comment, asset_column_comments(schema) AS column_comments INTO held FROM assets WHERE id = for_id;
        words := words || setweight(to_tsvector('english', COALESCE((SELECT left(string_agg(description, ' '), 200000) FROM asset_field_annotations WHERE asset_id = for_id), '')), 'C');
        words := words || setweight(to_tsvector('english', COALESCE(held.columns, '')), 'D') || setweight(to_tsvector('english', COALESCE(held.comment, '')), 'C');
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
$$;

CREATE OR REPLACE TRIGGER search_words_schema AFTER UPDATE OF schema, metadata ON assets
    FOR EACH ROW WHEN (OLD.schema IS DISTINCT FROM NEW.schema OR asset_comment(OLD.metadata) IS DISTINCT FROM asset_comment(NEW.metadata))
    EXECUTE FUNCTION search_words_on_schema();

-- What people wrote about a column in Marmot
CREATE OR REPLACE FUNCTION search_words_on_annotation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM search_words_keep('asset', COALESCE(NEW.asset_id, OLD.asset_id));
    RETURN NULL;
END
$$;

CREATE OR REPLACE TRIGGER search_words_annotation AFTER INSERT OR DELETE OR UPDATE OF description ON asset_field_annotations
    FOR EACH ROW EXECUTE FUNCTION search_words_on_annotation();

---- create above / drop below ----

DROP TRIGGER IF EXISTS search_words_annotation ON asset_field_annotations;
DROP FUNCTION IF EXISTS search_words_on_annotation();
CREATE OR REPLACE TRIGGER search_words_schema AFTER UPDATE OF schema ON assets
    FOR EACH ROW WHEN (OLD.schema IS DISTINCT FROM NEW.schema)
    EXECUTE FUNCTION search_words_on_schema();

CREATE OR REPLACE FUNCTION search_words_of(for_type TEXT, for_id TEXT) RETURNS tsvector
LANGUAGE plpgsql STABLE AS $$
DECLARE
    result  record;
    page    tsvector;
    page_of text;
    words   tsvector;
BEGIN
    SELECT search_text, tags, mrn INTO result FROM search_index WHERE type = for_type AND entity_id = for_id;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    words := result.search_text;
    words := words || setweight(to_tsvector('english', array_to_string(COALESCE(result.tags, '{}'), ' ')), 'B');
    IF for_type = 'asset' THEN
        words := words || setweight(to_tsvector('english', COALESCE((SELECT asset_column_words(schema) FROM assets WHERE id = for_id), '')), 'D');
    END IF;
    page_of := CASE WHEN for_type = 'asset' THEN result.mrn ELSE for_id END;
    FOR page IN SELECT search_text FROM doc_pages WHERE entity_type = for_type AND entity_id = page_of LOOP
        words := words || setweight(page, 'C');
    END LOOP;
    RETURN words;
EXCEPTION WHEN program_limit_exceeded THEN
    RETURN words;
END
$$;

DROP FUNCTION IF EXISTS asset_column_comments(JSONB);
DROP FUNCTION IF EXISTS asset_comment(JSONB);
