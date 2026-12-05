-- Every status change made to a knowledge entry on its own (Publish,
-- Approve, Request changes, Reject): who made it, from what to what, the
-- note sent with it and the fields filled in by default. A trigger keeps
-- the rows from being changed or deleted. asset_id has no foreign key so
-- the record outlives the entry.
CREATE TABLE IF NOT EXISTS knowledge_status_events (
    id                 BIGSERIAL PRIMARY KEY,
    asset_id           VARCHAR(255) NOT NULL,
    from_status        TEXT NOT NULL,
    to_status          TEXT NOT NULL,
    note               TEXT NOT NULL DEFAULT '',
    defaulted          TEXT[] NOT NULL DEFAULT '{}',
    changed_by         TEXT NOT NULL DEFAULT '',
    changed_by_subject TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS knowledge_status_events_asset_idx ON knowledge_status_events (asset_id, id DESC);

CREATE OR REPLACE FUNCTION knowledge_status_events_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'knowledge_status_events is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS knowledge_status_events_append_only ON knowledge_status_events;
CREATE TRIGGER knowledge_status_events_append_only
BEFORE UPDATE OR DELETE ON knowledge_status_events
FOR EACH ROW EXECUTE FUNCTION knowledge_status_events_append_only();

---- create above / drop below ----

DROP TRIGGER IF EXISTS knowledge_status_events_append_only ON knowledge_status_events;
DROP FUNCTION IF EXISTS knowledge_status_events_append_only();
DROP TABLE IF EXISTS knowledge_status_events;
