package postgres_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// agentsMigration is the number of the migration that creates the agents' tables, found by its name so that renumbering it changes nothing here.
func agentsMigration(t *testing.T) int32 {
	t.Helper()
	found, err := filepath.Glob("migrations/*_agents.sql")
	require.NoError(t, err)
	require.Len(t, found, 1)
	number, _, _ := strings.Cut(filepath.Base(found[0]), "_")
	n, err := strconv.ParseInt(number, 10, 32)
	require.NoError(t, err)
	return int32(n)
}

// priorAgentsDB is a database one migration short of the agents' that already has their tables.
func priorAgentsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, agentsMigration(t)-1)
	fixture, err := os.ReadFile("testdata/prior_tasks_schema.sql")
	require.NoError(t, err)
	exec(t, pool, string(fixture))
	return pool
}

func lines(t *testing.T, pool *pgxpool.Pool, sql string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), sql)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// taskSQL adds the agent numbered n, which runs as the user with the id runAs.
func taskSQL(n, runAs, createdBy, updatedBy string) string {
	return fmt.Sprintf(`INSERT INTO tasks (id, name, description, prompt, trigger_type, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, created_by, updated_by)
		VALUES ('10000000-0000-0000-0000-00000000000%[1]s', 'Agent %[1]s', 'Tells the finance team', 'Say how many orders were refunded', 'manual', 'user', '%[2]s', 1, 1, 1, 1, 1, '%[3]s', '%[4]s');`, n, runAs, createdBy, updatedBy)
}

func TestAgentsMigrationMatchesAFreshDatabase(t *testing.T) {
	number := agentsMigration(t)
	fresh, prior := pgtest.EmptyDB(t), priorAgentsDB(t)

	up := migrateTo(t, fresh, number)[number-1].UpSQL
	want := catalog(t, fresh)
	migrateTo(t, prior, number)
	requireSameCatalog(t, want, catalog(t, prior), "a database that already had the tables ends as a fresh one does")

	exec(t, fresh, up)
	requireSameCatalog(t, want, catalog(t, fresh), "running the migration again on a fresh database changes nothing")
	exec(t, prior, up)
	requireSameCatalog(t, want, catalog(t, prior), "running the migration again on a database that already had the tables changes nothing")

	migrateTo(t, fresh, 0)
	migrateTo(t, prior, 0)
	requireSameCatalog(t, catalog(t, fresh), catalog(t, prior), "both are the same after every later migration")
}

