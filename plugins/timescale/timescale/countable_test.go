package timescale

import (
	"context"
	"os"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PostgreSQL evaluates the expressions of a table when it only plans a statement on it, so a count of Marmot's own isn't even planned where they use a function somebody made. A person's statement still is.
func TestCountsRunNoFunctionsSomebodyMade(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_TIMESCALE_DSN to plan against a real TimescaleDB")
	}
	const database, login = "marmot_test_countable", "marmot_test_counter"
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	drop := func() error {
		_, err := server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		if err == nil {
			_, err = server.Exec(ctx, "DROP ROLE IF EXISTS "+login+", marmot_test_maker")
		}
		return err
	}
	require.NoError(t, drop())
	t.Cleanup(func() {
		assert.NoError(t, drop())
		_ = server.Close(ctx)
	})
	for _, sql := range []string{"CREATE ROLE " + login + " LOGIN PASSWORD 'counter'", "CREATE DATABASE " + database} {
		_, err = server.Exec(ctx, sql)
		require.NoError(t, err)
	}
	cfg := server.Config().Copy()
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	exec := func(sql string) {
		t.Helper()
		_, err := conn.Exec(ctx, sql)
		require.NoError(t, err, sql)
	}
	exec(`
		CREATE EXTENSION hstore;
		ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO marmot_test_counter;
		CREATE FUNCTION made(int) RETURNS int LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN IF current_user = 'marmot_test_counter' THEN RAISE EXCEPTION 'made ran'; END IF; RETURN $1; END $$;
		CREATE FUNCTION same(int, int) RETURNS boolean LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN RETURN public.made($1) = $2; END $$;
		CREATE OPERATOR === (LEFTARG = int, RIGHTARG = int, FUNCTION = same);
		CREATE ROLE marmot_test_maker; GRANT CREATE ON DATABASE marmot_test_countable TO marmot_test_maker; GRANT CREATE ON SCHEMA public TO marmot_test_maker;
		SET ROLE marmot_test_maker; CREATE EXTENSION citext;
		CREATE FUNCTION added(int) RETURNS int LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN RETURN public.made($1); END $$;
		ALTER EXTENSION citext ADD FUNCTION added(int); RESET ROLE;
		CREATE FUNCTION on_row() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
		CREATE EXTENSION IF NOT EXISTS timescaledb`)

	standIn := regexp.MustCompile(`\bT\b`)
	raw := pluginsdk.RawConfig{"host": cfg.Host, "port": int(cfg.Port), "user": login, "password": "counter", "query_database": database, "ssl_mode": "disable"}
	s := &Source{}
	for _, c := range []struct {
		name, sql string
		counted   bool
	}{
		{"plain", `CREATE TABLE T (id int PRIMARY KEY, name text CHECK (name <> ''), at timestamptz DEFAULT now()); CREATE INDEX ON T (lower(name)) WHERE id > 0`, true},
		{"partitioned", `CREATE TABLE T (id int) PARTITION BY RANGE ((id + 1)); CREATE TABLE T$1 PARTITION OF T FOR VALUES FROM (0) TO (9)`, true},
		{"default_and_trigger", `CREATE TABLE T (id int DEFAULT made(1)); CREATE TRIGGER t BEFORE INSERT ON T FOR EACH ROW EXECUTE FUNCTION on_row()`, true},
		{"extension", `CREATE TABLE T (id int, more hstore CHECK (exist(more, 'a'))); CREATE INDEX ON T USING gin (more); CREATE INDEX ON T ((more -> 'a'))`, true},
		{"policy_off", `CREATE TABLE T (id int); CREATE POLICY p ON T USING (id > made(1))`, true},
		{"policy_plain", `CREATE TABLE T (id int); ALTER TABLE T ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON T USING (id > 0 AND current_user <> '')`, false},
		{"policy_of_owner", `CREATE TABLE T (id int); ALTER TABLE T ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON T USING (id > 0); ALTER TABLE T OWNER TO marmot_test_counter`, true},
		{"extension_of_owner", `CREATE TABLE T (id int, name citext CHECK (name <> 'a')); CREATE INDEX ON T (id) WHERE citext_eq(name, 'a')`, true},
		{"extension_added", `CREATE TABLE T (id int); CREATE INDEX ON T (id) WHERE id > added(1)`, false},
		{"view", `CREATE TABLE T$o (id int); CREATE VIEW T AS SELECT id FROM T$o WHERE id > made(1)`, false},
		{"policy", `CREATE TABLE T (id int); ALTER TABLE T ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON T USING (id > made(1))`, false},
		{"policy_table", `CREATE TABLE T$o (id int); CREATE INDEX ON T$o (id) WHERE id > made(1); CREATE TABLE T (id int); ALTER TABLE T ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON T USING (EXISTS (SELECT FROM T$o o WHERE o.id = T.id))`, false},
		{"policy_view", `CREATE TABLE T$o (id int); CREATE VIEW T$v AS SELECT id FROM T$o WHERE id > made(1); CREATE TABLE T (id int); ALTER TABLE T ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON T USING (EXISTS (SELECT FROM T$v o WHERE o.id = T.id))`, false},
		{"index", `CREATE TABLE T (id int); CREATE INDEX ON T ((id + made(1)))`, false},
		{"index_condition", `CREATE TABLE T (id int); CREATE INDEX ON T (id) WHERE id > made(1)`, false},
		{"index_operator", `CREATE TABLE T (id int); CREATE INDEX ON T (id) WHERE 1 === 1`, false},
		{"partition_index", `CREATE TABLE T (id int) PARTITION BY RANGE (id); CREATE TABLE T$1 PARTITION OF T FOR VALUES FROM (0) TO (9); CREATE INDEX ON T$1 (id) WHERE id > made(1)`, false},
		{"statistics", `CREATE TABLE T (id int, b int); CREATE STATISTICS T$s ON (id + made(1)), b FROM T`, false},
		{"partition_check", `CREATE TABLE T (id int) PARTITION BY RANGE (id); CREATE TABLE T$1 PARTITION OF T FOR VALUES FROM (0) TO (9); ALTER TABLE T$1 ADD CHECK (id > made(1))`, false},
		{"hypertable", `CREATE TABLE T (id int, at timestamptz NOT NULL); SELECT create_hypertable('hypertable', 'at'); SELECT add_dimension('hypertable', 'id', number_partitions => 2); INSERT INTO T VALUES (1, '2026-01-01')`, true},
		{"chunk_index", `CREATE TABLE T (id int, at timestamptz NOT NULL); SELECT create_hypertable('chunk_index', 'at'); INSERT INTO T VALUES (1, '2026-01-01'); CREATE INDEX ON T (id) WHERE id > made(1)`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec(standIn.ReplaceAllString(c.sql, c.name))
			statement := "SELECT count(*), count(id) FROM public." + c.name
			own, person := pluginsdk.QueryRequest{Statement: statement, Identity: "marmot"}, pluginsdk.QueryRequest{Statement: statement, Identity: "user:ada"}
			none := func(pluginsdk.QueryResultChunk) error { return nil }
			plan, err := s.PlanQuery(ctx, raw, own)
			require.NoError(t, err)
			err = s.ExecuteQuery(ctx, raw, own, none)
			if c.counted {
				assert.False(t, plan.Incomplete)
				assert.NotEmpty(t, plan.ReferencedMRNs)
				for _, mrn := range plan.ReferencedMRNs {
					assert.Contains(t, mrn, c.name, "names no table but the counted one")
				}
				require.NoError(t, err)
				return
			}
			assert.True(t, plan.Incomplete)
			assert.Empty(t, plan.ReferencedMRNs)
			require.ErrorContains(t, err, "is not counted")
			_, err = s.PlanQuery(ctx, raw, person)
			switch c.name {
			case "partition_check":
			case "policy_plain":
				assert.NoError(t, err, "a person's own statement is planned as before")
			default:
				assert.ErrorContains(t, err, "made ran", "a person's own statement is planned as before")
			}
		})
	}
	exec(`CREATE TABLE busy (id int) PARTITION BY RANGE (id); CREATE TABLE busy_1 PARTITION OF busy FOR VALUES FROM (0) TO (9)`)
	for _, c := range []struct {
		doing string
		busy  bool
	}{
		{`INSERT INTO busy VALUES (1)`, false},
		{`SELECT FROM busy FOR UPDATE`, false},
		{`CREATE TABLE elsewhere (id int)`, false},
		{`CREATE INDEX ON busy_1 ((id + made(1)))`, true},
		{`CREATE STATISTICS busy_s ON (id + made(1)) FROM busy_1`, true},
	} {
		t.Run(c.doing, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, c.doing)
			require.NoError(t, err)
			own := pluginsdk.QueryRequest{Statement: "SELECT count(*) FROM public.busy", Identity: "marmot"}
			_, planned := s.PlanQuery(ctx, raw, own)
			ran := s.ExecuteQuery(ctx, raw, own, func(pluginsdk.QueryResultChunk) error { return nil })
			for _, err := range []error{planned, ran} {
				if c.busy {
					assert.Equal(t, codes.Aborted, status.Code(err), "is left for the next run: %v", err)
				} else {
					assert.NoError(t, err)
				}
			}
		})
	}
}
