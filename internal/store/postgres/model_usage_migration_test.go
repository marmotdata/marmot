package postgres_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// modelUsageMigration is the number of the migration that creates the ledger of model usage, found by its name so that renumbering it changes nothing here.
func modelUsageMigration(t *testing.T) int32 {
	t.Helper()
	return numberOf(t, "model_usage")
}

// numberOf is the number a migration has now, which changes when another branch's comes in first.
func numberOf(t *testing.T, name string) int32 {
	t.Helper()
	found, err := filepath.Glob("migrations/*_" + name + ".sql")
	require.NoError(t, err)
	require.Len(t, found, 1)
	number, _, _ := strings.Cut(filepath.Base(found[0]), "_")
	n, err := strconv.ParseInt(number, 10, 32)
	require.NoError(t, err)
	return int32(n)
}

const (
	sensitiveSetting = `SELECT value::text FROM instance_settings WHERE key = 'models.sensitive_data'`
	ledger           = `
		SELECT format('%s %s conn=%s/%s loc=%s model=%s user=%s conv=%s turn=%s task=%s run=%s calls=%s tokens=%s/%s/%s/%s cost=%s unpriced=%s %s reserved=%s', use, slot, connection_id, connection_name, location, model,
		              right(user_id::text, 2), right(conversation_id::text, 2), right(turn_id::text, 2), right(task_id::text, 2), right(run_id::text, 2),
		              calls, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd, unpriced_tokens, cost_status, reserved_usd)
		  FROM model_usage ORDER BY session_id`
)

func TestModelUsageMigrationOnANewDatabase(t *testing.T) {
	number := modelUsageMigration(t)
	pool := pgtest.EmptyDB(t)
	up := migrateTo(t, pool, number)[number-1].UpSQL
	want := catalog(t, pool)
	assert.Empty(t, lines(t, pool, ledger))
	assert.Empty(t, lines(t, pool, sensitiveSetting), "nothing is saved, so the default rule applies")

	// Used after the upgrade, so running it again must not take that for earlier use
	exec(t, pool, `
		INSERT INTO model_connections (name, protocol, model, context_tokens) VALUES ('Claude', 'anthropic', 'm', 32000);
		INSERT INTO assistant_turns (user_id, model, steps, input_tokens) VALUES ('20000000-0000-0000-0000-000000000001', 'm', 1, 5);
		INSERT INTO assistant_conversations (user_id, nonce, history, held_class) SELECT id, 'n', '[1]', 'clean' FROM users WHERE username = 'admin'`)
	exec(t, pool, up)
	requireSameCatalog(t, want, catalog(t, pool), "running the migration again changes nothing")
	assert.Empty(t, lines(t, pool, ledger))
	assert.Empty(t, lines(t, pool, sensitiveSetting))
	assert.Equal(t, []string{"clean"}, lines(t, pool, `SELECT held_class FROM assistant_conversations`))
}

// usedBefore fills a database one migration short of the ledger with a month's use. since is the start of the month in UTC.
func usedBefore(t *testing.T, pool *pgxpool.Pool, since time.Time) {
	t.Helper()
	at := func(d time.Duration) string { return "'" + since.Add(d).Format(time.RFC3339) + "'" }
	turn := func(n, conn, started, usage string) string {
		return `INSERT INTO assistant_turns (id, conversation_id, user_id, model, connection_id, connection_name, started_at, steps, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
			VALUES ('60000000-0000-0000-0000-0000000000` + n + `', '70000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 'haiku', ` + conn + `, 'Claude', ` + started + `, ` + usage + `);`
	}
	run := func(n, started, usage string) string {
		return `INSERT INTO task_runs (id, task_id, triggered_by, status, model, connection_id, connection_name, started_at, steps_used, input_tokens, output_tokens, estimated_cost_usd)
			VALUES ('80000000-0000-0000-0000-0000000000` + n + `', '10000000-0000-0000-0000-000000000001', 'manual', 'succeeded', 'qwen', 'c2', 'NAS', ` + started + `, ` + usage + `);`
	}
	exec(t, pool, `
		INSERT INTO users (id, username, name) VALUES ('20000000-0000-0000-0000-000000000001', 'alice', 'Alice');
		INSERT INTO model_connections (name, protocol, model, context_tokens, input_price_per_mtok, output_price_per_mtok) VALUES ('Claude', 'anthropic', 'haiku', 32000, 1, 5);`+
		taskSQL("1", "20000000-0000-0000-0000-000000000001", "user:alice", "user:alice")+`
		UPDATE tasks SET owner_user_id = '20000000-0000-0000-0000-000000000001', model_connection_id = 'c2';
		INSERT INTO assistant_conversations (id, user_id, nonce, history, held) VALUES
			('70000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 'n', '[{"role": "user"}]', '[]'),
			('70000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000001', 'n', '[]', '[]'),
			('70000000-0000-0000-0000-000000000003', '20000000-0000-0000-0000-000000000001', 'n', '[]', '[{"id": "x"}]');`+
		turn("01", "'c1'", at(-time.Second), "1, 1000, 10, 0, 0")+
		turn("02", "'c1'", at(0), "2, 100, 10, 40, 5")+
		turn("03", "'config:claude#0123456789abcdef'", at(time.Second), "1, 7, 3, 0, 0")+
		turn("04", "NULL", at(time.Second), "1, 1, 1, 0, 0")+
		turn("05", "'c1'", at(time.Second), "0, 0, 0, 0, 0")+
		run("01", at(-time.Second), "1, 9000, 90, 0.5")+
		run("02", at(0), "3, 200, 20, 0.00000123")+
		run("03", at(time.Second), "1, 50, 5, NULL")+
		run("04", at(time.Second), "0, 0, 0, NULL")+
		run("05", "NULL", "0, 0, 0, NULL"))
}

