package postgres_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// chatMigration is the number of the migration that creates the chat tables, found by its name so that renumbering it changes nothing here.
func chatMigration(t *testing.T) int32 {
	t.Helper()
	found, err := filepath.Glob("migrations/*_chat.sql")
	require.NoError(t, err)
	require.Len(t, found, 1)
	number, _, _ := strings.Cut(filepath.Base(found[0]), "_")
	n, err := strconv.ParseInt(number, 10, 32)
	require.NoError(t, err)
	return int32(n)
}

// priorChatDB is a database one migration short of the chat one that already has the tables it shares.
func priorChatDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, chatMigration(t)-1)
	fixture, err := os.ReadFile("testdata/prior_chat_schema.sql")
	require.NoError(t, err)
	exec(t, pool, string(fixture))
	return pool
}

// chatCatalog is catalog without what differs on purpose: a database that kept bots' credentials in a table of its own keeps it, and its channels go on referring to that.
func chatCatalog(t *testing.T, pool *pgxpool.Pool) map[string][]string {
	t.Helper()
	out := catalog(t, pool)
	for name := range out {
		out[name] = slices.DeleteFunc(out[name], func(line string) bool {
			return strings.HasPrefix(line, "chat_destinations chat_destinations_connection_id_fkey ") || strings.HasPrefix(line, "connections ") ||
				strings.HasPrefix(line, "connections.") || strings.Contains(line, " connections persistence=") || strings.Contains(line, " connections_pkey ")
		})
	}
	return out
}

func TestChatMigrationMatchesAFreshDatabase(t *testing.T) {
	number := chatMigration(t)
	fresh, prior := pgtest.EmptyDB(t), priorChatDB(t)

	up := migrateTo(t, fresh, number)[number-1].UpSQL
	want := chatCatalog(t, fresh)
	migrateTo(t, prior, number)
	requireSameCatalog(t, want, chatCatalog(t, prior), "a database that already had the tables ends as a fresh one does")
	const reference = `SELECT confrelid::regclass::text FROM pg_constraint WHERE conname = 'chat_destinations_connection_id_fkey'`
	assert.Equal(t, []string{"chat_connections"}, lines(t, fresh, reference))
	assert.Equal(t, []string{"connections"}, lines(t, prior, reference), "channels that were there keep the bots they were set up with")

	exec(t, fresh, up)
	requireSameCatalog(t, want, chatCatalog(t, fresh), "running the migration again on a fresh database changes nothing")
	exec(t, prior, up)
	requireSameCatalog(t, want, chatCatalog(t, prior), "running the migration again on a database that already had the tables changes nothing")

	migrateTo(t, fresh, 0)
	migrateTo(t, prior, 0)
	requireSameCatalog(t, chatCatalog(t, fresh), chatCatalog(t, prior), "both are the same after every later migration")
}

const chatPeople = `
	INSERT INTO users (id, username, name) VALUES
		('20000000-0000-0000-0000-000000000001', 'alice', 'Alice'), ('20000000-0000-0000-0000-000000000002', 'bob', 'Bob');
	INSERT INTO teams (id, name) VALUES ('60000000-0000-0000-0000-000000000001', 'Data'), ('60000000-0000-0000-0000-000000000002', 'Finance');`

