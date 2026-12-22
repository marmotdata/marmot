package postgres_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// toolActionsMigration is the number of the migration that creates the action tables, found by its name so that renumbering it changes nothing here.
func toolActionsMigration(t *testing.T) int32 {
	t.Helper()
	found, err := filepath.Glob("migrations/*_tool_actions.sql")
	require.NoError(t, err)
	require.Len(t, found, 1)
	number, _, _ := strings.Cut(filepath.Base(found[0]), "_")
	n, err := strconv.ParseInt(number, 10, 32)
	require.NoError(t, err)
	return int32(n)
}

// priorToolActionsDB is a database one migration short of the action tables' that already has them.
func priorToolActionsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, toolActionsMigration(t)-1)
	fixture, err := os.ReadFile("testdata/prior_tool_actions_schema.sql")
	require.NoError(t, err)
	exec(t, pool, string(fixture))
	return pool
}

func TestToolActionsMigrationMatchesAFreshDatabase(t *testing.T) {
	number := toolActionsMigration(t)
	fresh, prior := pgtest.EmptyDB(t), priorToolActionsDB(t)

	up := migrateTo(t, fresh, number)[number-1].UpSQL
	want := catalog(t, fresh)
	migrateTo(t, prior, number)
	// Refused if a foreign key still pointed at them
	exec(t, prior, `DROP TABLE task_runs, tasks`)
	requireSameCatalog(t, want, catalog(t, prior), "a database that already had the tables ends as a fresh one does")

	exec(t, fresh, up)
	requireSameCatalog(t, want, catalog(t, fresh), "running the migration again on a fresh database changes nothing")
	exec(t, prior, up)
	requireSameCatalog(t, want, catalog(t, prior), "running the migration again on a database that already had the tables changes nothing")

	migrateTo(t, fresh, 0)
	migrateTo(t, prior, 0)
	requireSameCatalog(t, catalog(t, fresh), catalog(t, prior), "both are the same after every later migration")
}

const insertAction = `INSERT INTO task_action_proposals (id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at, status, undo_of)
	VALUES ('%s', 's', 'a', %d, '%s', 'd', 'user', 'u', 'user:u', 'chat_turn:1', %d, NOW(), '%s', %s)`

func actionID(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }

func TestToolActionsMigrationKeepsWhatADatabaseHolds(t *testing.T) {
	ctx := context.Background()
	pool := priorToolActionsDB(t)
	exec(t, pool, `
		INSERT INTO tasks (id, name) VALUES ('10000000-0000-0000-0000-000000000001', 'On-call');
		INSERT INTO task_action_proposals (id, task_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at, status, undo_of, reason, approvers)
		VALUES ('00000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000001', 's', 'scale', 2, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:1', 0, NOW(), 'undone', NULL, 'the model said so', '[{"type":"team","id":"t"}]'),
		       ('00000000-0000-0000-0000-000000000002', '10000000-0000-0000-0000-000000000001', 's', 'scale', 2, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:1', 1, NOW(), 'succeeded', '00000000-0000-0000-0000-000000000001', 'Undo of scale', '[]');
		INSERT INTO task_action_approvals (proposal_id, user_id, username, digest, authenticated_at)
		VALUES ('00000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000001', 'alice', 'x', NOW());
		INSERT INTO task_action_events (seq, kind, body, prev_hash, hash, created_at) VALUES (1, 'proposed', '{}', 'a', 'b', NOW());
		UPDATE task_action_settings SET actions_paused = true, reason = 'incident';`)

	migrateTo(t, pool, toolActionsMigration(t))

	var paused bool
	var approvals, events int
	var first, second string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT (SELECT actions_paused AND reason = 'incident' FROM task_action_settings),
		       (SELECT count(*) FROM task_action_approvals), (SELECT count(*) FROM task_action_events),
		       (SELECT format('%s %s %s %s %s', task_id, reason_by, approval_rule, planned_approvers, approvers) FROM task_action_proposals WHERE undo_of IS NULL),
		       (SELECT format('%s %s %s', task_id, reason_by, task_name) FROM task_action_proposals WHERE undo_of IS NOT NULL)`).Scan(&paused, &approvals, &events, &first, &second))
	assert.True(t, paused, "a pause outlives the upgrade")
	assert.Equal(t, 1, approvals)
	assert.Equal(t, 1, events)
	assert.Equal(t, `10000000-0000-0000-0000-000000000001 model earlier [] [{"id": "t", "type": "team"}]`, first)
	assert.Equal(t, `10000000-0000-0000-0000-000000000001 marmot On-call`, second)

	exec(t, pool, `DELETE FROM tasks`)
	var left int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM task_action_proposals`).Scan(&left))
	assert.Equal(t, 2, left, "the record outlives its task")
}

