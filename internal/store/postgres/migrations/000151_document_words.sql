-- Search also finds an asset by the text of the documents its source holds, such as a README or an issue, which stand in documentation. Their words are kept apart from search_words, so that a long page neither slows a search for a name nor weighs against one. Triggers keep them, so a server of the previous release does too. What is stored already is filled in by the server while it runs, as reading hundreds of thousands of pages would hold up its start.
-- Saves use these tables, so a transaction left open makes this give up and be tried again rather than have everybody wait behind it.
SET LOCAL lock_timeout = '3s';
LOCK TABLE search_index, documentation IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS document_words (
    of_type TEXT     NOT NULL DEFAULT 'asset',
    of_id   TEXT     NOT NULL,
    words   tsvector NOT NULL,
    -- The plugins that wrote the documents, by document_plugin
    plugins TEXT[]   NOT NULL,
    PRIMARY KEY (of_type, of_id),
    FOREIGN KEY (of_type, of_id) REFERENCES search_index (type, entity_id) ON DELETE CASCADE
);
-- As for search_words: every page of a common word's results must be cut from the same rows
ALTER TABLE document_words SET (parallel_workers = 0);
-- Without fastupdate, as Postgres takes a list of rows still to be sorted in for so dear that after a run it reads every document rather than the index
CREATE INDEX IF NOT EXISTS idx_document_words ON document_words USING gin (words) WITH (fastupdate = off);

-- The plugin in the source of a document, which for a run is run:<pipeline>/<plugin>|<type>, empty for one that somebody wrote through the API, which refuses such a source, and ? for a run whose plugin cannot be told. A community plugin stands there as <owner>:<name>, so it never reads as a core plugin. The name of a pipeline and the type can be any text, so a source with another | in it counts as one that cannot be told, or a pipeline's name could pass for a plugin.
CREATE OR REPLACE FUNCTION document_plugin(source TEXT) RETURNS TEXT
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$ SELECT CASE WHEN source LIKE 'run:%' THEN COALESCE(lower(substring(source FROM '^run:[^|]*/([^/|]+)\|[^|]*$')), '?') ELSE '' END $$;

-- The row of the search index is locked before the documents are read, so that of two saves at once the later one reads what the earlier wrote. The name and the description go in too, as a search often holds a word of the title and one of the text, and an issue has its title for a description. The name is there once more in its parts, as shop/checkout-api#412 is one word to Postgres. Postgres holds no more than 1 MB of words for one row, and saving a document must not fail for that: what no longer fits is left out.
CREATE OR REPLACE FUNCTION document_words_keep(for_id TEXT) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    result  record;
    doc     record;
    held    tsvector;
    writers text[] := '{}';
BEGIN
    SELECT name, mrn, description INTO result FROM search_index WHERE type = 'asset' AND entity_id = for_id FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    held := setweight(to_tsvector('english', concat_ws(' ', result.name, translate(result.name, '/#._', '    '), left(result.description, 100000))), 'A');
    FOR doc IN SELECT left(d.content, 200000) AS content, document_plugin(d.source) AS plugin FROM documentation d WHERE d.mrn = result.mrn ORDER BY d.source LOOP
        writers := writers || doc.plugin;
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
    INSERT INTO document_words (of_type, of_id, words, plugins) VALUES ('asset', for_id, held, writers)
    ON CONFLICT (of_type, of_id) DO UPDATE SET words = EXCLUDED.words, plugins = EXCLUDED.plugins;
END
$$;

CREATE OR REPLACE FUNCTION document_words_on_document() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        PERFORM document_words_keep(id) FROM assets WHERE mrn = OLD.mrn;
    END IF;
    IF TG_OP = 'INSERT' OR TG_OP = 'UPDATE' AND NEW.mrn IS DISTINCT FROM OLD.mrn THEN
        PERFORM document_words_keep(id) FROM assets WHERE mrn = NEW.mrn;
    END IF;
    RETURN NULL;
END
$$;

-- An asset can get its documents before it is in the search index, and a new name, description or MRN after
CREATE OR REPLACE FUNCTION document_words_on_index() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM documentation WHERE mrn = NEW.mrn) OR EXISTS (SELECT 1 FROM document_words WHERE of_type = 'asset' AND of_id = NEW.entity_id) THEN
        PERFORM document_words_keep(NEW.entity_id);
    END IF;
    RETURN NULL;
END
$$;

-- A merge moves the documents of one asset to another. One that is new there has no row yet that the merge could wait for, so it waits for this lock, which many may hold at once and a merge takes alone.
CREATE OR REPLACE FUNCTION document_lock(for_mrn TEXT) RETURNS bigint
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$ SELECT hashtextextended('document ' || for_mrn, 0) $$;

CREATE OR REPLACE FUNCTION document_waits_for_merge() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock_shared(document_lock(NEW.mrn));
    RETURN NEW;
END
$$;

-- Triggers run by name, and this one needs the MRN that documentation_canonical_mrn leaves
CREATE OR REPLACE TRIGGER documentation_waits_for_merge BEFORE INSERT ON documentation
    FOR EACH ROW EXECUTE FUNCTION document_waits_for_merge();
CREATE OR REPLACE TRIGGER document_words_insert AFTER INSERT OR DELETE ON documentation
    FOR EACH ROW EXECUTE FUNCTION document_words_on_document();
CREATE OR REPLACE TRIGGER document_words_update AFTER UPDATE ON documentation
    FOR EACH ROW WHEN ((OLD.mrn, OLD.source, OLD.content) IS DISTINCT FROM (NEW.mrn, NEW.source, NEW.content))
    EXECUTE FUNCTION document_words_on_document();
CREATE OR REPLACE TRIGGER document_words_index_insert AFTER INSERT ON search_index
    FOR EACH ROW WHEN (NEW.type = 'asset') EXECUTE FUNCTION document_words_on_index();
CREATE OR REPLACE TRIGGER document_words_index_update AFTER UPDATE ON search_index
    FOR EACH ROW WHEN (NEW.type = 'asset' AND (OLD.name, OLD.mrn, OLD.description) IS DISTINCT FROM (NEW.name, NEW.mrn, NEW.description))
    EXECUTE FUNCTION document_words_on_index();

-- Until the documents that are stored already are filled in, a search says that it did not look at all of them
INSERT INTO instance_settings (key, value) SELECT 'search.documents_left', 'true' WHERE EXISTS (SELECT 1 FROM documentation) ON CONFLICT (key) DO NOTHING;

---- create above / drop below ----

DELETE FROM instance_settings WHERE key = 'search.documents_left';

DROP TRIGGER IF EXISTS document_words_index_update ON search_index;
DROP TRIGGER IF EXISTS document_words_index_insert ON search_index;
DROP TRIGGER IF EXISTS document_words_update ON documentation;
DROP TRIGGER IF EXISTS document_words_insert ON documentation;
DROP TRIGGER IF EXISTS documentation_waits_for_merge ON documentation;
DROP FUNCTION IF EXISTS document_waits_for_merge();
DROP FUNCTION IF EXISTS document_lock(TEXT);
DROP FUNCTION IF EXISTS document_words_on_index();
DROP FUNCTION IF EXISTS document_words_on_document();
DROP FUNCTION IF EXISTS document_words_keep(TEXT);
DROP TABLE IF EXISTS document_words;
DROP FUNCTION IF EXISTS document_plugin(TEXT);
