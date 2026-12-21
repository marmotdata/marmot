package mssql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	mssqldb "github.com/microsoft/go-mssqldb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest((&Source{}).Tools()))
	require.NoError(t, pluginsdk.ValidateTriggers((&Source{}).Triggers()))
}

func TestToolNamesMatchThePostgreSQLPlugin(t *testing.T) {
	var names []string
	for _, spec := range ToolSpecs() {
		names = append(names, spec.Name)
	}
	assert.Equal(t, []string{"table_stats", "index_usage", "set_table_comment", "set_column_comment"}, names)
}

func TestToolsConfigValidate(t *testing.T) {
	ok := ToolsConfig{CommentTables: []string{"shop.dbo.*", "shop.sales.orders", "*.*.dim_?"}}
	require.NoError(t, ok.validate())

	for _, bad := range []string{"shop.dbo", "shop..orders", "a.b.c.d", "shop.dbo.[", ""} {
		c := ToolsConfig{CommentTables: []string{bad}}
		assert.Error(t, c.validate(), bad)
	}
}

func TestParseConfigRejectsMalformedTools(t *testing.T) {
	raw := minimalConfig()
	raw["tools"] = map[string]any{"comment_tables": []any{"shop.orders"}}
	_, err := parseConfig(raw)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "database.schema.table")
}

func TestAllowsComment(t *testing.T) {
	c := ToolsConfig{CommentTables: []string{"shop.dbo.*", "shop.sales.orders", "*.*.dim_?"}}
	assert.True(t, c.allowsComment("shop", "dbo", "anything"))
	assert.True(t, c.allowsComment("shop", "sales", "orders"))
	assert.True(t, c.allowsComment("Shop", "SALES", "Orders"), "SQL Server names compare without case")
	assert.True(t, c.allowsComment("other", "x", "dim_a"))
	assert.False(t, c.allowsComment("shop", "sales", "customers"))
	assert.False(t, c.allowsComment("other", "dbo", "orders"))
	assert.False(t, c.allowsComment("shop", "dbo.x", "orders"), "a wildcard in another part never stands in for a whole name")
	assert.False(t, (&ToolsConfig{}).allowsComment("shop", "dbo", "orders"), "empty allows none")
}

func TestApplicationNameCarriesTheRun(t *testing.T) {
	assert.Equal(t, "marmot task_run:42", applicationName("task_run:42"))
	assert.Equal(t, "marmot", applicationName(""))
	assert.Len(t, applicationName("task_run:"+strings.Repeat("x", 200)), 128)
}

func TestUndoRequestCarriesThePreviousComment(t *testing.T) {
	old := "Line one\nline two"
	req := pluginsdk.ToolRequest{Tool: toolSetColumnComment, Params: map[string]any{"database": "shop", "schema": "s", "table": "t", "column": "c", "comment": "new"}}
	undo, err := undoRequest(req, &comment{Text: &old})
	require.NoError(t, err)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolSetColumnComment, Params: map[string]any{"database": "shop", "schema": "s", "table": "t", "column": "c", "comment": old}}, undo)

	// No description before: the undo removes the one the tool set.
	undo, err = undoRequest(req, &comment{})
	require.NoError(t, err)
	assert.NotContains(t, undo.Params, "comment")

	// A description the manifest could not carry back is never replaced.
	crlf := "windows\r\nline"
	_, err = undoRequest(req, &comment{Text: &crlf})
	assert.ErrorIs(t, err, errNotRestorable)
}

func TestPropertyProcedureFollowsTheChange(t *testing.T) {
	a, b := "a", "b"
	assert.Equal(t, "sys.sp_addextendedproperty", propertyProcedure(nil, &a))
	assert.Equal(t, "sys.sp_dropextendedproperty", propertyProcedure(&a, nil))
	assert.Equal(t, "sys.sp_updateextendedproperty", propertyProcedure(&a, &b))
}