// The index a database had before let an undo follow one that may have run. Bringing it up to date keeps one of them linked and does not fail.
func TestToolActionsMigrationTakesADatabaseThatUndidTwice(t *testing.T) {
	pool := priorToolActionsDB(t)
	exec(t, pool, `INSERT INTO tasks (id, name) VALUES ('10000000-0000-0000-0000-000000000001', 'On-call')`)
	for i, status := range []string{"undone", "failed", "failed", "succeeded"} {
		undoOf := "NULL"
		if i > 0 {
			undoOf = "'" + actionID(1) + "'"
		}
		exec(t, pool, strings.Replace(strings.Replace(fmt.Sprintf(insertAction, actionID(i+1), 1, "reversible", 1, status, undoOf), "(id,", "(task_id, error_code, id,", 1),
			"VALUES (", "VALUES ('10000000-0000-0000-0000-000000000001', 'outcome_unknown', ", 1))
	}
	migrateTo(t, pool, toolActionsMigration(t))
	var linked string
	var marmots int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT (SELECT string_agg(id::text, ',') FROM task_action_proposals WHERE undo_of IS NOT NULL), (SELECT count(*) FROM task_action_proposals WHERE reason_by = 'marmot')`).Scan(&linked, &marmots))
	assert.Equal(t, actionID(4), linked, "the one that ran")
	assert.Equal(t, 3, marmots)
}

// The equivalence test compares two databases that both ran this migration, so what it creates in both is checked here.
func TestToolActionsMigrationRules(t *testing.T) {
	ctx := context.Background()
	for name, pool := range map[string]*pgxpool.Pool{"fresh": pgtest.EmptyDB(t), "prior": priorToolActionsDB(t)} {
		t.Run(name, func(t *testing.T) {
			migrateTo(t, pool, toolActionsMigration(t))
			refused := func(constraint, sql string) {
				t.Helper()
				_, err := pool.Exec(ctx, sql)
				require.ErrorContains(t, err, constraint)
			}
			n := 0
			insert := func(risk int, reversibility string, approvals int, status, undoOf string) string {
				n++
				return fmt.Sprintf(insertAction, actionID(n), risk, reversibility, approvals, status, undoOf)
			}
			exec(t, pool, insert(1, "reversible", 0, "pending", "NULL"))
			exec(t, pool, insert(3, "irreversible", 2, "pending", "NULL"))
			refused("approvals_check", insert(2, "reversible", 0, "pending", "NULL"))
			refused("approvals_check", insert(1, "irreversible", 0, "pending", "NULL"))
			refused("approvals_check", insert(1, "self_healing", 0, "pending", "NULL"))
			refused("approvals_check", insert(3, "reversible", 0, "pending", "NULL"))
			refused("approvals_check", insert(3, "reversible", 1, "pending", "NULL"))
			refused("status_check", insert(1, "reversible", 1, "other", "NULL"))

			of := "'" + actionID(1) + "'"
			exec(t, pool, insert(1, "reversible", 1, "rejected", of))
			exec(t, pool, insert(1, "reversible", 1, "pending", of))
			refused("undo_key", insert(1, "reversible", 1, "pending", of))
			for _, code := range []string{"outcome_unknown", "receipt_unverified", "interrupted"} {
				exec(t, pool, `UPDATE task_action_proposals SET status = 'failed', error_code = '`+code+`' WHERE undo_of IS NOT NULL AND status <> 'rejected'`)
				refused("undo_key", insert(1, "reversible", 1, "pending", of))
			}
			exec(t, pool, `UPDATE task_action_proposals SET error_code = 'failed' WHERE undo_of IS NOT NULL`)
			exec(t, pool, insert(1, "reversible", 1, "pending", of))

			exec(t, pool, `INSERT INTO task_action_events (seq, kind, body, prev_hash, hash, created_at) VALUES (1, 'x', '{}', 'a', 'b', NOW())`)
			refused("append-only", `UPDATE task_action_events SET kind = 'y'`)
			refused("append-only", `DELETE FROM task_action_events`)
			refused("append-only", `TRUNCATE task_action_events`)
			refused("task_action_settings_single", `INSERT INTO task_action_settings (id) VALUES (false)`)

			var settings int
			var grants string
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT (SELECT count(*) FROM task_action_settings WHERE NOT actions_paused),
				       (SELECT string_agg(r.name || ' ' || p.name || ' ' || p.resource_type || ':' || p.action, ', ' ORDER BY r.name, p.name)
				          FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id WHERE p.resource_type = 'tool')`).Scan(&settings, &grants))
			assert.Equal(t, 1, settings)
			assert.Equal(t, "admin approve_tools tool:approve, admin manage_tools tool:manage, admin use_tools tool:use, user approve_tools tool:approve, user use_tools tool:use", grants)
		})
	}
}

func TestToolActionsMigrationLeavesARemovedGrantRemoved(t *testing.T) {
	number := toolActionsMigration(t)
	pool := pgtest.EmptyDB(t)
	up := migrateTo(t, pool, number)[number-1].UpSQL
	exec(t, pool, `DELETE FROM role_permissions rp USING roles r, permissions p WHERE r.id = rp.role_id AND p.id = rp.permission_id AND r.name = 'user' AND p.name = 'approve_tools'`)
	exec(t, pool, up)
	var grants int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT count(*) FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id
		 WHERE r.name = 'user' AND p.name = 'approve_tools'`).Scan(&grants))
	assert.Zero(t, grants)
}

func TestToolActionsMigrationDownRemovesOnlyItsOwn(t *testing.T) {
	number := toolActionsMigration(t)
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	before := catalog(t, pool)
	migrateTo(t, pool, number)
	exec(t, pool, fmt.Sprintf(insertAction, actionID(1), 1, "reversible", 1, "undone", "NULL"))
	exec(t, pool, fmt.Sprintf(insertAction, actionID(2), 1, "reversible", 1, "succeeded", "'"+actionID(1)+"'"))
	exec(t, pool, `INSERT INTO task_action_events (seq, kind, body, prev_hash, hash, created_at) VALUES (1, 'x', '{}', 'a', 'b', NOW())`)
	migrateTo(t, pool, number-1)
	requireSameCatalog(t, before, catalog(t, pool), "down leaves the schema as it was before")
}
