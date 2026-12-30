-- A run event dated ahead of the server's clock counts from when it came in. Those already stored take that time too, or they stay the latest of their job until their date has passed.

DELETE FROM run_history a
USING run_history b
WHERE a.event_time > a.created_at + INTERVAL '5 minutes'
  AND a.asset_id = b.asset_id
  AND a.run_id = b.run_id
  AND a.event_type = b.event_type
  AND a.id <> b.id
  AND (b.event_time = a.created_at
       OR b.event_time > b.created_at + INTERVAL '5 minutes' AND b.created_at = a.created_at AND b.id < a.id);

UPDATE run_history
SET event_time = created_at
WHERE event_time > created_at + INTERVAL '5 minutes';

---- create above / drop below ----

-- The dates the events were sent with are not kept, and the earlier release reads these as they are.
SELECT 1;