func TestAgentsMigrationKeepsWhatADatabaseHolds(t *testing.T) {
	number := agentsMigration(t)
	pool := priorAgentsDB(t)
	exec(t, pool, `
		INSERT INTO users (id, username, name) VALUES
			('20000000-0000-0000-0000-000000000001', 'alice', 'Alice'),
			('20000000-0000-0000-0000-000000000002', 'team:bob', 'Bob'),
			('20000000-0000-0000-0000-000000000003', 'carol', 'Carol');`+
		taskSQL("1", "20000000-0000-0000-0000-000000000003", "user:alice", "user:carol")+
		taskSQL("2", "20000000-0000-0000-0000-000000000001", "user:team%3Abob", "user:carol")+
		taskSQL("3", "20000000-0000-0000-0000-000000000001", "user:gone", "user:carol")+
		taskSQL("4", "gone", "user:gone", "user:carol")+
		taskSQL("5", "gone", "user:gone", "user:gone")+
		// Saved by automation: 6 by the account it runs as, 7 by one whose name was taken again since, 8 by one that was removed and 9 by a person
		taskSQL("6", "50000000-0000-0000-0000-000000000001", "service_account:ci%3Adeploy", "service_account:ci%3Adeploy")+
		taskSQL("7", "50000000-0000-0000-0000-000000000009", "service_account:ci%3Adeploy", "service_account:ci%3Adeploy")+
		taskSQL("8", "50000000-0000-0000-0000-000000000002", "service_account:old", "service_account:old")+
		taskSQL("9", "50000000-0000-0000-0000-000000000001", "service_account:ci%3Adeploy", "user:carol")+`
		INSERT INTO service_accounts (id, name, deleted_at) VALUES
			('50000000-0000-0000-0000-000000000001', 'ci:deploy', NULL), ('50000000-0000-0000-0000-000000000002', 'old', NOW());
		UPDATE tasks SET run_as_type = 'service_account' WHERE name IN ('Agent 6', 'Agent 7', 'Agent 8', 'Agent 9');
		INSERT INTO task_runs (id, task_id, triggered_by, status, result) VALUES ('30000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000001', 'manual', 'succeeded', '{"summary": "kept"}');
		INSERT INTO task_run_steps (run_id, seq, kind, output) VALUES ('30000000-0000-0000-0000-000000000001', 1, 'observe', 'kept');
		INSERT INTO task_action_bindings (task_id, source, action, approvals, risk, reversibility, manifest_digest, approvers) VALUES ('10000000-0000-0000-0000-000000000001', 's', 'scale', 0, 2, 'reversible', 'd', '[{"type":"team","id":"t"}]');
		INSERT INTO task_trigger_events (id, kind, fingerprint, bucket, observed_at) VALUES ('40000000-0000-0000-0000-000000000001', 'plugin', 'f', NOW(), NOW());
		INSERT INTO task_trigger_matches (event_id, task_id, target_key, outcome, run_id) VALUES ('40000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000001', 'k', 'held', '30000000-0000-0000-0000-000000000001');
		INSERT INTO task_alert_sources (name, provider, endpoint_id, secret_sha256) VALUES ('Grafana', 'grafana', 'e', 'x');
		INSERT INTO task_action_proposals (id, task_id, run_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at) VALUES
			('00000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000001', '30000000-0000-0000-0000-000000000001', 's', 'a', 1, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:1', 1, NOW()),
			('00000000-0000-0000-0000-000000000002', '99999999-0000-0000-0000-000000000001', '99999999-0000-0000-0000-000000000002', 's', 'a', 1, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:2', 1, NOW()),
			('00000000-0000-0000-0000-000000000003', '10000000-0000-0000-0000-000000000001', '99999999-0000-0000-0000-000000000002', 's', 'a', 1, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:2', 1, NOW());
		UPDATE task_action_proposals p SET task_name = t.name FROM tasks t WHERE t.id = p.task_id;
		INSERT INTO permissions (name, description, resource_type, action) VALUES ('view_tasks', 'Theirs', 'task', 'view'), ('read_tasks', 'Theirs', 'task', 'read'), ('manage_tasks', 'Theirs', 'task', 'manage');
		INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'admin' AND p.name = 'view_tasks';`)

	owners := `SELECT format('%s %s%s', t.name, u.username, sa.name) FROM tasks t LEFT JOIN users u ON u.id = t.owner_user_id LEFT JOIN service_accounts sa ON sa.id = t.owner_service_account_id ORDER BY t.name`
	names := `SELECT task_name FROM task_action_proposals ORDER BY id`
	links := `SELECT format('%s %s', task_id, run_id) FROM task_action_proposals ORDER BY id`
	up := migrateTo(t, pool, number)[number-1].UpSQL

	assert.Equal(t, []string{"Agent 1 alice", "Agent 2 team:bob", "Agent 3 alice", "Agent 4 carol", "Agent 5 ", "Agent 6 ci:deploy", "Agent 7 ", "Agent 8 ", "Agent 9 carol"}, lines(t, pool, owners), "the creator, else who it runs as, else who last saved it, and an account only where it saved what runs as it")
	assert.Equal(t, []string{
		"10000000-0000-0000-0000-000000000001 30000000-0000-0000-0000-000000000001",
		" ",
		"10000000-0000-0000-0000-000000000001 ",
	}, lines(t, pool, links), "a link to an agent or run that is gone is cleared and the change is kept")
	assert.Equal(t, []string{"Agent 1", "", "Agent 1"}, lines(t, pool, names))
	assert.Equal(t, []string{"view_tasks task Theirs admin", "manage_tasks task Theirs ", "read_tasks task Theirs "}, lines(t, pool, `
		SELECT format('%s %s %s %s', p.name, p.resource_type, p.description, r.name)
		  FROM permissions p LEFT JOIN role_permissions rp ON rp.permission_id = p.id LEFT JOIN roles r ON r.id = rp.role_id
		 WHERE p.name LIKE '%\_tasks' ORDER BY r.name NULLS LAST, p.name`), "permissions that were there keep their names and who has them")
	assert.Equal(t, []string{`{"summary": "kept"} kept [{"id": "t", "type": "team"}] held`}, lines(t, pool, `
		SELECT format('%s %s %s %s', r.result, s.output, b.approvers, m.outcome)
		  FROM task_runs r JOIN task_run_steps s ON s.run_id = r.id JOIN task_action_bindings b ON b.task_id = r.task_id JOIN task_trigger_matches m ON m.run_id = r.id
		 WHERE r.connection_id IS NULL AND r.connection_name = ''`))
	assert.Equal(t, []string{"/agents/", "9"}, append(
		lines(t, pool, `SELECT DISTINCT left(url_path, 8) FROM search_index WHERE type = 'task'`),
		lines(t, pool, `SELECT count::text FROM summary_counts WHERE dimension = 'entity_type' AND key = 'task'`)...), "search links to the agent's page")

	// A second run neither hands an agent whose owner is gone to someone else nor grants anything
	exec(t, pool, `DELETE FROM users WHERE username = 'alice'`)
	exec(t, pool, `UPDATE tasks SET owner_service_account_id = NULL`)
	exec(t, pool, up)
	assert.Equal(t, []string{"Agent 1 ", "Agent 2 team:bob", "Agent 3 ", "Agent 4 carol", "Agent 5 ", "Agent 6 ", "Agent 7 ", "Agent 8 ", "Agent 9 carol"}, lines(t, pool, owners))
	assert.Equal(t, []string{"1"}, lines(t, pool, `SELECT count(*)::text FROM role_permissions rp JOIN permissions p ON p.id = rp.permission_id WHERE p.name LIKE '%\_tasks'`))

	exec(t, pool, `DELETE FROM task_runs`)
	exec(t, pool, `DELETE FROM tasks`)
	assert.Equal(t, []string{" ", " ", " "}, lines(t, pool, links), "a change outlives the run and the agent that asked for it")
	assert.Equal(t, []string{"Agent 1", "", "Agent 1"}, lines(t, pool, names), "and still says which agent that was")
}

