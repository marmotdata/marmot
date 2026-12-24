---- tern: disable-tx ----

-- The words of what is in the catalog already, 250 at a time with a commit after each, so that a save waits no longer than one batch. A row that is being saved is passed over and looked at again at the end: waiting for it while holding the others could deadlock with that save. It starts where it stopped when run again.
DO $$
DECLARE
    last_type text := '';
    last_id   text := '';
    n         int;
BEGIN
    LOOP
        WITH batch AS (
            SELECT type, entity_id FROM search_index
            WHERE (type, entity_id) > (last_type, last_id)
              AND NOT EXISTS (SELECT 1 FROM search_words WHERE of_type = type AND of_id = entity_id)
            ORDER BY type, entity_id LIMIT 250
            FOR NO KEY UPDATE SKIP LOCKED
        ), kept AS (
            INSERT INTO search_words (of_type, of_id, words)
            SELECT type, entity_id, search_words_of(type, entity_id) FROM batch
            ON CONFLICT DO NOTHING
        )
        SELECT count(*), max(type), max(entity_id) FILTER (WHERE type = (SELECT max(type) FROM batch))
        INTO n, last_type, last_id FROM batch;
        COMMIT;
        IF n = 0 THEN
            EXIT WHEN NOT EXISTS (SELECT 1 FROM search_index WHERE NOT EXISTS (SELECT 1 FROM search_words WHERE of_type = type AND of_id = entity_id));
            last_type := '';
            last_id := '';
            PERFORM pg_sleep(0.1);
        END IF;
    END LOOP;
END
$$;

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_search_words ON search_words USING gin (words);

ANALYZE search_words;

---- create above / drop below ----

DROP INDEX IF EXISTS idx_search_words;
