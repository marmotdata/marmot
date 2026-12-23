-- Mixing models: where each connection runs, which connections an agent may use and its monthly budget, whether a run or conversation holds sensitive data, and one ledger of what every call to a model used and cost.

-- Where the model runs. Empty means nobody has said, which counts as external.
ALTER TABLE model_connections ADD COLUMN IF NOT EXISTS location TEXT NOT NULL DEFAULT ''
    CONSTRAINT model_connections_location_check CHECK (location IN ('', 'local', 'private', 'external'));
-- What input tokens read from the prompt cache cost. NULL means they cost the plain input price.
ALTER TABLE model_connections ADD COLUMN IF NOT EXISTS cached_input_price_per_mtok NUMERIC(12, 4)
    CONSTRAINT model_connections_cached_input_price_per_mtok_check CHECK (cached_input_price_per_mtok >= 0);

-- As with model_connection_id, no foreign keys: a connection can also come from the config file. Empty means none was chosen.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS planning_model_connection_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS fallback_model_connection_id TEXT NOT NULL DEFAULT '';
-- What its runs may cost in one calendar month in UTC. NULL means no budget.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS monthly_budget_usd NUMERIC(12, 2)
    CONSTRAINT tasks_monthly_budget_usd_check CHECK (monthly_budget_usd > 0);

-- Whether what the run or conversation holds is sensitive, and in one line why, never the data itself. Empty means nothing recorded it, as with a row written by a release that does not know these columns, so it is not to be read as clean.
ALTER TABLE task_runs ADD COLUMN IF NOT EXISTS held_class TEXT NOT NULL DEFAULT '';
ALTER TABLE task_runs ADD COLUMN IF NOT EXISTS held_why TEXT NOT NULL DEFAULT '';
ALTER TABLE assistant_conversations ADD COLUMN IF NOT EXISTS held_class TEXT NOT NULL DEFAULT '';
ALTER TABLE assistant_conversations ADD COLUMN IF NOT EXISTS held_why TEXT NOT NULL DEFAULT '';

-- What came before is carried over once, when the ledger is created: running this again must neither count anything twice nor turn the rule on sensitive data off.
DO $$
DECLARE
    this_month CONSTANT DATE := date_trunc('month', NOW() AT TIME ZONE 'UTC')::date;