func TestAgentsMigrationRefusesAnOlderFormOfTheTables(t *testing.T) {
	file, err := filepath.Glob("migrations/*_agents.sql")
	require.NoError(t, err)
	require.Len(t, file, 1)
	raw, err := os.ReadFile(file[0])
	require.NoError(t, err)
	up, _, _ := strings.Cut(string(raw), "---- create above / drop below ----")
	ctx := context.Background()
	pool := priorAgentsDB(t)
	for name, older := range map[string]string{
		"catalogue events": `ALTER TABLE tasks ADD COLUMN events TEXT[] NOT NULL DEFAULT '{}'`,
		"alert":            `ALTER TABLE tasks RENAME COLUMN on_event TO alert`,
		"event origin":     `ALTER TABLE task_trigger_events RENAME COLUMN kind TO origin`,
		"webhooks":         `CREATE TABLE task_webhooks (task_id UUID PRIMARY KEY)`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, older)
			require.NoError(t, err)
			_, err = tx.Exec(ctx, up)
			require.ErrorContains(t, err, "upgrade to the previous release first")
		})
	}
}

// The equivalence test compares two databases that both ran this migration, so what it creates or replaces in both is checked here.
func TestAgentsMigrationRules(t *testing.T) {
	ctx := context.Background()
	for name, pool := range map[string]*pgxpool.Pool{"fresh": pgtest.EmptyDB(t), "prior": priorAgentsDB(t)} {
		t.Run(name, func(t *testing.T) {
			migrateTo(t, pool, agentsMigration(t))
			refused := func(constraint, sql string) {
				t.Helper()
				_, err := pool.Exec(ctx, sql)
				require.ErrorContains(t, err, constraint)
			}
			exec(t, pool, taskSQL("1", "u", "user:admin", "user:admin")+taskSQL("2", "u", "user:admin", "user:admin"))
			const first, second = "'10000000-0000-0000-0000-000000000001'", "'10000000-0000-0000-0000-000000000002'"

			refused("tasks_trigger_type_check", `UPDATE tasks SET trigger_type = 'alert'`)
			refused("tasks_run_as_type_check", `UPDATE tasks SET run_as_type = 'other'`)
			refused("tasks_concurrency_check", `UPDATE tasks SET concurrency = 'other'`)
			refused("tasks_queue_limit_check", `UPDATE tasks SET queue_limit = 0`)
			refused("tasks_queue_limit_check", `UPDATE tasks SET queue_limit = 51`)
			refused("tasks_name_key", `UPDATE tasks SET name = 'AGENT 1' WHERE id = `+second)

			run := func(task, status, by string) string {
				return `INSERT INTO task_runs (task_id, status, triggered_by, scheduled_for) VALUES (` + task + `, '` + status + `', '` + by + `', '2026-01-01')`
			}
			exec(t, pool, run(first, "running", "schedule"))
			refused("task_runs_slot_key", run(first, "pending", "once"))
			refused("task_runs_running_key", run(first, "running", "manual"))
			exec(t, pool, run(first, "pending", "manual"))
			refused("task_runs_pending_manual_key", run(first, "pending", "manual"))
			exec(t, pool, run(first, "pending", "event"))
			exec(t, pool, run(first, "pending", "event"))
			refused("task_runs_status_check", run(second, "other", "manual"))
			refused("task_runs_triggered_by_check", run(second, "pending", "alert"))

			bind := func(action, risk, reversibility, approvals string) string {
				return `INSERT INTO task_action_bindings (task_id, source, action, risk, reversibility, approvals, manifest_digest) VALUES (` + first + `, 's', '` + action + `', ` + risk + `, '` + reversibility + `', ` + approvals + `, 'd')`
			}
			exec(t, pool, bind("read", "0", "reversible", "0"))
			exec(t, pool, bind("scale", "2", "reversible", "0"))
			exec(t, pool, bind("delete", "3", "irreversible", "2"))
			refused("task_action_bindings_key", bind("read", "0", "reversible", "0"))
			refused("task_action_bindings_risk_check", bind("x", "4", "reversible", "2"))
			for _, b := range [][3]string{{"0", "reversible", "1"}, {"2", "irreversible", "0"}, {"3", "reversible", "0"}, {"3", "reversible", "1"}, {"1", "reversible", "9"}} {
				refused("task_action_bindings_approvals_check", bind("x", b[0], b[1], b[2]))
			}

			source := func(name, provider, endpoint string) string {
				return `INSERT INTO task_alert_sources (name, provider, endpoint_id, secret_sha256) VALUES ('` + name + `', '` + provider + `', '` + endpoint + `', 'x')`
			}
			for _, p := range []string{"alertmanager", "grafana", "datadog", "generic"} {
				exec(t, pool, source(p, p, p))
			}
			refused("task_alert_sources_provider_check", source("x", "other", "x"))
			refused("task_alert_sources_name_key", source("GRAFANA", "grafana", "x"))
			refused("task_alert_sources_endpoint_key", source("x", "grafana", "grafana"))
			signature := `INSERT INTO task_webhook_signatures (source_id, signature, expires_at) SELECT id, 's', NOW() FROM task_alert_sources WHERE name = 'generic'`
			exec(t, pool, signature)
			refused("task_webhook_signatures_pkey", signature)
			exec(t, pool, `DELETE FROM task_alert_sources WHERE name = 'generic'`)
			assert.Equal(t, []string{"0"}, lines(t, pool, `SELECT count(*)::text FROM task_webhook_signatures`))

			event := func(kind, fingerprint string) string {
				return `INSERT INTO task_trigger_events (kind, fingerprint, bucket, observed_at) VALUES ('` + kind + `', '` + fingerprint + `', '2026-01-01', NOW())`
			}
			for _, k := range []string{"catalogue", "pipelines", "plugin", "alert"} {
				exec(t, pool, event(k, k))
			}
			refused("task_trigger_events_kind_check", event("webhook", "x"))
			refused("task_trigger_events_key", event("alert", "plugin"))
			for _, o := range []string{"waiting", "failed"} {
				exec(t, pool, `INSERT INTO task_trigger_matches (event_id, task_id, target_key, outcome, next_try_at) SELECT id, `+first+`, '', '`+o+`', NOW() FROM task_trigger_events WHERE kind = 'alert' ON CONFLICT (event_id, task_id) DO UPDATE SET outcome = EXCLUDED.outcome`)
			}
			refused("task_trigger_matches_outcome_check", `INSERT INTO task_trigger_matches (event_id, task_id, target_key, outcome) SELECT id, `+first+`, 'k', 'other' FROM task_trigger_events LIMIT 1`)

			exec(t, pool, `INSERT INTO assets (id, name, mrn, type, created_by) VALUES ('mirror', 'Agent 1', 'mrn://agent/marmot/1', 'Agent', 'agents')`)
			exec(t, pool, `UPDATE tasks SET asset_id = 'mirror' WHERE id = `+first)
			refused("tasks_asset_key", `UPDATE tasks SET asset_id = 'mirror' WHERE id = `+second)
			refused("tasks_asset_id_fkey", `UPDATE tasks SET asset_id = 'gone' WHERE id = `+second)
			exec(t, pool, `DELETE FROM assets WHERE id = 'mirror'`)
			assert.Equal(t, []string{"2"}, lines(t, pool, `SELECT count(*)::text FROM tasks WHERE asset_id IS NULL`), "deleting the asset keeps the agent")

			exec(t, pool, `INSERT INTO users (username, name) VALUES ('dora', 'Dora')`)
			exec(t, pool, `UPDATE tasks SET owner_user_id = (SELECT id FROM users WHERE username = 'dora')`)
			exec(t, pool, `INSERT INTO task_drafts (user_id, input, expires_at) SELECT id, '{}', NOW() FROM users WHERE username = 'dora'`)
			exec(t, pool, `DELETE FROM users WHERE username = 'dora'`)
			assert.Equal(t, []string{"2 0"}, lines(t, pool, `SELECT format('%s %s', (SELECT count(*) FROM tasks WHERE owner_user_id IS NULL), (SELECT count(*) FROM task_drafts))`), "an agent outlives its owner and a draft does not")

			exec(t, pool, `INSERT INTO service_accounts (name) VALUES ('ci'); INSERT INTO users (username, name) VALUES ('fay', 'Fay')`)
			exec(t, pool, `UPDATE tasks SET owner_service_account_id = (SELECT id FROM service_accounts WHERE name = 'ci')`)
			refused("tasks_owner_check", `UPDATE tasks SET owner_user_id = (SELECT id FROM users WHERE username = 'fay') WHERE id = `+first)
			refused("tasks_owner_service_account_id_fkey", `UPDATE tasks SET owner_service_account_id = '99999999-0000-0000-0000-000000000009' WHERE id = `+first)
			exec(t, pool, `DELETE FROM service_accounts WHERE name = 'ci'`)
			assert.Equal(t, []string{"2"}, lines(t, pool, `SELECT count(*)::text FROM tasks WHERE owner_service_account_id IS NULL`), "an agent outlives the account that owned it")

			exec(t, pool, `UPDATE tasks SET draft_id = '99999999-0000-0000-0000-000000000001'`)
			exec(t, pool, `INSERT INTO users (username, name) VALUES ('erin', 'Erin'); INSERT INTO teams (name) VALUES ('On call')`)
			exec(t, pool, `UPDATE tasks SET reports_to_user_id = (SELECT id FROM users WHERE username = 'erin') WHERE id = `+first)
			exec(t, pool, `UPDATE tasks SET reports_to_team_id = (SELECT id FROM teams WHERE name = 'On call') WHERE id = `+second)
			refused("tasks_reports_to_check", `UPDATE tasks SET reports_to_team_id = (SELECT id FROM teams WHERE name = 'On call') WHERE id = `+first)
			refused("tasks_reports_to_user_id_fkey", `UPDATE tasks SET reports_to_user_id = '99999999-0000-0000-0000-000000000009' WHERE id = `+first)
			refused("tasks_reports_to_team_id_fkey", `UPDATE tasks SET reports_to_team_id = '99999999-0000-0000-0000-000000000009' WHERE id = `+second)
			reports := `SELECT format('%s %s', reports_to_user_id IS NOT NULL, reports_to_team_id IS NOT NULL) FROM tasks ORDER BY name`
			exec(t, pool, `DELETE FROM users WHERE username = 'erin'`)
			assert.Equal(t, []string{"f f", "f t"}, lines(t, pool, reports))
			exec(t, pool, `DELETE FROM teams WHERE name = 'On call'`)
			assert.Equal(t, []string{"f f", "f f"}, lines(t, pool, reports), "an agent outlives who it reports to")

			// Deleting an agent clears it from its changes, which keep its name, and leaves the append-only log as it was written
			exec(t, pool, `
				INSERT INTO task_action_proposals (id, task_id, task_name, run_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at)
				SELECT '00000000-0000-0000-0000-000000000001', task_id, 'Agent 1', id, 's', 'a', 1, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:1', 1, NOW() FROM task_runs WHERE task_id = `+first+` LIMIT 1;
				INSERT INTO task_action_events (seq, proposal_id, task_id, kind, body, prev_hash, hash, created_at) VALUES (1, '00000000-0000-0000-0000-000000000001', `+first+`, 'proposed', '{}', '', 'h', NOW())`)
			exec(t, pool, `DELETE FROM tasks WHERE id = `+first)
			assert.Equal(t, []string{"Agent 1 t t"}, lines(t, pool, `SELECT format('%s %s %s', task_name, task_id IS NULL, run_id IS NULL) FROM task_action_proposals`))
			assert.Equal(t, []string{"10000000-0000-0000-0000-000000000001"}, lines(t, pool, `SELECT task_id::text FROM task_action_events`))

			assert.Equal(t, []string{"admin manage_tasks tasks:manage", "admin read_tasks tasks:read", "admin view_tasks tasks:view", "user manage_tasks tasks:manage", "user view_tasks tasks:view"}, lines(t, pool, `
				SELECT format('%s %s %s:%s', r.name, p.name, p.resource_type, p.action)
				  FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id
				 WHERE p.resource_type = 'tasks' ORDER BY 1`))
		})
	}
}

