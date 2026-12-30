-- A run event dated ahead of the server's clock counts from when it came in, and sent_time keeps the date it was sent with. All events of a run move by the same amount, so their order and the run's duration hold. It is empty for an event that counts from its own date.

ALTER TABLE run_history ADD COLUMN IF NOT EXISTS sent_time TIMESTAMP WITH TIME ZONE;

-- By way of a time long ago, as one event may take the time another still has. The times are read as UTC so that no change to summer time comes between.
UPDATE run_history h
SET sent_time = h.event_time, event_time = ((h.event_time AT TIME ZONE 'UTC') - run.ahead - INTERVAL '365000 days') AT TIME ZONE 'UTC'
FROM (
    SELECT asset_id, run_id, MAX((event_time AT TIME ZONE 'UTC') - (created_at AT TIME ZONE 'UTC')) AS ahead
    FROM run_history
    GROUP BY asset_id, run_id
    HAVING BOOL_OR(event_time > created_at + INTERVAL '5 minutes')
) run
WHERE h.asset_id = run.asset_id AND h.run_id = run.run_id;

UPDATE run_history
SET event_time = ((event_time AT TIME ZONE 'UTC') + INTERVAL '365000 days') AT TIME ZONE 'UTC'
WHERE sent_time IS NOT NULL AND event_time < TIMESTAMPTZ '1500-01-01 00:00:00Z';

---- create above / drop below ----

UPDATE run_history
SET event_time = ((event_time AT TIME ZONE 'UTC') - INTERVAL '365000 days') AT TIME ZONE 'UTC'
WHERE sent_time IS NOT NULL;

UPDATE run_history
SET event_time = sent_time
WHERE sent_time IS NOT NULL;

ALTER TABLE run_history DROP COLUMN IF EXISTS sent_time;
