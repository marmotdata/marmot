-- A document that a run brought may be searched and read by a model only when the run said that everybody may see it, so each has whether the run that last wrote or confirmed it did, and document_words has it for all documents of an asset.
SET LOCAL lock_timeout = '3s';
LOCK TABLE search_index, documentation IN SHARE ROW EXCLUSIVE MODE;

-- A server of the previous release writes a document without it. It does set updated_at, so a document is only open while both are the same. What is stored already is closed until a run says otherwise.
ALTER TABLE documentation ADD COLUMN IF NOT EXISTS open_as_of TIMESTAMPTZ;
-- NULL for what is stored already, which the code tells by the plugins
ALTER TABLE document_words ADD COLUMN IF NOT EXISTS open BOOLEAN;

-- As in 000151, and with whether all of them are open
CREATE OR REPLACE FUNCTION document_words_keep(for_id TEXT) RETURNS void
LANGUAGE plpgsql AS $$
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
$$;

-- The first run of a plugin that marks its documents confirms every one it had, so that doesn't work out their words again
CREATE OR REPLACE FUNCTION document_open_on_document() RETURNS trigger
LANGUAGE plpgsql AS $$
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
$$;

CREATE OR REPLACE TRIGGER document_open_update AFTER UPDATE ON documentation
    FOR EACH ROW WHEN ((OLD.mrn, OLD.source, OLD.content) IS NOT DISTINCT FROM (NEW.mrn, NEW.source, NEW.content)
        AND (OLD.open_as_of = OLD.updated_at) IS DISTINCT FROM (NEW.open_as_of = NEW.updated_at))
    EXECUTE FUNCTION document_open_on_document();

---- create above / drop below ----

DROP TRIGGER IF EXISTS document_open_update ON documentation;
DROP FUNCTION IF EXISTS document_open_on_document();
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
ALTER TABLE document_words DROP COLUMN IF EXISTS open;
ALTER TABLE documentation DROP COLUMN IF EXISTS open_as_of;