// searchRows is everything search holds about agents, with xmin and ctid so that a row written again with the same values shows.
const searchRows = `
	SELECT format('%s %s %s', si.xmin, si.ctid, to_jsonb(si)) FROM search_index si WHERE type = 'task'
	UNION ALL SELECT format('%s %s %s', sc.xmin, sc.ctid, to_jsonb(sc)) FROM summary_counts sc
	ORDER BY 1`

func TestAgentsInTheSearchIndex(t *testing.T) {
	for name, pool := range map[string]*pgxpool.Pool{"fresh": pgtest.EmptyDB(t), "prior": priorAgentsDB(t)} {
		t.Run(name, func(t *testing.T) {
			migrateTo(t, pool, agentsMigration(t))
			exec(t, pool, taskSQL("1", "u", "user:admin", "user:admin"))
			const id = "10000000-0000-0000-0000-000000000001"
			found := func(word string) bool {
				t.Helper()
				return len(lines(t, pool, `SELECT entity_id FROM search_index WHERE type = 'task' AND search_text @@ websearch_to_tsquery('english', '`+word+`')`)) == 1
			}
			assert.Equal(t, []string{"Agent 1 | Say how many orders were refunded | /agents/" + id + ` | {"enabled": true, "trigger": "manual"} | user:admin`}, lines(t, pool, `
				SELECT concat_ws(' | ', name, description, url_path, metadata, created_by) FROM search_index WHERE type = 'task' AND entity_id = '`+id+`'`))
			assert.True(t, found("refunded"), "by its instructions")
			assert.True(t, found("finance"), "by its description")

			before := lines(t, pool, searchRows)
			require.NotEmpty(t, before)
			exec(t, pool, `
				INSERT INTO task_runs (id, task_id, triggered_by, status, started_at) VALUES ('30000000-0000-0000-0000-000000000001', '`+id+`', 'manual', 'running', NOW());
				INSERT INTO task_run_steps (run_id, seq, kind, summary, output) VALUES ('30000000-0000-0000-0000-000000000001', 1, 'query', 'wombat', 'wombat');
				UPDATE task_runs SET status = 'succeeded', outcome = 'completed', result = '{"summary": "wombat"}', finished_at = NOW() WHERE id = '30000000-0000-0000-0000-000000000001';
				UPDATE tasks SET next_run_at = NOW() + interval '1 day' WHERE id = '`+id+`';`)
			assert.Equal(t, before, lines(t, pool, searchRows), "a finished run changes nothing in search")
			assert.False(t, found("wombat"), "an answer is never searched")

			exec(t, pool, `UPDATE tasks SET name = 'Churn', enabled = false WHERE id = '`+id+`'`)
			assert.True(t, found("churn"), "by its new name")
			assert.Equal(t, []string{"false"}, lines(t, pool, `SELECT metadata->>'enabled' FROM search_index WHERE type = 'task'`))
			count := `SELECT count::text FROM summary_counts WHERE dimension = 'entity_type' AND key = 'task'`
			assert.Equal(t, []string{"1"}, lines(t, pool, count))
			exec(t, pool, `DELETE FROM tasks`)
			assert.False(t, found("churn"))
			assert.Equal(t, []string{"0"}, lines(t, pool, count))
		})
	}
}

