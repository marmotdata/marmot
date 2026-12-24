---- tern: disable-tx ----

-- The comments and paths of what is in the catalog already, 250 assets at a time with a commit after each, so that a save waits no longer than one batch. An asset that is being saved is passed over and looked at again at the end: waiting for it while holding the others could deadlock with that save. Run again, it writes only what is still missing.
DO $$
DECLARE
    last_id text := '';
    batch   text[];
    free    text[];
    held    text[] := '{}';
    passes  int := 0;
BEGIN
    LOOP
        SELECT array_agg(entity_id ORDER BY entity_id) INTO batch FROM (
            SELECT entity_id FROM search_index WHERE type = 'asset' AND entity_id > last_id ORDER BY entity_id LIMIT 250
        ) next;
        IF batch IS NULL THEN
            EXIT WHEN cardinality(held) = 0;
            IF passes % 100 = 10 THEN
                RAISE INFO 'Preparing search: assets still waited for because other connections are changing them: %. It goes on when those connections commit or close', cardinality(held);
            END IF;
            passes := passes + 1;
            PERFORM pg_sleep(0.1);
            batch := held[1:250];
            held := held[251:];
        ELSE
            last_id := batch[cardinality(batch)];
        END IF;
        SELECT array_agg(entity_id) INTO free FROM (
            SELECT entity_id FROM search_index WHERE type = 'asset' AND entity_id = ANY(batch) FOR NO KEY UPDATE SKIP LOCKED
        ) locked;
        UPDATE search_words w SET words = fresh.words
        FROM (SELECT id, search_words_of('asset', id) AS words FROM unnest(free) id OFFSET 0) fresh
        WHERE w.of_type = 'asset' AND w.of_id = fresh.id AND w.words IS DISTINCT FROM fresh.words;
        held := held || ARRAY(SELECT entity_id FROM search_index WHERE type = 'asset' AND entity_id = ANY(batch) AND NOT entity_id = ANY(COALESCE(free, '{}')));
        COMMIT;
    END LOOP;
END
$$;

ANALYZE search_words;

---- create above / drop below ----

SELECT 1;
