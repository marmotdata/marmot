package postgres_test

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/tern/v2/migrate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const assistantMigration = 109

// catalogQueries read back every part of the public schema a migration can set, each as one line of text per object. They use the server's own definitions rather than pg_dump, which refuses a server newer than itself and is often not installed.
var catalogQueries = map[string]string{
	"relations": `
		SELECT format('%s %s persistence=%s rls=%s/%s options=%s acl=%s comment=%s', c.relkind, c.relname, c.relpersistence, c.relrowsecurity, c.relforcerowsecurity, c.reloptions, c.relacl, obj_description(c.oid, 'pg_class'))
		  FROM pg_class c
		 WHERE c.relnamespace = 'public'::regnamespace`,
	"columns": `
		SELECT format('%s.%s #%s %s notnull=%s default=%s identity=%s generated=%s collation=%s storage=%s acl=%s comment=%s', c.relname, a.attname,
		              row_number() OVER (PARTITION BY c.oid ORDER BY a.attnum), format_type(a.atttypid, a.atttypmod), a.attnotnull,
		              pg_get_expr(d.adbin, d.adrelid), a.attidentity, a.attgenerated, a.attcollation::regcollation, a.attstorage, a.attacl, col_description(c.oid, a.attnum))
		  FROM pg_attribute a
		  JOIN pg_class c ON c.oid = a.attrelid
		  LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		 WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p', 'v', 'm') AND a.attnum > 0 AND NOT a.attisdropped`,
	"constraints": `
		SELECT format('%s %s %s validated=%s', conrelid::regclass, conname, pg_get_constraintdef(oid), convalidated)
		  FROM pg_constraint
		 WHERE connamespace = 'public'::regnamespace`,
	"indexes": `
		SELECT format('%s valid=%s', pg_get_indexdef(i.indexrelid), i.indisvalid)
		  FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		 WHERE c.relnamespace = 'public'::regnamespace`,
	"sequences": `
		SELECT format('%s %s start=%s min=%s max=%s increment=%s cycle=%s cache=%s owner=%s', s.seqrelid::regclass, s.seqtypid::regtype, s.seqstart, s.seqmin, s.seqmax, s.seqincrement, s.seqcycle, s.seqcache,
		              (SELECT format('%s.%s', d.refobjid::regclass, a.attname) FROM pg_depend d JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
		                WHERE d.classid = 'pg_class'::regclass AND d.objid = s.seqrelid AND d.deptype IN ('a', 'i')))
		  FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid
		 WHERE c.relnamespace = 'public'::regnamespace`,
	"triggers": `
		SELECT format('%s enabled=%s', pg_get_triggerdef(t.oid), t.tgenabled)
		  FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		 WHERE c.relnamespace = 'public'::regnamespace AND NOT t.tgisinternal`,
	"functions": `
		SELECT format('%s acl=%s', pg_get_functiondef(p.oid), p.proacl)
		  FROM pg_proc p
		 WHERE p.pronamespace = 'public'::regnamespace AND p.prokind IN ('f', 'p')`,
	"permissions": `
		SELECT format('%s %s:%s %s', name, resource_type, action, description) FROM permissions`,
	"grants": `
		SELECT format('%s %s', r.name, p.name)
		  FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id`,
}

// catalog returns what each of catalogQueries finds, sorted.
func catalog(t *testing.T, pool *pgxpool.Pool) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for name, query := range catalogQueries {
		rows, err := pool.Query(context.Background(), query)
		require.NoError(t, err, name)
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err, name)
		require.NotEmpty(t, lines, name)
		slices.Sort(lines)
		out[name] = lines
	}
	return out
}

func requireSameCatalog(t *testing.T, want, got map[string][]string, msg string) {
	t.Helper()
	same := true
	for name := range catalogQueries {
		same = assert.Equal(t, want[name], got[name], "%s: %s", msg, name) && same
	}
	if !same {
		t.FailNow()
	}
}

// migrateTo runs the migrations up or down to version, or to the last one when version is 0, and returns them.
func migrateTo(t *testing.T, pool *pgxpool.Pool, version int32) []*migrate.Migration {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	m, err := migrate.NewMigrator(ctx, conn.Conn(), "public.schema_version")
	require.NoError(t, err)
	require.NoError(t, m.LoadMigrations(os.DirFS("migrations")))
	if version == 0 {
		require.NoError(t, m.Migrate(ctx))
	} else {
		require.NoError(t, m.MigrateTo(ctx, version))
	}
	return m.Migrations
}