func TestAgentsMigrationLeavesARemovedGrantRemoved(t *testing.T) {
	number := agentsMigration(t)
	pool := pgtest.EmptyDB(t)
	up := migrateTo(t, pool, number)[number-1].UpSQL
	exec(t, pool, `DELETE FROM role_permissions rp USING roles r, permissions p WHERE r.id = rp.role_id AND p.id = rp.permission_id AND r.name = 'user' AND p.name = 'manage_tasks'`)
	exec(t, pool, up)
	assert.Equal(t, []string{"user view_tasks"}, lines(t, pool, `
		SELECT format('%s %s', r.name, p.name) FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id
		 WHERE r.name = 'user' AND p.resource_type = 'tasks'`))
}

func TestAgentsMigrationDownRemovesOnlyItsOwn(t *testing.T) {
	number := agentsMigration(t)
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	before := catalog(t, pool)
	migrateTo(t, pool, number)
	exec(t, pool, taskSQL("1", "u", "user:admin", "user:admin")+`
		INSERT INTO task_runs (task_id, triggered_by) SELECT id, 'manual' FROM tasks;
		INSERT INTO task_action_proposals (task_id, run_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at)
		SELECT task_id, id, 's', 'a', 1, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:1', 1, NOW() FROM task_runs;`)
	migrateTo(t, pool, number-1)
	requireSameCatalog(t, before, catalog(t, pool), "down leaves the schema as it was before")
	assert.Equal(t, []string{"0 0 1"}, lines(t, pool, `
		SELECT format('%s %s %s', (SELECT count(*) FROM search_index WHERE type = 'task'), (SELECT count(*) FROM summary_counts WHERE key = 'task'), (SELECT count(*) FROM task_action_proposals))`), "agents leave search and the changes they made stay on record")
}