BEGIN
    IF to_regclass('model_usage') IS NOT NULL THEN
        RETURN;
    END IF;

    -- One row for each session with a model, connection and slot, which is the choice that made the connection answer. Nothing here has a foreign key, because usage outlives the connection, the person, the conversation and the agent.
    CREATE TABLE model_usage (
        id                 BIGSERIAL PRIMARY KEY,
        -- The first day of the month in UTC the session started in, which all of its usage counts towards.
        month              DATE NOT NULL,
        use                TEXT NOT NULL,
        slot               TEXT NOT NULL,
        connection_id      TEXT NOT NULL,
        connection_name    TEXT NOT NULL,
        location           TEXT NOT NULL,
        model              TEXT NOT NULL,
        user_id            UUID,
        conversation_id    UUID,
        turn_id            UUID,
        task_id            UUID,
        run_id             UUID,
        session_id         UUID NOT NULL,
        calls              INTEGER NOT NULL DEFAULT 0,
        input_tokens       BIGINT NOT NULL DEFAULT 0,
        output_tokens      BIGINT NOT NULL DEFAULT 0,
        cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
        cache_write_tokens BIGINT NOT NULL DEFAULT 0,
        -- What the calls with a known price cost, by the prices at the time of each. NULL when none had one, never 0 for that. Exact decimals, because one token can cost less than a millionth of a dollar and a budget adds up many of them.
        cost_usd           NUMERIC,
        -- The input and output tokens of the calls that had no price, which cost_usd leaves out.
        unpriced_tokens    BIGINT NOT NULL DEFAULT 0,
        -- actual, estimated when a server did not report usage, or unknown when a call had no price.
        cost_status        TEXT NOT NULL,
        -- The most the call under way can cost, held against the agent's budget until the call is recorded or the time passes.
        reserved_usd       NUMERIC NOT NULL DEFAULT 0,
        reserved_until     TIMESTAMPTZ,
        started_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
        updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
        CONSTRAINT model_usage_session_key UNIQUE (session_id, connection_id, slot),
        CONSTRAINT model_usage_cost_status_check CHECK (cost_status IN ('actual', 'estimated', 'unknown'))
    );
    CREATE INDEX model_usage_month_idx ON model_usage (month, connection_id);
    CREATE INDEX model_usage_task_idx ON model_usage (task_id, month) WHERE task_id IS NOT NULL;
    CREATE INDEX model_usage_user_idx ON model_usage (user_id, month) WHERE user_id IS NOT NULL;
    CREATE INDEX model_usage_run_idx ON model_usage (run_id) WHERE run_id IS NOT NULL;
    CREATE INDEX model_usage_turn_idx ON model_usage (turn_id) WHERE turn_id IS NOT NULL;

    -- This month's usage so far. No price was kept with a turn, so its cost is not known, and today's prices would only be a guess. A connection from the config file has a digest after # in a turn.
    INSERT INTO model_usage (month, use, slot, connection_id, connection_name, location, model, user_id, conversation_id, turn_id, session_id,
        calls, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, unpriced_tokens, cost_status, started_at, updated_at)
    SELECT this_month, 'chat', 'run', split_part(COALESCE(connection_id, ''), '#', 1), connection_name, '', model, user_id, conversation_id, id, id,
           GREATEST(steps, 1), input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, input_tokens + output_tokens, 'unknown', started_at, COALESCE(finished_at, started_at)
      FROM assistant_turns
     WHERE started_at >= this_month::timestamp AT TIME ZONE 'UTC' AND (steps > 0 OR input_tokens + output_tokens > 0);

    -- A run kept what it cost when it ended.
    INSERT INTO model_usage (month, use, slot, connection_id, connection_name, location, model, user_id, task_id, run_id, session_id,
        calls, input_tokens, output_tokens, cost_usd, unpriced_tokens, cost_status, started_at, updated_at)
    SELECT this_month, 'agent', 'run', COALESCE(r.connection_id, ''), r.connection_name, '', r.model, t.owner_user_id, r.task_id, r.id, r.id,
           GREATEST(r.steps_used, 1), r.input_tokens, r.output_tokens, r.estimated_cost_usd::numeric,
           CASE WHEN r.estimated_cost_usd IS NULL THEN r.input_tokens + r.output_tokens ELSE 0 END,
           CASE WHEN r.estimated_cost_usd IS NULL THEN 'unknown' ELSE 'estimated' END, r.started_at, COALESCE(r.finished_at, r.started_at)
      FROM task_runs r JOIN tasks t ON t.id = r.task_id
     WHERE r.started_at >= this_month::timestamp AT TIME ZONE 'UTC' AND (r.steps_used > 0 OR r.input_tokens + r.output_tokens > 0);

    -- Nobody recorded what these conversations hold.
    UPDATE assistant_conversations SET held_class = 'unknown' WHERE history <> '[]' OR held <> '[]';

    -- An instance that already uses models keeps sending them what it did until someone chooses. A new one has no row and gets the default.
    IF EXISTS (SELECT 1 FROM model_connections) OR EXISTS (SELECT 1 FROM assistant_turns)
        OR EXISTS (SELECT 1 FROM task_runs) OR EXISTS (SELECT 1 FROM task_dropped_tokens) THEN
        INSERT INTO instance_settings (key, value) VALUES ('models.sensitive_data', '{"allowed": "any", "chosen": false}')
        ON CONFLICT (key) DO NOTHING;
    END IF;
END $$;

---- create above / drop below ----

DELETE FROM instance_settings WHERE key = 'models.sensitive_data';
DROP TABLE IF EXISTS model_usage;
ALTER TABLE assistant_conversations DROP COLUMN IF EXISTS held_why;
ALTER TABLE assistant_conversations DROP COLUMN IF EXISTS held_class;
ALTER TABLE task_runs DROP COLUMN IF EXISTS held_why;
ALTER TABLE task_runs DROP COLUMN IF EXISTS held_class;
ALTER TABLE tasks DROP COLUMN IF EXISTS monthly_budget_usd;
ALTER TABLE tasks DROP COLUMN IF EXISTS fallback_model_connection_id;
ALTER TABLE tasks DROP COLUMN IF EXISTS planning_model_connection_id;
ALTER TABLE model_connections DROP COLUMN IF EXISTS cached_input_price_per_mtok;
ALTER TABLE model_connections DROP COLUMN IF EXISTS location;