// priorDB is a database one migration short of the assistant's that already has its tables.
func priorDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, assistantMigration-1)
	fixture, err := os.ReadFile("testdata/prior_assistant_schema.sql")
	require.NoError(t, err)
	exec(t, pool, string(fixture))
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), sql)
	require.NoError(t, err)
}

func TestAssistantMigrationMatchesAFreshDatabase(t *testing.T) {
	fresh, prior := pgtest.EmptyDB(t), priorDB(t)

	up := migrateTo(t, fresh, assistantMigration)[assistantMigration-1].UpSQL
	want := catalog(t, fresh)
	migrateTo(t, prior, assistantMigration)
	requireSameCatalog(t, want, catalog(t, prior), "a database that already had the tables ends as a fresh one does")

	exec(t, fresh, up)
	requireSameCatalog(t, want, catalog(t, fresh), "running the migration again on a fresh database changes nothing")
	exec(t, prior, up)
	requireSameCatalog(t, want, catalog(t, prior), "running the migration again on a database that already had the tables changes nothing")

	migrateTo(t, fresh, 0)
	migrateTo(t, prior, 0)
	requireSameCatalog(t, catalog(t, fresh), catalog(t, prior), "both are the same after every later migration")
}

func TestAssistantMigrationKeepsWhatADatabaseHolds(t *testing.T) {
	ctx := context.Background()
	pool := priorDB(t)
	exec(t, pool, `
		INSERT INTO assistant_conversations (id, user_id, title, nonce)
		SELECT '00000000-0000-0000-0000-000000000001', id, 'Orders', 'n' FROM users WHERE username = 'admin';
		INSERT INTO assistant_messages (conversation_id, role, body)
		SELECT '00000000-0000-0000-0000-000000000001', role, '{}' FROM unnest(ARRAY['user', 'assistant', 'step', 'action', 'navigate', 'items', 'query', 'error']) role;
		INSERT INTO assistant_turns (user_id, model) SELECT id, 'm' FROM users WHERE username = 'admin';
		INSERT INTO assistant_events (user_id, kind) SELECT id, 'call' FROM users WHERE username = 'admin';
		DELETE FROM role_permissions rp USING roles r, permissions p
		 WHERE r.id = rp.role_id AND p.id = rp.permission_id AND r.name = 'user' AND p.name = 'use_assistant';`)

	migrateTo(t, pool, assistantMigration)

	var conversations, messages, turns, events, grants int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM assistant_conversations WHERE title = 'Orders'),
		       (SELECT count(*) FROM assistant_messages),
		       (SELECT count(*) FROM assistant_turns WHERE connection_id IS NULL AND connection_name = ''),
		       (SELECT count(*) FROM assistant_events),
		       (SELECT count(*) FROM role_permissions rp JOIN roles r ON r.id = rp.role_id JOIN permissions p ON p.id = rp.permission_id
		         WHERE r.name = 'user' AND p.name = 'use_assistant')`).Scan(&conversations, &messages, &turns, &events, &grants))
	assert.Equal(t, 1, conversations)
	assert.Equal(t, 8, messages)
	assert.Equal(t, 1, turns)
	assert.Equal(t, 1, events)
	assert.Zero(t, grants, "a grant an admin removed stays removed")

	exec(t, pool, `INSERT INTO assistant_messages (conversation_id, role, body) VALUES ('00000000-0000-0000-0000-000000000001', 'notice', '{}')`)
	_, err := pool.Exec(ctx, `INSERT INTO assistant_messages (conversation_id, role, body) VALUES ('00000000-0000-0000-0000-000000000001', 'other', '{}')`)
	require.ErrorContains(t, err, "assistant_messages_role_check")
	for _, sql := range []string{`UPDATE assistant_events SET kind = 'x'`, `DELETE FROM assistant_events`} {
		_, err := pool.Exec(ctx, sql)
		require.ErrorContains(t, err, "append-only")
	}
}

func TestAssistantMigrationDownRemovesOnlyTheAssistant(t *testing.T) {
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, assistantMigration-1)
	before := catalog(t, pool)

	migrateTo(t, pool, assistantMigration)
	exec(t, pool, `
		INSERT INTO assistant_conversations (user_id, nonce) SELECT id, 'n' FROM users WHERE username = 'admin';
		INSERT INTO assistant_messages (conversation_id, role, body) SELECT id, 'user', '{}' FROM assistant_conversations;
		INSERT INTO assistant_events (user_id, kind) SELECT id, 'call' FROM users WHERE username = 'admin';`)
	migrateTo(t, pool, assistantMigration-1)
	requireSameCatalog(t, before, catalog(t, pool), "down leaves the schema as it was before")
}