func monthStart() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func TestModelUsageMigrationCarriesEarlierUseOverOnce(t *testing.T) {
	number := modelUsageMigration(t)
	// Months are UTC's whatever the server's time zone, on either side of it.
	for _, zone := range []string{"UTC", "Pacific/Auckland", "America/Los_Angeles"} {
		t.Run(zone, func(t *testing.T) {
			pool := pgtest.EmptyDB(t)
			exec(t, pool, `DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET timezone = %L', current_database(), '`+zone+`'); END $$`)
			pool.Reset()
			require.Equal(t, []string{zone}, lines(t, pool, `SELECT current_setting('timezone')`))
			migrateTo(t, pool, number-1)
			usedBefore(t, pool, monthStart())
			// What the previous release reads, before and after
			earlier := `SELECT to_jsonb(t)::text FROM assistant_turns t UNION ALL SELECT (to_jsonb(r) - 'held_class' - 'held_why')::text FROM task_runs r
				UNION ALL SELECT (to_jsonb(c) - 'held_class' - 'held_why')::text FROM assistant_conversations c
				UNION ALL SELECT (to_jsonb(m) - 'location' - 'cached_input_price_per_mtok')::text FROM model_connections m
				UNION ALL SELECT (to_jsonb(k) - 'planning_model_connection_id' - 'fallback_model_connection_id' - 'monthly_budget_usd')::text FROM tasks k ORDER BY 1`
			before := lines(t, pool, earlier)

			up := migrateTo(t, pool, number)[number-1].UpSQL
			want := []string{
				"chat run conn=c1/Claude loc= model=haiku user=01 conv=01 turn=02 task= run= calls=2 tokens=100/10/40/5 cost= unpriced=110 unknown reserved=0",
				"chat run conn=config:claude/Claude loc= model=haiku user=01 conv=01 turn=03 task= run= calls=1 tokens=7/3/0/0 cost= unpriced=10 unknown reserved=0",
				"chat run conn=/Claude loc= model=haiku user=01 conv=01 turn=04 task= run= calls=1 tokens=1/1/0/0 cost= unpriced=2 unknown reserved=0",
				"agent run conn=c2/NAS loc= model=qwen user=01 conv= turn= task=01 run=02 calls=3 tokens=200/20/0/0 cost=0.00000123 unpriced=0 estimated reserved=0",
				"agent run conn=c2/NAS loc= model=qwen user=01 conv= turn= task=01 run=03 calls=1 tokens=50/5/0/0 cost= unpriced=55 unknown reserved=0",
			}
			assert.Equal(t, want, lines(t, pool, ledger), "this month's use, from its first second in UTC")
			assert.Equal(t, []string{monthStart().Format(time.DateOnly)}, lines(t, pool, `SELECT DISTINCT month::text FROM model_usage`))
			assert.Equal(t, before, lines(t, pool, earlier), "nothing that was there changes")
			assert.Equal(t, []string{"1 unknown", "2 ", "3 unknown"}, lines(t, pool, `SELECT format('%s %s', right(id::text, 1), held_class) FROM assistant_conversations ORDER BY id`))
			assert.Equal(t, []string{" ", " "}, lines(t, pool, `SELECT DISTINCT format('%s %s', location, cached_input_price_per_mtok) FROM model_connections UNION ALL SELECT DISTINCT format('%s%s %s', planning_model_connection_id, fallback_model_connection_id, monthly_budget_usd) FROM tasks`), "nobody is taken to have chosen anything")
			assert.Equal(t, []string{`{"chosen": false, "allowed": "any"}`}, lines(t, pool, sensitiveSetting), "models are still sent what they were before")

			// Someone chooses, and more is used
			exec(t, pool, `
				UPDATE instance_settings SET value = '{"allowed": "local", "chosen": true}' WHERE key = 'models.sensitive_data';
				UPDATE assistant_turns SET input_tokens = 5000`)
			exec(t, pool, up)
			assert.Equal(t, want, lines(t, pool, ledger), "a second run counts nothing twice")
			assert.Equal(t, []string{`{"chosen": true, "allowed": "local"}`}, lines(t, pool, sensitiveSetting))
		})
	}
}

