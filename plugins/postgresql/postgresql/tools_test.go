package postgresql

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest((&Source{}).Tools()))
	require.NoError(t, pluginsdk.ValidateTriggers((&Source{}).Triggers()))
}

func TestToolsConfigValidate(t *testing.T) {
	ok := ToolsConfig{CommentTables: []string{"shop.public.*", "shop.sales.orders", "*.*.dim_?"}}
	require.NoError(t, ok.validate())

	for _, bad := range []string{"shop.public", "shop..orders", "a.b.c.d", "shop.public.[", ""} {
		c := ToolsConfig{CommentTables: []string{bad}}
		assert.Error(t, c.validate(), bad)
	}
}

func TestParseConfigRejectsMalformedTools(t *testing.T) {
	_, err := parseConfig(pluginsdk.RawConfig{"host": "h", "user": "u", "tools": map[string]any{"comment_tables": []any{"shop.orders"}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "database.schema.table")
}

func TestAllowsComment(t *testing.T) {
	c := ToolsConfig{CommentTables: []string{"shop.public.*", "shop.sales.orders", "*.*.dim_?"}}
	assert.True(t, c.allowsComment("shop", "public", "anything"))
	assert.True(t, c.allowsComment("shop", "sales", "orders"))
	assert.True(t, c.allowsComment("other", "x", "dim_a"))
	assert.False(t, c.allowsComment("shop", "sales", "customers"))
	assert.False(t, c.allowsComment("other", "public", "orders"))
	assert.False(t, c.allowsComment("shop", "public.x", "orders"), "a wildcard in another part never stands in for a whole name")
	assert.True(t, c.allowsComment("shop", "public", "a.b"), "a name with a dot in it still matches *")
	assert.False(t, (&ToolsConfig{}).allowsComment("shop", "public", "orders"), "empty allows none")
}

func TestApplicationNameCarriesTheRun(t *testing.T) {
	assert.Equal(t, "marmot task_run:42", applicationName("task_run:42"))
	assert.Equal(t, "marmot", applicationName(""))
	long := applicationName("task_run:" + string(make([]byte, 100)))
	assert.Len(t, long, 63)
}

func TestUndoRequestCarriesThePreviousComment(t *testing.T) {
	old := "Line one\nline two"
	req := pluginsdk.ToolRequest{Tool: toolSetColumnComment, Params: map[string]any{"database": "shop", "schema": "s", "table": "t", "column": "c", "comment": "new"}}
	undo, err := undoRequest(req, &comment{Text: &old})
	require.NoError(t, err)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolSetColumnComment, Params: map[string]any{"database": "shop", "schema": "s", "table": "t", "column": "c", "comment": old}}, undo)

	// No comment before: the undo removes the one the tool set.
	undo, err = undoRequest(req, &comment{})
	require.NoError(t, err)
	assert.NotContains(t, undo.Params, "comment")

	// A comment the manifest could not carry back is never replaced.
	crlf := "windows\r\nline"
	_, err = undoRequest(req, &comment{Text: &crlf})
	assert.ErrorIs(t, err, errNotRestorable)
}

func TestWireErrorCodes(t *testing.T) {
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errStale)))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errNoChange)))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errNotRestorable)))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(fmt.Errorf("x %w", errOutOfScope))))
	assert.Equal(t, codes.NotFound, status.Code(wireError(fmt.Errorf("x: %w", errNotFound))))
	assert.NoError(t, wireError(nil))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(privilegeError(fmt.Errorf("x: %w", &pgconn.PgError{Code: "42501"})))))
	assert.Equal(t, codes.Unknown, status.Code(wireError(privilegeError(&pgconn.PgError{Code: "57014"}))))
}