func TestChatMigrationKeepsWhatADatabaseHolds(t *testing.T) {
	number := chatMigration(t)
	pool := priorChatDB(t)
	exec(t, pool, chatPeople+`
		INSERT INTO connections (id) VALUES ('conn_1');
		INSERT INTO chat_destinations (id, team_id, provider, connection_id, channel_id, channel_name, events, task_ids, include_results, enabled, owner_id, created_by) VALUES
			('70000000-0000-0000-0000-000000000001', '60000000-0000-0000-0000-000000000001', 'discord', 'conn_1', '111111', 'ops', '{task_result}', '{10000000-0000-0000-0000-000000000001}', true, false, '20000000-0000-0000-0000-000000000001', 'alice'),
			('70000000-0000-0000-0000-000000000002', '60000000-0000-0000-0000-000000000002', 'discord', 'conn_1', '111111', 'ops', '{task_run_failed}', '{}', false, true, NULL, '');
		INSERT INTO chat_account_links (id, user_id, provider, workspace_id, external_user_id, external_name) VALUES ('80000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 'slack', 'T1', 'U1', 'al');
		INSERT INTO chat_link_codes (code_sha256, user_id, provider, expires_at) VALUES ('\x01', '20000000-0000-0000-0000-000000000001', 'slack', NOW());
		INSERT INTO chat_link_events (user_id, action, method, provider, workspace_id, external_user_id) VALUES ('20000000-0000-0000-0000-000000000001', 'linked', 'sign_in', 'slack', 'T1', 'U1');
		INSERT INTO task_action_proposals (id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at)
		VALUES ('00000000-0000-0000-0000-000000000001', 's', 'a', 1, 'reversible', 'd', 'user', 'u', 'user:u', 'task_run:1', 1, NOW());
		INSERT INTO chat_proposal_claims (proposal_id, user_id, provider) VALUES ('00000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 'slack');
		INSERT INTO assistant_conversations (user_id, nonce) VALUES ('20000000-0000-0000-0000-000000000001', 'n');`+
		taskSQL("1", "u", "user:alice", "user:alice")+`
		UPDATE tasks SET reports_to_team_id = '60000000-0000-0000-0000-000000000001';`)
	up := migrateTo(t, pool, number)[number-1].UpSQL
	for _, run := range []string{"once", "twice"} {
		if run == "twice" {
			exec(t, pool, up)
		}
		assert.Equal(t, []string{
			"60000000-0000-0000-0000-000000000001 conn_1 111111 {task_result} {10000000-0000-0000-0000-000000000001} t f 20000000-0000-0000-0000-000000000001 f",
			"60000000-0000-0000-0000-000000000002 conn_1 111111 {task_run_failed} {} f t  f",
		}, lines(t, pool, `SELECT format('%s %s %s %s %s %s %s %s %s', team_id, connection_id, channel_id, events, task_ids, include_results, enabled, owner_id, answers) FROM chat_destinations ORDER BY id`), "two teams may both post to a channel that answers for neither")
		assert.Equal(t, []string{"slack T1 U1 al"}, lines(t, pool, `SELECT format('%s %s %s %s', provider, workspace_id, external_user_id, external_name) FROM chat_account_links`))
		assert.Equal(t, []string{"1 1 1"}, lines(t, pool, `SELECT format('%s %s %s', (SELECT count(*) FROM chat_link_codes), (SELECT count(*) FROM chat_link_events WHERE actor_user_id IS NULL AND method = 'sign_in'), (SELECT count(*) FROM chat_proposal_claims))`))
		assert.Equal(t, []string{""}, lines(t, pool, `SELECT surface FROM assistant_conversations`))
		assert.Equal(t, []string{"60000000-0000-0000-0000-000000000001 "}, lines(t, pool, `SELECT format('%s %s', reports_to_team_id, reports_to_chat_destination_id) FROM tasks`))
	}
	// The channels that were there keep working, one of them now answering, and a new platform is taken
	exec(t, pool, `INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, events) VALUES ('60000000-0000-0000-0000-000000000001', 'telegram', 'conn_1', '-1001', '{}');
		UPDATE chat_destinations SET answers = true WHERE id = '70000000-0000-0000-0000-000000000001'`)
}