func TestCommentCallBindsEveryName(t *testing.T) {
	text := "x'); DROP TABLE t; --"
	req := pluginsdk.ToolRequest{Tool: toolSetColumnComment, Params: map[string]any{"database": "shop", "schema": "sa]les", "table": "or'ders", "column": "c"}}
	stmt, args := commentCall(req, &comment{Type: "V"}, &text)

	assert.Equal(t, "EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = @value, @level0type = N'SCHEMA', @level0name = @schema, @level1type = N'VIEW', @level1name = @table, @level2type = N'COLUMN', @level2name = @column", stmt)
	assert.NotContains(t, stmt, "DROP", "the description is a bind parameter")
	assert.Equal(t, []any{sql.Named("value", text), sql.Named("schema", "sa]les"), sql.Named("table", "or'ders"), sql.Named("column", "c")}, args)

	// Removing a table's description binds no value.
	old := "old"
	stmt, args = commentCall(pluginsdk.ToolRequest{Tool: toolSetTableComment, Params: map[string]any{"schema": "dbo", "table": "t"}}, &comment{Type: "U", Text: &old}, nil)
	assert.Equal(t, "EXEC sys.sp_dropextendedproperty @name = N'MS_Description', @level0type = N'SCHEMA', @level0name = @schema, @level1type = N'TABLE', @level1name = @table", stmt)
	assert.Len(t, args, 2)
}

func TestCommentPlanRefusesNoChange(t *testing.T) {
	cfg, err := parseConfig(minimalConfig())
	require.NoError(t, err)
	same := "same"
	req := pluginsdk.ToolRequest{Tool: toolSetTableComment, Params: map[string]any{"database": "shop", "schema": "dbo", "table": "t", "comment": "same"}}
	_, err = commentPlan(cfg, req, &comment{ObjectID: 1, Type: "U", Text: &same})
	assert.ErrorIs(t, err, errNoChange)

	req.Params["comment"] = "new"
	p, err := commentPlan(cfg, req, &comment{ObjectID: 1, Type: "V", Text: &same})
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/view/sql-server/shop.dbo.t", p.Target, "a view's description targets the view asset")
	assert.JSONEq(t, `{"comment":"same"}`, string(p.Before))
	assert.JSONEq(t, `{"comment":"new"}`, string(p.After))
}

func TestWireErrorCodes(t *testing.T) {
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errStale)))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errNoChange)))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errNotRestorable)))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(fmt.Errorf("x %w", errOutOfScope))))
	assert.Equal(t, codes.NotFound, status.Code(wireError(fmt.Errorf("x: %w", errNotFound))))
	assert.NoError(t, wireError(nil))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(permissionError(fmt.Errorf("x: %w", mssqldb.Error{Number: 15247})))))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(permissionError(mssqldb.Error{Number: 300}))))
	assert.Equal(t, codes.Unknown, status.Code(wireError(permissionError(mssqldb.Error{Number: 1205}))))
}

func TestCommentToolsRefusedOutsideTheAllowList(t *testing.T) {
	// Refused before any connection is made, so the unreachable host is never dialled.
	raw := pluginsdk.RawConfig{"host": "127.0.0.1", "port": 1, "user": "u", "password": "p"}
	req := pluginsdk.ToolRequest{Tool: toolSetTableComment, Identity: "user:a", Origin: "task_run:1",
		Params: map[string]any{"database": "shop", "schema": "dbo", "table": "orders", "comment": "x"}}
	_, err := (&Source{}).PlanTool(context.Background(), raw, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = (&Source{}).ExecuteTool(context.Background(), raw, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	raw["tools"] = map[string]any{"comment_tables": []any{"shop.sales.*"}}
	_, err = (&Source{}).PlanTool(context.Background(), raw, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestReadToolsHaveNoPlan(t *testing.T) {
	_, err := (&Source{}).PlanTool(context.Background(), minimalConfig(), pluginsdk.ToolRequest{Tool: toolTableStats})
	assert.ErrorContains(t, err, "only reads")
}

func TestDigestPinsTheObject(t *testing.T) {
	text := "x"
	a := precondition(&comment{ObjectID: 1, Type: "U", Text: &text})
	assert.NotEqual(t, a, precondition(&comment{ObjectID: 2, Type: "U", Text: &text}), "a table created again under the same name")
	assert.NotEqual(t, a, precondition(&comment{ObjectID: 1, Type: "U", ColumnID: 2, Text: &text}))
	assert.NotEqual(t, a, precondition(&comment{ObjectID: 1, Type: "U"}))
	assert.Equal(t, a, precondition(&comment{ObjectID: 1, Type: "U", Text: &text}))
}

func TestSplitList(t *testing.T) {
	assert.Nil(t, splitList(""))
	assert.Equal(t, []string{"a", "b c"}, splitList("a\x1fb c"))
}
