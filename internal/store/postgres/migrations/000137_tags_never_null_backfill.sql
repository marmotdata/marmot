---- tern: disable-tx ----

-- The terms and teams that were saved without tags before, 250 at a time with a commit after each, so that a save waits no longer than one batch. A row that is being saved is passed over and looked at again at the end. It goes on where it stopped when run again.
DO $$
DECLARE
    of_table text;
    last_id  uuid;
    missing  int;
    passes   int;
BEGIN
    FOREACH of_table IN ARRAY ARRAY['glossary_terms', 'teams'] LOOP
        last_id := NULL;
        passes := 0;
        LOOP
            EXECUTE format('
                WITH batch AS (
                    SELECT id FROM %1$I WHERE tags IS NULL AND ($1 IS NULL OR id > $1)
                    ORDER BY id LIMIT 250 FOR NO KEY UPDATE SKIP LOCKED
                ), kept AS (
                    UPDATE %1$I t SET tags = ''{}'' FROM batch WHERE t.id = batch.id
                )
                SELECT id FROM batch ORDER BY id DESC LIMIT 1', of_table) INTO last_id USING last_id;
            COMMIT;
            IF last_id IS NULL THEN
                EXECUTE format('SELECT count(*) FROM %I WHERE tags IS NULL', of_table) INTO missing;
                EXIT WHEN missing = 0;
                IF passes % 100 = 10 THEN
                    RAISE INFO 'Preparing search: entries of % still waited for because other connections are changing them: %. It goes on when those connections commit or close', of_table, missing;
                END IF;
                passes := passes + 1;
                PERFORM pg_sleep(0.1);
            END IF;
        END LOOP;
    END LOOP;
END
$$;

---- create above / drop below ----

-- An empty list means the same as none to every release
SELECT 1;