func TestModelUsageMigrationKeepsBehaviourAfterAnyEarlierUse(t *testing.T) {
	number := modelUsageMigration(t)
	for name, use := range map[string]string{
		"a connection": `INSERT INTO model_connections (name, protocol, model, context_tokens) VALUES ('Claude', 'anthropic', 'm', 32000)`,
		"a turn":       `INSERT INTO assistant_turns (user_id, model, started_at) VALUES ('20000000-0000-0000-0000-000000000001', 'm', '2026-01-01')`,
		"a run":        taskSQL("1", "u", "user:admin", "user:admin") + `INSERT INTO task_runs (task_id, triggered_by, status, started_at) SELECT id, 'manual', 'succeeded', '2026-01-01' FROM tasks`,
		"deleted runs": `INSERT INTO task_dropped_tokens (month, tokens) VALUES ('2026-01-01', 5)`,
	} {
		t.Run(name, func(t *testing.T) {
			pool := pgtest.EmptyDB(t)
			migrateTo(t, pool, number-1)
			exec(t, pool, use)
			migrateTo(t, pool, number)
			assert.Equal(t, []string{`{"chosen": false, "allowed": "any"}`}, lines(t, pool, sensitiveSetting))
			assert.Empty(t, lines(t, pool, ledger), "earlier months are not copied")
		})
	}
}

func TestModelUsageMigrationRules(t *testing.T) {
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, modelUsageMigration(t))
	refused := func(constraint, sql string) {
		t.Helper()
		_, err := pool.Exec(t.Context(), sql)
		require.ErrorContains(t, err, constraint)
	}
	exec(t, pool, `INSERT INTO model_connections (name, protocol, model, context_tokens) VALUES ('Claude', 'anthropic', 'm', 32000)`)
	for _, l := range []string{"local", "private", "external", ""} {
		exec(t, pool, `UPDATE model_connections SET location = '`+l+`'`)
	}
	refused("model_connections_location_check", `UPDATE model_connections SET location = 'cloud'`)
	exec(t, pool, `UPDATE model_connections SET cached_input_price_per_mtok = 0`)
	refused("model_connections_cached_input_price_per_mtok_check", `UPDATE model_connections SET cached_input_price_per_mtok = -0.1`)

	exec(t, pool, taskSQL("1", "u", "user:admin", "user:admin"))
	exec(t, pool, `UPDATE tasks SET monthly_budget_usd = 0.01`)
	refused("tasks_monthly_budget_usd_check", `UPDATE tasks SET monthly_budget_usd = 0`)

	row := func(slot, status string) string {
		return `INSERT INTO model_usage (month, use, slot, connection_id, connection_name, location, model, session_id, cost_status)
			VALUES ('2026-12-01', 'agent', '` + slot + `', 'c', 'C', '', 'm', '90000000-0000-0000-0000-000000000001', '` + status + `')`
	}
	exec(t, pool, row("run", "actual"))
	exec(t, pool, row("planning", "estimated"))
	refused("model_usage_session_key", row("run", "unknown"))
	refused("model_usage_cost_status_check", row("fallback", "free"))
	assert.Equal(t, []string{"t"}, lines(t, pool, `SELECT DISTINCT left((cost_usd IS NULL)::text, 1) FROM model_usage`), "a cost nobody worked out is not 0")
}

func TestModelUsageMigrationDownRemovesOnlyItsOwn(t *testing.T) {
	number := modelUsageMigration(t)
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	before := catalog(t, pool)
	usedBefore(t, pool, monthStart())
	exec(t, pool, `INSERT INTO instance_settings (key, value) VALUES ('models.defaults', '{}')`)
	migrateTo(t, pool, number)
	migrateTo(t, pool, number-1)
	requireSameCatalog(t, before, catalog(t, pool), "down leaves the schema as it was before")
	assert.Equal(t, []string{"models.defaults"}, lines(t, pool, `SELECT key FROM instance_settings WHERE key LIKE 'models.%'`))
	assert.Equal(t, []string{"5 5"}, lines(t, pool, `SELECT format('%s %s', (SELECT count(*) FROM assistant_turns), (SELECT count(*) FROM task_runs))`))
}
