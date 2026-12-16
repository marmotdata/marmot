---- tern: disable-tx ----

-- Runs are looked up by run_id alone on every ingest request, and the unique key on (pipeline_name, source_name, run_id) cannot serve that lookup.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_runs_run_id ON runs (run_id);

---- create above / drop below ----

DROP INDEX CONCURRENTLY IF EXISTS idx_runs_run_id;
