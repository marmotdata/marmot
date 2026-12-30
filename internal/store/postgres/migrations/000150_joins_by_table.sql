---- tern: disable-tx ----

-- Building the index waits for transactions that began before it, which one left open would hold up without a word.
DO $$
DECLARE
    left_open int;
    open_for  interval;
BEGIN
    SELECT pid, date_trunc('second', clock_timestamp() - xact_start) INTO left_open, open_for FROM pg_stat_activity
    WHERE datname = current_database() AND pid <> pg_backend_pid() AND (backend_xmin IS NOT NULL OR backend_xid IS NOT NULL)
      AND xact_start < clock_timestamp() - interval '10 seconds'
    ORDER BY xact_start LIMIT 1;
    IF FOUND THEN
        RAISE INFO 'Preparing joins: building an index, which may wait for the transaction of the session with pid %, open for %. It goes on when that commits, rolls back or is ended', left_open, open_for;
    END IF;
END
$$;

-- The page and the card of each table look for the joins that lead to it, which only the tables at the other end hold.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_asset_facts_joins ON asset_facts USING gin (fact jsonb_path_ops) WHERE kind = 'join';

---- create above / drop below ----

DROP INDEX IF EXISTS idx_asset_facts_joins;
