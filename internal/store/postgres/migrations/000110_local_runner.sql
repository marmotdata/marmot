-- The local runner: a child process of the server that runs plugin tools for the pipelines someone switched tools on for, so tools work without setting up a runner. Safe to run again on a database that already has part of it.

-- What is switched on for each pipeline: the names of its plugin's tools, and its triggers as {"<trigger>": {"params": {...}, "cooldown": "30m"}}. A pipeline with neither runs nothing. What a tool may do and who must approve it is decided elsewhere, never here. switched_on_as is the name the pipeline had when it was switched on, so the policy's rules for that name still apply after it is renamed.
CREATE TABLE IF NOT EXISTS pipeline_tools (
    schedule_id    UUID PRIMARY KEY REFERENCES ingestion_schedules(id) ON DELETE CASCADE,
    tools          TEXT[] NOT NULL DEFAULT '{}',
    triggers       JSONB NOT NULL DEFAULT '{}',
    switched_on_as TEXT NOT NULL DEFAULT '',
    updated_by     UUID REFERENCES users(id) ON DELETE SET NULL,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A system account is Marmot's own, such as the local runner's: it is left out of lists, cannot be changed or given keys, and its key signs in to nothing but the endpoint it is for.
ALTER TABLE service_accounts ADD COLUMN IF NOT EXISTS is_system BOOLEAN NOT NULL DEFAULT false;

-- One row per audit file a local runner wrote, in the order they were started. Each file's first entry names the file before it and that file's last recorded hash (prev_file, prev_head), so the chain can be followed across files when another replica takes over. head and lines are the last hash and line count its runner reported. fault says how the file no longer matched them, and faulted_at when that was found; the row is never written again after that, and approvals given before then are refused, since the file may have shown one was used.
CREATE TABLE IF NOT EXISTS local_runner_audit (
    id         BIGSERIAL PRIMARY KEY,
    file       TEXT NOT NULL UNIQUE,
    replica_id TEXT NOT NULL,
    prev_file  TEXT NOT NULL DEFAULT '',
    prev_head  TEXT NOT NULL DEFAULT '',
    head       TEXT NOT NULL DEFAULT '',
    lines      BIGINT NOT NULL DEFAULT 0,
    fault      TEXT NOT NULL DEFAULT '',
    faulted_at TIMESTAMPTZ,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

---- create above / drop below ----

DROP TABLE IF EXISTS local_runner_audit;

-- The account goes before the column that keeps it out of lists, so the previous release never shows it.
DELETE FROM service_accounts WHERE is_system;
DELETE FROM roles WHERE is_system AND name LIKE 'local-runner%';
ALTER TABLE service_accounts DROP COLUMN IF EXISTS is_system;

DROP TABLE IF EXISTS pipeline_tools;
