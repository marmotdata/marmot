---- tern: disable-tx ----

-- The words of the names there are, 1,000 names at a time with a commit after each. Run again after a stop, it goes on after the last of them, which a setting holds until the end of this file: Postgres goes on filling when the server that asked for it is gone, and the next one then has nothing left to do. Each name is locked while its words are written: a rename or a removal in between would leave the old words for good, as the triggers have then done their part. One that is being saved is passed over and then waited for on its own, as waiting for it while holding the others could deadlock with that save.
DO $$
DECLARE
    last_type text;
    last_id   text;
    types     text[];
    ids       text[];
    done      text[];
BEGIN
    SELECT value->>0, value->>1 INTO last_type, last_id FROM instance_settings WHERE key = 'search.name_words_until';
    LOOP
        SELECT array_agg(type ORDER BY type, entity_id), array_agg(entity_id ORDER BY type, entity_id) INTO types, ids FROM (
            SELECT type, entity_id FROM search_index
            WHERE (type, entity_id) > (COALESCE(last_type, ''), COALESCE(last_id, '')) ORDER BY type, entity_id LIMIT 1000
        ) batch;
        EXIT WHEN ids IS NULL;
        WITH held AS MATERIALIZED (
            SELECT type, entity_id, name FROM search_index
            WHERE (type, entity_id) IN (SELECT * FROM unnest(types, ids)) FOR NO KEY UPDATE SKIP LOCKED
        ), kept AS (
            INSERT INTO search_name_words (word, trgms, of_type, of_id)
            SELECT w, search_name_trgms(name), type, entity_id FROM held, search_name_words_of(name) w
            ON CONFLICT DO NOTHING
        )
        SELECT COALESCE(array_agg(type || ' ' || entity_id), '{}') INTO done FROM held;
        COMMIT;
        FOR i IN 1..cardinality(ids) LOOP
            CONTINUE WHEN types[i] || ' ' || ids[i] = ANY(done);
            WITH held AS MATERIALIZED (
                SELECT name FROM search_index WHERE type = types[i] AND entity_id = ids[i] FOR NO KEY UPDATE
            )
            INSERT INTO search_name_words (word, trgms, of_type, of_id)
            SELECT w, search_name_trgms(name), types[i], ids[i] FROM held, search_name_words_of(name) w
            ON CONFLICT DO NOTHING;
            COMMIT;
        END LOOP;
        last_type := types[cardinality(types)];
        last_id := ids[cardinality(ids)];
        INSERT INTO instance_settings (key, value) VALUES ('search.name_words_until', jsonb_build_array(last_type, last_id))
        ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;
        COMMIT;
    END LOOP;
END
$$;

ANALYZE search_name_words;

-- Counts of the catalog leave out assets that are only named by others, which are few among them.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_assets_stubs ON assets (id) WHERE is_stub;

DELETE FROM instance_settings WHERE key = 'search.name_words_until';

---- create above / drop below ----

DROP INDEX IF EXISTS idx_assets_stubs;
DELETE FROM instance_settings WHERE key = 'search.name_words_until';
