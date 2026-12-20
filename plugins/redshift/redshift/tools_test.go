package redshift

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = pluginsdk.TaskRunOrigin + "6f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"

func toolsConfig(extra map[string]any) pluginsdk.RawConfig {
	raw := clusterConfig(map[string]any{"tools": map[string]any{"clusters": []any{"analytics-prod"}, "schemas": []any{"analytics.public"}}})
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: testOrigin}
}

func code(err error) codes.Code { return status.Code(err) }

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestPauseAndResumeCluster(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	s := f.source()
	ctx := context.Background()
	raw := toolsConfig(nil)

	req := request(toolPauseCluster, map[string]any{"cluster_identifier": "analytics-prod"})
	plan, err := s.PlanTool(ctx, raw, req)
	require.NoError(t, err)
	assert.Equal(t, "status:available", plan.Precondition)
	assert.JSONEq(t, `{"status":"available"}`, string(plan.Before))
	assert.JSONEq(t, `{"status":"pausing"}`, string(plan.After))
	assert.Empty(t, f.paused, "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, raw, req)
	require.NoError(t, err)
	assert.Equal(t, []string{"analytics-prod"}, f.paused)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolResumeCluster, res.Undo.Tool)
	assert.Equal(t, map[string]any{"cluster_identifier": "analytics-prod"}, res.Undo.Params)

	// Executing the same plan again finds the cluster pausing, not available.
	_, err = s.ExecuteTool(ctx, raw, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))

	f.clusters["analytics-prod"].ClusterStatus = aws.String("paused")
	undo := request(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(ctx, raw, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	res, err = s.ExecuteTool(ctx, raw, undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"analytics-prod"}, f.resumed)
	assert.Equal(t, toolPauseCluster, res.Undo.Tool)
}

