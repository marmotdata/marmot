-- The core plugins this Marmot has installed: every replica downloads exactly these at startup, rather than every plugin the release pins. Rows hold plugin IDs only; the version and digest that run still come from the release's pins or core_plugin_versions, so a row can never choose the code that runs.
CREATE TABLE IF NOT EXISTS core_plugin_installs (
    plugin_id    TEXT PRIMARY KEY,
    -- pipeline (a pipeline was saved, tested or run with it), manual (an admin installed it) or preinstall (plugins.preinstall).
    source       TEXT NOT NULL,
    installed_by TEXT,
    installed_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Every core plugin a pipeline already uses stays installed. Community plugins, whose IDs hold a slash, are installed from their approvals instead.
INSERT INTO core_plugin_installs (plugin_id, source, installed_by)
SELECT DISTINCT plugin_id, 'pipeline', 'migration'
FROM ingestion_schedules
WHERE plugin_id NOT LIKE '%/%'
ON CONFLICT (plugin_id) DO NOTHING;

---- create above / drop below ----

DROP TABLE IF EXISTS core_plugin_installs;