func TestChatMigrationRules(t *testing.T) {
	ctx := context.Background()
	for name, pool := range map[string]*pgxpool.Pool{"fresh": pgtest.EmptyDB(t), "prior": priorChatDB(t)} {
		t.Run(name, func(t *testing.T) {
			migrateTo(t, pool, chatMigration(t))
			refused := func(constraint, sql string) {
				t.Helper()
				_, err := pool.Exec(ctx, sql)
				require.ErrorContains(t, err, constraint)
			}
			if name == "prior" {
				exec(t, pool, `INSERT INTO connections (id) VALUES ('c1')`)
			}
			exec(t, pool, chatPeople+taskSQL("1", "u", "user:alice", "user:alice")+`
				INSERT INTO chat_connections (id, provider, name, workspace_id, bot_token_encrypted) VALUES ('c1', 'slack', 'Work', 'T1', 'sealed');`)

			refused("chat_connections_workspace_key", `INSERT INTO chat_connections (id, provider, name, workspace_id) VALUES ('c2', 'slack', 'Again', 'T1')`)
			refused("chat_connections_provided_check", `UPDATE chat_connections SET provided = true`)
			exec(t, pool, `UPDATE chat_connections SET provided = true, bot_token_encrypted = NULL`)

			channel := func(id, team, channel, answers string) string {
				return `INSERT INTO chat_destinations (id, team_id, provider, connection_id, channel_id, events, answers) VALUES ('70000000-0000-0000-0000-00000000000` + id + `', '60000000-0000-0000-0000-00000000000` + team + `', 'slack', 'c1', '` + channel + `', '{}', ` + answers + `)`
			}
			exec(t, pool, channel("1", "1", "C1", "true"))
			exec(t, pool, channel("2", "2", "C1", "false"))
			refused("chat_destinations_answers_key", `UPDATE chat_destinations SET answers = true`)
			refused("chat_destinations_channel_key", channel("3", "1", "C1", "false"))

			exec(t, pool, `UPDATE tasks SET reports_to_chat_destination_id = '70000000-0000-0000-0000-000000000001'`)
			refused("tasks_reports_to_check", `UPDATE tasks SET reports_to_team_id = '60000000-0000-0000-0000-000000000001'`)
			refused("tasks_reports_to_check", `UPDATE tasks SET reports_to_user_id = '20000000-0000-0000-0000-000000000001'`)
			exec(t, pool, `DELETE FROM chat_destinations WHERE channel_id = 'C1'`)
			assert.Equal(t, []string{""}, lines(t, pool, `SELECT format('%s', reports_to_chat_destination_id) FROM tasks`), "an agent whose channel is removed reports to nobody")

			exec(t, pool, `INSERT INTO chat_link_events (user_id, action, method, provider, workspace_id, external_user_id) VALUES ('20000000-0000-0000-0000-000000000001', 'unlinked', 'admin', 'slack', 'T1', 'U1');
				INSERT INTO chat_connection_events (connection_id, provider, workspace_id, action) VALUES ('c1', 'slack', 'T1', 'connected')`)
			for _, table := range []string{"chat_link_events", "chat_connection_events"} {
				for _, change := range []string{"DELETE FROM " + table, "UPDATE " + table + " SET workspace_id = 'T2'", "TRUNCATE " + table} {
					refused(table+" is append-only", change)
				}
			}

			exec(t, pool, `INSERT INTO chat_listener (holder, expires_at) VALUES ('a', NOW())`)
			refused("chat_listener_pkey", `INSERT INTO chat_listener (holder, expires_at) VALUES ('b', NOW())`)
			refused("chat_listener_single", `INSERT INTO chat_listener (id, holder, expires_at) VALUES (false, 'b', NOW())`)

			exec(t, pool, `INSERT INTO assistant_conversations (id, user_id, nonce, surface) VALUES ('90000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 'n', 'slack');
				INSERT INTO chat_threads (connection_id, channel_id, thread_key, user_id, conversation_id, audience_team_id) VALUES
					('c1', 'C1', '1.2', '20000000-0000-0000-0000-000000000001', '90000000-0000-0000-0000-000000000001', '60000000-0000-0000-0000-000000000001'),
					('c1', 'C1', '1.2', '20000000-0000-0000-0000-000000000002', NULL, NULL);
				INSERT INTO chat_posts (connection_id, channel_id, message_id, thread_id, kind) SELECT 'c1', 'C1', '1.3', id, 'answer' FROM chat_threads WHERE conversation_id IS NOT NULL;`)
			refused("chat_threads_key", `INSERT INTO chat_threads (connection_id, channel_id, thread_key, user_id) VALUES ('c1', 'C1', '1.2', '20000000-0000-0000-0000-000000000002')`)
			exec(t, pool, `DELETE FROM teams WHERE id = '60000000-0000-0000-0000-000000000001'`)
			assert.Equal(t, []string{"1 0 1"}, lines(t, pool, `SELECT format('%s %s %s', (SELECT count(*) FROM chat_threads), (SELECT count(*) FROM chat_posts), (SELECT count(*) FROM assistant_conversations))`), "a channel's thread goes with its team instead of reading as a direct message, and the conversation stays with its person")

			assert.Equal(t, []string{"admin link_chat", "admin manage_chat", "user link_chat"}, lines(t, pool, `
				SELECT format('%s %s', r.name, p.name) FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id
				 WHERE p.resource_type = 'chat' ORDER BY 1`))
		})
	}
}

func TestChatMigrationLeavesARemovedGrantRemoved(t *testing.T) {
	number := chatMigration(t)
	pool := pgtest.EmptyDB(t)
	up := migrateTo(t, pool, number)[number-1].UpSQL
	exec(t, pool, `DELETE FROM role_permissions rp USING roles r, permissions p WHERE r.id = rp.role_id AND p.id = rp.permission_id AND r.name = 'user' AND p.name = 'link_chat'`)
	exec(t, pool, up)
	assert.Equal(t, []string{"admin"}, lines(t, pool, `
		SELECT r.name FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id WHERE p.name = 'link_chat'`))
}

func TestChatMigrationDownRemovesOnlyItsOwn(t *testing.T) {
	number := chatMigration(t)
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	before := catalog(t, pool)
	migrateTo(t, pool, number)
	exec(t, pool, chatPeople+taskSQL("1", "u", "user:alice", "user:alice")+`
		INSERT INTO chat_connections (id, provider, name, workspace_id) VALUES ('c1', 'slack', 'Work', 'T1');
		INSERT INTO chat_connection_events (connection_id, provider, workspace_id, action) VALUES ('c1', 'slack', 'T1', 'connected');
		INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, events) VALUES ('60000000-0000-0000-0000-000000000001', 'slack', 'c1', 'C1', '{}');
		UPDATE tasks SET reports_to_chat_destination_id = (SELECT id FROM chat_destinations);
		INSERT INTO assistant_conversations (user_id, nonce, surface) VALUES ('20000000-0000-0000-0000-000000000001', 'n', 'slack');`)
	migrateTo(t, pool, number-1)
	requireSameCatalog(t, before, catalog(t, pool), "down leaves the schema as it was before")
	assert.Equal(t, []string{"1 1"}, lines(t, pool, `SELECT format('%s %s', (SELECT count(*) FROM tasks), (SELECT count(*) FROM assistant_conversations))`), "agents and conversations stay")
}