func TestClusterToolsRefuse(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	f.clusters["other"] = f.clusters["analytics-prod"]
	s := f.source()
	ctx := context.Background()

	_, err := s.PlanTool(ctx, toolsConfig(nil), request(toolPauseCluster, map[string]any{"cluster_identifier": "other"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "a cluster off the allowed list")

	_, err = s.PlanTool(ctx, clusterConfig(nil), request(toolPauseCluster, map[string]any{"cluster_identifier": "analytics-prod"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "no clusters allowed by default")

	_, err = s.PlanTool(ctx, toolsConfig(nil), request(toolResumeCluster, map[string]any{"cluster_identifier": "analytics-prod"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "an available cluster cannot be resumed")

	// The plan saw the cluster available; it was paused by someone else before the execute.
	req := request(toolPauseCluster, map[string]any{"cluster_identifier": "analytics-prod"})
	plan, err := s.PlanTool(ctx, toolsConfig(nil), req)
	require.NoError(t, err)
	f.clusters["analytics-prod"].ClusterStatus = aws.String("modifying")
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, toolsConfig(nil), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.paused)

	_, err = s.PlanTool(ctx, toolsConfig(map[string]any{"tools": map[string]any{"clusters": []any{"gone"}}}), request(toolPauseCluster, map[string]any{"cluster_identifier": "gone"}))
	assert.Equal(t, codes.NotFound, code(err))
}

var colsMVState = []string{"is_stale", "state", "updated_upto_xid", "autorefresh"}

func TestRefreshMaterializedView(t *testing.T) {
	f := newFake()
	f.set("analytics", "mv_state", colsMVState, []any{"t", 1, "4471", "f"})
	f.setResult("analytics", "refresh_materialized_view", fakeResult{onRun: func(f *fakeRedshift) {
		f.results["analytics/mv_state"] = fakeResult{columns: colsMVState, rows: [][]any{{"f", 1, "4480", "f"}}}
	}})
	s := f.source()
	ctx := context.Background()
	req := request(toolRefreshMV, map[string]any{"database": "analytics", "schema": "public", "name": "daily_sales"})

	plan, err := s.PlanTool(ctx, toolsConfig(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "mv:4471:true", plan.Precondition)
	assert.Equal(t, pluginsdk.TargetKind("redshift/materializedview"), plan.TargetKind)
	assert.Len(t, f.ran, 1, "planning only reads")

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolsConfig(nil), req)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	refresh := f.ran[len(f.ran)-1]
	assert.Equal(t, `/* marmot:refresh_materialized_view */ REFRESH MATERIALIZED VIEW "public"."daily_sales"`, aws.ToString(refresh.Sql))
	assert.Equal(t, "marmot "+testOrigin, aws.ToString(refresh.StatementName), "the statement names its task run")
	var after map[string]any
	require.NoError(t, json.Unmarshal(res.After, &after))
	assert.Equal(t, false, after["stale"])

	// The view was refreshed since the plan, so the plan is stale.
	_, err = s.ExecuteTool(ctx, toolsConfig(nil), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestRefreshMaterializedViewRefuses(t *testing.T) {
	f := newFake()
	s := f.source()
	ctx := context.Background()

	_, err := s.PlanTool(ctx, toolsConfig(nil), request(toolRefreshMV, map[string]any{"database": "analytics", "schema": "finance", "name": "v"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.ran, "a schema off the allowed list is refused before anything is read")

	f.set("analytics", "mv_state", colsMVState)
	_, err = s.PlanTool(ctx, toolsConfig(nil), request(toolRefreshMV, map[string]any{"database": "analytics", "schema": "public", "name": "missing"}))
	assert.Equal(t, codes.NotFound, code(err))

	f.set("analytics", "mv_state", colsMVState, []any{"t", 103, "4471", "f"})
	_, err = s.PlanTool(ctx, toolsConfig(nil), request(toolRefreshMV, map[string]any{"database": "analytics", "schema": "public", "name": "broken"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	_, err = s.PlanTool(ctx, toolsConfig(nil), request(toolRefreshMV, map[string]any{"database": "analytics", "schema": "public", "name": `x"; drop table t; --`}))
	assert.Error(t, err, "a name that is not a plain identifier fails the manifest's pattern")
}

func TestGetStatement(t *testing.T) {
	f := newFake()
	f.set("dev", "query", []string{"n"}, []any{1})
	s := f.source()
	r := s.runner(f, target{cluster: "analytics-prod"})
	id, err := r.submit(context.Background(), "dev", "SELECT n FROM t\x07", nil)
	require.NoError(t, err)
	_, err = r.wait(context.Background(), id)
	require.NoError(t, err)

	res, err := s.ExecuteTool(context.Background(), clusterConfig(nil), request(toolGetStatement, map[string]any{"statement_id": id}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "FINISHED", out["status"])
	assert.Equal(t, "SELECT n FROM t", out["query"], "control characters are removed")
	assert.Equal(t, float64(1500), out["duration_ms"])
	assert.Equal(t, "analytics-prod", out["cluster_identifier"])

	_, err = s.ExecuteTool(context.Background(), clusterConfig(nil), request(toolGetStatement, map[string]any{"statement_id": "00000000-0000-4000-8000-999999999999"}))
	assert.Equal(t, codes.NotFound, code(err))
}

var colsLoadErrors = []string{"query", "starttime", "tbl", "filename", "line_number", "colname", "err_code", "err_reason"}

func TestListLoadErrors(t *testing.T) {
	f := newFake()
	f.set("analytics", "table_id", []string{"oid"}, []any{100102})
	f.set("analytics", "load_errors", colsLoadErrors,
		[]any{88231, "2026-12-19 08:15:02.104", 100102, "s3://e2e-landing/orders/part-0001.csv", 17, "amount", 1207, "Invalid digit, Value 'x', Pos 0, Type: Decimal"},
	)
	s := f.source()
	res, err := s.ExecuteTool(context.Background(), clusterConfig(nil), request(toolListLoadErrors, map[string]any{"database": "analytics", "schema": "public", "table": "orders", "limit": 5}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.JSONEq(t, `{"database":"analytics","schema":"public","table":"orders","errors":[{"query_id":88231,"start_time":"2026-12-19 08:15:02.104","file":"s3://e2e-landing/orders/part-0001.csv","line":17,"column":"amount","error_code":1207,"reason":"Invalid digit, Value 'x', Pos 0, Type: Decimal"}]}`, string(res.Output))
	sql := aws.ToString(f.ran[1].Sql)
	assert.Contains(t, sql, "FROM stl_load_errors")
	assert.Contains(t, sql, "tbl IN (100102)")
	assert.Contains(t, sql, "LIMIT 5")
	params := f.ran[0].Parameters
	require.Len(t, params, 2)
	assert.Equal(t, "public", aws.ToString(params[0].Value), "names travel as parameters, never in the SQL")

	f.set("analytics", "table_id", []string{"oid"})
	_, err = s.ExecuteTool(context.Background(), clusterConfig(nil), request(toolListLoadErrors, map[string]any{"database": "analytics", "schema": "public", "table": "nope"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestListLoadErrorsServerless(t *testing.T) {
	f := newFake()
	f.set("analytics", "table_id", []string{"oid"}, []any{100102})
	f.set("analytics", "load_errors", colsLoadErrors)
	raw := clusterConfig(map[string]any{"workgroup_name": "reporting"})
	delete(raw, "cluster_identifier")
	_, err := f.source().ExecuteTool(context.Background(), raw, request(toolListLoadErrors, map[string]any{"database": "analytics", "schema": "public", "table": "orders"}))
	require.NoError(t, err)
	sql := aws.ToString(f.ran[1].Sql)
	assert.Contains(t, sql, "FROM sys_load_error_detail")
	assert.Contains(t, sql, "table_id IN (100102)")
	assert.Contains(t, sql, "LIMIT 20")
}
