-- Search also finds an asset by its columns, tags and documentation. Their words are kept beside search_index rather than in it: adding them to its rows would rewrite each with every index it has, and rank a column like a name. Triggers keep them, so a server of the previous release does too.
CREATE TABLE IF NOT EXISTS search_words (
    of_type TEXT     NOT NULL,
    of_id   TEXT     NOT NULL,
    words   tsvector NOT NULL,
    PRIMARY KEY (of_type, of_id),
    FOREIGN KEY (of_type, of_id) REFERENCES search_index (type, entity_id) ON DELETE CASCADE
);

-- A search looks at the first 1,000 rows a common word matches. Parallel workers would make those other rows each time, and pages of results would repeat some and miss others.
ALTER TABLE search_words SET (parallel_workers = 0);

-- The names of an asset's columns and fields, however its plugin stores them: a list of columns, a JSON Schema, an Avro record or one column to a key. A name in camel case or with dots is there as written and in its parts. In a wide table each name is also there as one word, joined by letters that no search has by chance, since Postgres keeps only 255 places of a word that many names share and could not tell feature_999 by them. What cannot be read is passed over, since a schema holds whatever a source sent.
CREATE OR REPLACE FUNCTION asset_column_words(schema JSONB) RETURNS TEXT
LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
DECLARE
    key   text;
    raw   text;
    doc   jsonb;
    found text[];
    names text[] := '{}';
    words text;
    parts text;
BEGIN
    IF schema IS NULL OR jsonb_typeof(schema) <> 'object' THEN
        RETURN '';
    END IF;
    FOR key, raw IN SELECT * FROM jsonb_each_text(schema) LOOP
        CONTINUE WHEN raw IS NULL OR key = 'indexes' OR length(raw) > 4000000;
        found := NULL;
        IF ltrim(raw) ~ '^[[{]' THEN
            BEGIN
                doc := raw::jsonb;
                IF jsonb_typeof(doc) = 'array' THEN
                    SELECT array_agg(COALESCE(c->>'column_name', c->>'name', c->>'field', c->>'column')) INTO found
                    FROM jsonb_array_elements(doc) c;
                END IF;
                IF raw LIKE '%"fields"%' OR raw LIKE '%"properties"%' THEN
                    SELECT found || array_agg(DISTINCT n #>> '{}') INTO found
                    FROM (
                        SELECT jsonb_path_query(doc, '$.**{0 to 60}.fields[*] ? (@.type() == "object").name ? (@.type() == "string")', silent => true) AS n
                        UNION ALL
                        SELECT jsonb_path_query(doc, '$.**{0 to 60}.properties ? (@.type() == "object").keyvalue().key', silent => true)
                    ) nested;
                ELSIF doc ? 'type' THEN
                    found := ARRAY[key];
                END IF;
            EXCEPTION WHEN OTHERS THEN
                CONTINUE;
            END;
        ELSIF length(raw) <= 200 AND raw !~ '[\n;]' THEN
            found := ARRAY[key];
        END IF;
        names := names || found;
    END LOOP;
    words := left(array_to_string(names, ' '), 200000);
    parts := regexp_replace(regexp_replace(words, '([[:lower:][:digit:]])([[:upper:]])', '\1 \2', 'g'), '[^[:alnum:]_]+', ' ', 'g');
    IF parts <> words THEN
        words := words || ' ' || parts;
    END IF;
    IF cardinality(names) > 100 THEN
        words := words || ' ' || left(COALESCE((SELECT string_agg(regexp_replace(regexp_replace(n, '^[^[:alnum:]]+|[^[:alnum:]]+$', '', 'g'), '[^[:alnum:]]+', 'qzq', 'g'), ' ') FROM unnest(names) n WHERE n ~ '[^[:alnum:]]'), ''), 200000);
    END IF;
    RETURN words;
END
$$;

-- Everything a search result can be found by, with its columns weighing least. NULL when it is not in the search index. Postgres holds no more than 1 MB of words for one row, and saving an asset must not fail for that: what comes after the limit, pages last, is left out.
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

-- The row of the search index is locked before the words are read, so that of two saves at once the later one reads what the earlier wrote, and nothing is kept for a row that has just been deleted.
CREATE OR REPLACE FUNCTION search_words_keep(for_type TEXT, for_id TEXT) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM 1 FROM search_index WHERE type = for_type AND entity_id = for_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    INSERT INTO search_words (of_type, of_id, words) VALUES (for_type, for_id, search_words_of(for_type, for_id))
    ON CONFLICT (of_type, of_id) DO UPDATE SET words = EXCLUDED.words;
END
$$;

CREATE OR REPLACE FUNCTION search_words_on_index() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM search_words_keep(NEW.type, NEW.entity_id);
    RETURN NULL;
END
$$;

CREATE OR REPLACE FUNCTION search_words_on_schema() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM search_words_keep('asset', NEW.id);
    RETURN NULL;
END
$$;

-- A page belongs to an asset by its MRN and to anything else by its id.
CREATE OR REPLACE FUNCTION search_words_on_page() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        PERFORM search_words_keep(OLD.entity_type, CASE WHEN OLD.entity_type = 'asset' THEN (SELECT id FROM assets WHERE mrn = OLD.entity_id) ELSE OLD.entity_id END);
    END IF;
    IF TG_OP = 'INSERT' OR TG_OP = 'UPDATE' AND (NEW.entity_type, NEW.entity_id) IS DISTINCT FROM (OLD.entity_type, OLD.entity_id) THEN
        PERFORM search_words_keep(NEW.entity_type, CASE WHEN NEW.entity_type = 'asset' THEN (SELECT id FROM assets WHERE mrn = NEW.entity_id) ELSE NEW.entity_id END);
    END IF;
    RETURN NULL;
END
$$;

CREATE TRIGGER search_words_insert AFTER INSERT ON search_index
    FOR EACH ROW EXECUTE FUNCTION search_words_on_index();
CREATE TRIGGER search_words_update AFTER UPDATE ON search_index
    FOR EACH ROW WHEN (OLD.search_text IS DISTINCT FROM NEW.search_text OR OLD.tags IS DISTINCT FROM NEW.tags OR OLD.mrn IS DISTINCT FROM NEW.mrn)
    EXECUTE FUNCTION search_words_on_index();
CREATE TRIGGER search_words_schema AFTER UPDATE OF schema ON assets
    FOR EACH ROW WHEN (OLD.schema IS DISTINCT FROM NEW.schema)
    EXECUTE FUNCTION search_words_on_schema();
CREATE TRIGGER search_words_page AFTER INSERT OR DELETE OR UPDATE OF title, content, entity_type, entity_id ON doc_pages
    FOR EACH ROW EXECUTE FUNCTION search_words_on_page();

---- create above / drop below ----

DROP TRIGGER IF EXISTS search_words_page ON doc_pages;
DROP TRIGGER IF EXISTS search_words_schema ON assets;
DROP TRIGGER IF EXISTS search_words_update ON search_index;
DROP TRIGGER IF EXISTS search_words_insert ON search_index;
DROP TABLE IF EXISTS search_words;
DROP FUNCTION IF EXISTS search_words_on_page();
DROP FUNCTION IF EXISTS search_words_on_schema();
DROP FUNCTION IF EXISTS search_words_on_index();
DROP FUNCTION IF EXISTS search_words_keep(TEXT, TEXT);
DROP FUNCTION IF EXISTS search_words_of(TEXT, TEXT);
DROP FUNCTION IF EXISTS asset_column_words(JSONB);
