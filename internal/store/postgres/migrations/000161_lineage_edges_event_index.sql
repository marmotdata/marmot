---- tern: disable-tx ----

-- Deleting a link deletes its event, and the key from lineage_edges to lineage_events then looks for other links of that event.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_lineage_edges_event_id ON lineage_edges (event_id);

---- create above / drop below ----

DROP INDEX IF EXISTS idx_lineage_edges_event_id;
