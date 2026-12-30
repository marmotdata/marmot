---- tern: disable-tx ----

-- Types are in capitals from here on, since a reader that asks for CONTAINS or FOREIGN_KEY doesn't find one in small letters. A thousand links are looked at at a time with a commit after each, so that a save waits no longer than one batch. One that is being saved is passed over and looked at again at the end. Run again, it writes only what is still missing.
DO $$
DECLARE
    last_id uuid := '00000000-0000-0000-0000-000000000000';
    next_id uuid;
    missing int;
    passes  int := 0;
BEGIN
    LOOP
        SELECT id INTO next_id FROM (SELECT id FROM lineage_edges WHERE id > last_id ORDER BY id LIMIT 1000) batch ORDER BY id DESC LIMIT 1;
        IF next_id IS NOT NULL THEN
            WITH batch AS (
                SELECT id, COALESCE(NULLIF(BTRIM(LEFT(UPPER(BTRIM(type)), 40)), ''), 'DIRECT') AS now FROM lineage_edges
                WHERE id > last_id AND id <= next_id AND origin = 'declared' AND type <> COALESCE(NULLIF(BTRIM(LEFT(UPPER(BTRIM(type)), 40)), ''), 'DIRECT')
                ORDER BY id FOR NO KEY UPDATE SKIP LOCKED
            )
            UPDATE lineage_edges e SET type = batch.now FROM batch WHERE e.id = batch.id;
            COMMIT;
            last_id := next_id;
            CONTINUE;
        END IF;
        SELECT count(*) INTO missing FROM lineage_edges WHERE origin = 'declared' AND type <> COALESCE(NULLIF(BTRIM(LEFT(UPPER(BTRIM(type)), 40)), ''), 'DIRECT');
        EXIT WHEN missing = 0;
        IF passes % 100 = 10 THEN
            RAISE INFO 'Preparing lineage: links still waited for because other connections are changing them: %. It goes on when those connections commit or close', missing;
        END IF;
        passes := passes + 1;
        last_id := '00000000-0000-0000-0000-000000000000';
        COMMIT;
        PERFORM pg_sleep(0.1);
    END LOOP;
END
$$;

---- create above / drop below ----

-- Every release reads types in capitals
SELECT 1;
