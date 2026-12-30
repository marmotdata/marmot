-- A run event dated ahead of the server's clock counts from when it came in, and sent_time keeps the date it was sent with. All events of a run less than a day ahead move by the same amount, so their order and the run's duration hold. A date further ahead is no clock's, so only that event moves. sent_time is empty for an event that counts from its own date.

-- What moves is worked out before the table is locked, so that the lock lasts only as long as writing those rows. A row can hold any date there is, also infinity, so a date is only reckoned with when it is between the years 1 and 9000.
CREATE TABLE run_events_moving AS
WITH ahead AS (
    SELECT asset_id, run_id, CASE WHEN event_time < created_at + INTERVAL '24 hours' THEN event_time - created_at END AS by
    FROM run_history
    WHERE event_time > CASE WHEN created_at BETWEEN TIMESTAMPTZ '0001-01-03Z' AND TIMESTAMPTZ '9000-01-01Z' THEN created_at + INTERVAL '5 minutes' ELSE 'infinity' END
), runs AS (
    SELECT asset_id, run_id, MAX(by) AS by FROM ahead GROUP BY asset_id, run_id
), dated AS (
    SELECT h.id, h.asset_id, h.run_id, h.event_type, h.event_time, CASE
        WHEN h.created_at NOT BETWEEN TIMESTAMPTZ '0001-01-03Z' AND TIMESTAMPTZ '9000-01-01Z' OR h.created_at IS NULL THEN h.event_time
        WHEN h.event_time >= h.created_at + INTERVAL '24 hours' THEN h.created_at
        WHEN h.event_time >= TIMESTAMPTZ '0001-01-02Z' AND runs.by IS NOT NULL THEN h.event_time - runs.by
        ELSE h.event_time END AS counts
    FROM run_history h JOIN runs ON runs.asset_id = h.asset_id AND runs.run_id = h.run_id
), numbered AS (
    SELECT *, ROW_NUMBER() OVER (PARTITION BY asset_id, run_id, event_type ORDER BY counts, event_time, id) AS n
    FROM dated
    WHERE counts BETWEEN TIMESTAMPTZ '0001-01-01Z' AND TIMESTAMPTZ '9999-12-31Z'
), apart AS (
    -- Events of one type that came in at one moment stay a microsecond apart, as no two may have the same time.
    SELECT id, asset_id, run_id, event_type, event_time, n * INTERVAL '1 microsecond' + MAX(counts - n * INTERVAL '1 microsecond') OVER (PARTITION BY asset_id, run_id, event_type ORDER BY n) AS counts
    FROM numbered
)
SELECT id, asset_id, run_id, event_type, event_time, counts FROM apart WHERE counts <> event_time;
ANALYZE run_events_moving;

ALTER TABLE run_history ADD COLUMN IF NOT EXISTS sent_time TIMESTAMP WITH TIME ZONE;

-- An event whose time another one takes makes room first, by way of the year 100000.
UPDATE run_history h
SET sent_time = COALESCE(h.sent_time, h.event_time), event_time = h.event_time + INTERVAL '876600000 hours'
FROM run_events_moving m
JOIN run_events_moving o ON o.asset_id = m.asset_id AND o.run_id = m.run_id AND o.event_type = m.event_type AND o.counts = m.event_time
WHERE h.id = m.id AND h.event_time < TIMESTAMPTZ '100000-01-01Z';

UPDATE run_history h
SET sent_time = COALESCE(h.sent_time, h.event_time), event_time = m.counts
FROM run_events_moving m
WHERE h.id = m.id;

DROP TABLE run_events_moving;

---- create above / drop below ----

-- The earlier release may have stored an event again that was sent again.
DELETE FROM run_history a
USING run_history b
WHERE a.sent_time IS NOT NULL
  AND b.asset_id = a.asset_id AND b.run_id = a.run_id AND b.event_type = a.event_type AND b.id <> a.id
  AND (b.sent_time IS NULL AND b.event_time = a.sent_time OR b.sent_time = a.sent_time AND b.id < a.id);

UPDATE run_history
SET event_time = event_time + INTERVAL '876600000 hours'
WHERE sent_time IS NOT NULL;

UPDATE run_history
SET event_time = sent_time
WHERE sent_time IS NOT NULL;

ALTER TABLE run_history DROP COLUMN IF EXISTS sent_time;