func TestCommentToolsRefusedOutsideTheAllowList(t *testing.T) {
	// Refused before any connection is made, so the unreachable host is never dialled.
	raw := pluginsdk.RawConfig{"host": "127.0.0.1", "port": 1, "user": "u"}
	req := pluginsdk.ToolRequest{Tool: toolSetTableComment, Identity: "user:a", Origin: "task_run:1",
		Params: map[string]any{"database": "shop", "schema": "public", "table": "orders", "comment": "x"}}
	_, err := (&Source{}).PlanTool(context.Background(), raw, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = (&Source{}).ExecuteTool(context.Background(), raw, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

// testDB connects to the PostgreSQL named by MARMOT_TEST_POSTGRES_DSN, the server make verify's database tests use, and gives a fresh schema and a config for the plugin, skipping when none is set. The user must be able to create schemas.
func testDB(t *testing.T, schema string) (*pgx.Conn, pluginsdk.RawConfig, string) {
	t.Helper()
	dsn := os.Getenv("MARMOT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("skipping: set MARMOT_TEST_POSTGRES_DSN to run against a real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("skipping: postgres not reachable at %s (%v)", dsn, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`) })

	cc := conn.Config()
	raw := pluginsdk.RawConfig{"host": cc.Host, "port": int(cc.Port), "user": cc.User, "password": cc.Password, "ssl_mode": "disable", "zone": "test"}
	return conn, raw, cc.Database
}

func objComment(t *testing.T, conn *pgx.Conn, rel string, col int) *string {
	t.Helper()
	var c *string
	require.NoError(t, conn.QueryRow(context.Background(), `SELECT col_description($1::regclass, $2)`, rel, col).Scan(&c))
	return c
}

func TestCommentToolsAgainstPostgres(t *testing.T) {
	const schema = "marmot_test_tools"
	conn, raw, db := testDB(t, schema)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `
		CREATE TABLE `+schema+`.orders (id int PRIMARY KEY, "Status Code" text);
		COMMENT ON TABLE `+schema+`.orders IS 'Old table comment';
		CREATE VIEW `+schema+`.open_orders AS SELECT id FROM `+schema+`.orders;
		CREATE MATERIALIZED VIEW `+schema+`.order_ids AS SELECT id FROM `+schema+`.orders;
		CREATE INDEX orders_status ON `+schema+`.orders ("Status Code");
		ANALYZE `+schema+`.orders;`)
	require.NoError(t, err)
	raw["tools"] = map[string]any{"comment_tables": []any{db + "." + schema + ".*"}}
	s := &Source{}

	req := func(tool string, params map[string]any, pre string) pluginsdk.ToolRequest {
		p := map[string]any{"database": db, "schema": schema, "table": "orders"}
		for k, v := range params {
			p[k] = v
		}
		return pluginsdk.ToolRequest{Tool: tool, Params: p, Identity: "user:ada", Origin: "task_run:42", Precondition: pre}
	}

	// Table comment: plan, a stale execution, the execution and its undo.
	tricky := `It's a "table" with \ backslash` + "\nand a second line"
	set := req(toolSetTableComment, map[string]any{"comment": tricky}, "")
	plan, err := s.PlanTool(ctx, raw, set)
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/table/postgresql@test/"+db+"."+schema+".orders", plan.Target)
	assert.JSONEq(t, `{"comment":"Old table comment"}`, string(plan.Before))
	assert.Contains(t, plan.Diff, "COMMENT ON TABLE "+schema+".orders IS")
	assert.Equal(t, "Old table comment", *objComment(t, conn, schema+".orders", 0), "planning changes nothing")

	set.Precondition = "v1:stale"
	_, err = s.ExecuteTool(ctx, raw, set)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	set.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, raw, set)
	require.NoError(t, err)
	assert.Equal(t, tricky, *objComment(t, conn, schema+".orders", 0), "the comment lands exactly, quotes and backslashes included")
	require.NotNil(t, res.Undo)

	// The same plan cannot run twice: the comment it saw is gone.
	_, err = s.ExecuteTool(ctx, raw, set)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	undo := pluginsdk.ToolRequest{Tool: res.Undo.Tool, Params: res.Undo.Params, Identity: "user:ada", Origin: "task_run:43"}
	undoPlan, err := s.PlanTool(ctx, raw, undo)
	require.NoError(t, err)
	undo.Precondition = undoPlan.Precondition
	_, err = s.ExecuteTool(ctx, raw, undo)
	require.NoError(t, err)
	assert.Equal(t, "Old table comment", *objComment(t, conn, schema+".orders", 0))

	// Setting the comment it already has is refused.
	_, err = s.PlanTool(ctx, raw, req(toolSetTableComment, map[string]any{"comment": "Old table comment"}, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// Column comment on a quoted name, where there was none: the undo removes it.
	col := req(toolSetColumnComment, map[string]any{"column": "Status Code", "comment": "Order state"}, "")
	cplan, err := s.PlanTool(ctx, raw, col)
	require.NoError(t, err)
	assert.JSONEq(t, `{"comment":null}`, string(cplan.Before))
	col.Precondition = cplan.Precondition
	cres, err := s.ExecuteTool(ctx, raw, col)
	require.NoError(t, err)
	assert.Equal(t, "Order state", *objComment(t, conn, schema+".orders", 2))
	assert.NotContains(t, cres.Undo.Params, "comment")
	cundo := pluginsdk.ToolRequest{Tool: cres.Undo.Tool, Params: cres.Undo.Params, Identity: "user:ada", Origin: "task_run:44"}
	cundoPlan, err := s.PlanTool(ctx, raw, cundo)
	require.NoError(t, err)
	cundo.Precondition = cundoPlan.Precondition
	_, err = s.ExecuteTool(ctx, raw, cundo)
	require.NoError(t, err)
	assert.Nil(t, objComment(t, conn, schema+".orders", 2))

	// Views and materialized views take their own COMMENT keyword and target the View asset.
	for _, rel := range []string{"open_orders", "order_ids"} {
		v := req(toolSetTableComment, map[string]any{"table": rel, "comment": "A view"}, "")
		vplan, err := s.PlanTool(ctx, raw, v)
		require.NoError(t, err, rel)
		assert.Equal(t, "mrn://asset/view/postgresql@test/"+db+"."+schema+"."+rel, vplan.Target)
		v.Precondition = vplan.Precondition
		_, err = s.ExecuteTool(ctx, raw, v)
		require.NoError(t, err, rel)
		assert.Equal(t, "A view", *objComment(t, conn, schema+"."+rel, 0))
	}

	// A table or column that does not exist.
	_, err = s.PlanTool(ctx, raw, req(toolSetTableComment, map[string]any{"table": "nope", "comment": "x"}, ""))
	assert.Equal(t, codes.NotFound, status.Code(err))
	_, err = s.PlanTool(ctx, raw, req(toolSetColumnComment, map[string]any{"column": "nope", "comment": "x"}, ""))
	assert.Equal(t, codes.NotFound, status.Code(err))

	// The reads.
	stats, err := s.ExecuteTool(ctx, raw, req(toolTableStats, nil, ""))
	require.NoError(t, err)
	var st map[string]any
	require.NoError(t, json.Unmarshal(stats.Output, &st))
	assert.Contains(t, st, "live_rows")
	assert.Contains(t, st, "last_analyze")

	usage, err := s.ExecuteTool(ctx, raw, req(toolIndexUsage, nil, ""))
	require.NoError(t, err)
	var iu struct {
		Indexes []indexStat `json:"indexes"`
	}
	require.NoError(t, json.Unmarshal(usage.Output, &iu))
	names := []string{}
	for _, ix := range iu.Indexes {
		names = append(names, ix.Name)
	}
	assert.ElementsMatch(t, []string{"orders_pkey", "orders_status"}, names)

	_, err = s.ExecuteTool(ctx, raw, req(toolTableStats, map[string]any{"table": "open_orders"}, ""))
	assert.Equal(t, codes.NotFound, status.Code(err), "a view has no table statistics")
}

func TestShapeReaderAgainstPostgres(t *testing.T) {
	const schema = "marmot_test_shapes"
	conn, raw, db := testDB(t, schema)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `
		CREATE TABLE `+schema+`.a (id int PRIMARY KEY, name varchar(20) NOT NULL);
		CREATE TABLE `+schema+`.empty ();
		CREATE MATERIALIZED VIEW `+schema+`.m AS SELECT id FROM `+schema+`.a;`)
	require.NoError(t, err)
	config, err := parseConfig(raw)
	require.NoError(t, err)
	r := connShapeReader{cfg: config}

	before, err := r.shapes(ctx, db, []string{schema})
	require.NoError(t, err)
	require.Len(t, before, 3)
	a := before[tableKey{db, schema, "a"}]
	assert.Equal(t, "r", a.kind)
	assert.Equal(t, map[string]string{"id": "integer not null", "name": "character varying(20) not null"}, a.columns)
	assert.Len(t, a.constraints, 1)
	assert.Empty(t, before[tableKey{db, schema, "empty"}].columns)
	assert.Equal(t, "m", before[tableKey{db, schema, "m"}].kind)

	_, err = conn.Exec(ctx, `ALTER TABLE `+schema+`.a ADD COLUMN extra int, ALTER COLUMN name TYPE varchar(40)`)
	require.NoError(t, err)
	after, err := r.shapes(ctx, db, []string{schema})
	require.NoError(t, err)
	events := diffShapes(config, before, after, time.Now())
	require.Len(t, events, 1)
	assert.Equal(t, conditionAltered, events[0].Facts["condition"])
	assert.Equal(t, int64(1), events[0].Facts["added_columns"])
	assert.Equal(t, int64(1), events[0].Facts["altered_columns"])
}

func TestDigestPinsTheObject(t *testing.T) {
	text := "x"
	a := precondition(&comment{OID: 1, RelKind: "r", Text: &text})
	assert.NotEqual(t, a, precondition(&comment{OID: 2, RelKind: "r", Text: &text}), "a table created again under the same name")
	assert.NotEqual(t, a, precondition(&comment{OID: 1, RelKind: "r"}))
	assert.Equal(t, a, precondition(&comment{OID: 1, RelKind: "r", Text: &text}))
}
