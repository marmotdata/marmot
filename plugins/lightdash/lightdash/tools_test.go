package lightdash

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:5e1f0000-0000-4000-8000-000000000001"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func allowAll() map[string]any {
	return map[string]any{"tools": map[string]any{"allowed_writes": []any{toolSendDelivery, toolMoveChart, toolMoveDashboard, toolRefreshProject}}}
}

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	assert.True(t, byName[toolRunChart].ReadOnly())
	assert.True(t, byName[toolValidation].ReadOnly())
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolSendDelivery].Reversibility)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolSendDelivery].Risk)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolRefreshProject].Risk)
	assert.Equal(t, toolMoveChart, byName[toolMoveChart].Inverse)
	assert.Equal(t, toolMoveDashboard, byName[toolMoveDashboard].Inverse)
	assert.Equal(t, pluginsdk.RiskBounded, byName[toolMoveDashboard].Risk)
	for _, s := range specs {
		assert.Equal(t, !s.ReadOnly(), contains(writeTools, s.Name), s.Name)
	}

	// UUIDs cannot carry a path.
	for tool, params := range map[string]map[string]any{
		toolRunChart:     {"project_uuid": projUUID, "chart_uuid": "../../org"},
		toolMoveChart:    {"project_uuid": projUUID, "chart_uuid": ordersChart, "space_uuid": sharedUUID + "/x"},
		toolValidation:   {"project_uuid": "a/b"},
		toolSendDelivery: {"scheduler_uuid": "1"},
	} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(tool, params), true)
		assert.Error(t, err, tool)
	}
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolRunChart, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart, "limit": 501}), false)
	assert.Error(t, err, "the row limit is bounded")
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestRunChart(t *testing.T) {
	f := newFake(t)
	path := "GET /api/v2/projects/" + projUUID + "/query/" + queryUUID
	f.set(path, j(`{"queryUuid":"`+queryUUID+`","status":"executing"}`))
	src := f.source()
	done := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.set(path, j(`{"queryUuid":"`+queryUUID+`","status":"ready","columns":{},"metadata":{},"pivotDetails":null,
			"rows":[{"orders_status":{"value":{"raw":"complete","formatted":"complete"}},"orders_total_revenue":{"value":{"raw":30.5,"formatted":"$30.50"}}},
			        {"orders_status":{"value":{"raw":null,"formatted":"∅"}},"orders_total_revenue":{"value":{"raw":2,"formatted":"$2.00"}}}]}`))
		close(done)
	}()
	res, err := src.ExecuteTool(context.Background(), f.config(nil), toolReq(toolRunChart, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart, "limit": int64(1)}))
	<-done
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		RowCount int              `json:"row_count"`
		Rows     []map[string]any `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	// The fake ignores the limit, so the plugin's own cut applies.
	assert.Equal(t, 1, out.RowCount)
	assert.Equal(t, []map[string]any{{"orders_status": "complete", "orders_total_revenue": 30.5}}, out.Rows)
	assert.JSONEq(t, `{"chartUuid":"`+ordersChart+`","limit":1}`, f.bodies["POST /api/v2/projects/"+projUUID+"/query/chart"])
	assert.GreaterOrEqual(t, f.count(path+"?page=1&pageSize=1"), 2)
}

func TestRunChartQueryError(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v2/projects/"+projUUID+"/query/"+queryUUID, j(`{"queryUuid":"`+queryUUID+`","status":"error","error":"column does not exist"}`))
	_, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolRunChart, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "column does not exist")
}

func TestRunChartStaysUnderTheReadCap(t *testing.T) {
	f := newFake(t)
	big := strings.Repeat("x", 4000)
	var rows []string
	for i := 0; i < 100; i++ {
		rows = append(rows, `{"c":{"value":{"raw":"`+big+`","formatted":""}}}`)
	}
	f.set("GET /api/v2/projects/"+projUUID+"/query/"+queryUUID, j(`{"queryUuid":"`+queryUUID+`","status":"ready","rows":[`+strings.Join(rows, ",")+`]}`))
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolRunChart, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart, "limit": int64(100)}))
	require.NoError(t, err)
	assert.Less(t, len(res.Output), pluginsdk.MaxReadOutputBytes)
	assert.NotEmpty(t, res.Warnings)
}

func TestValidationResults(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/projects/"+projUUID+"/validate", j(`[
		{"validationUuid":"v1","source":"chart","errorType":"dimension","error":"Dimension orders_status no longer exists","name":"Orders by status","chartUuid":"`+ordersChart+`","projectUuid":"`+projUUID+`","createdAt":"2026-03-01T00:00:00Z","chartViews":3},
		{"validationUuid":"v2","source":"table","errorType":"model","error":"Model payments failed to compile","name":"payments","projectUuid":"`+projUUID+`","createdAt":"2026-03-01T00:00:00Z"}
	]`))
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolValidation, map[string]any{"project_uuid": projUUID}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Counts map[string]int    `json:"counts"`
		Errors []validationError `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, map[string]int{"chart": 1, "table": 1}, out.Counts)
	assert.Len(t, out.Errors, 2)
}

func TestWritesNeedTheAllowList(t *testing.T) {
	f := newFake(t)
	req := toolReq(toolMoveChart, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart, "space_uuid": sharedUUID})
	_, err := f.source().PlanTool(context.Background(), f.config(nil), req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	req.Precondition = "v1:x"
	_, err = f.source().ExecuteTool(context.Background(), f.config(nil), req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Zero(t, f.count("POST /api/v2/content/"+projUUID+"/move"))
}

func TestMoveChartAndUndo(t *testing.T) {
	f := newFake(t)
	src := f.source()
	cfg := f.config(allowAll())
	req := toolReq(toolMoveChart, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart, "space_uuid": sharedUUID})
	p, err := src.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, `Move chart "Orders by status" (`+ordersChart+`) from space "Finance" to space "Shared"`, p.Summary)
	assert.NotEmpty(t, p.Precondition)

	// A stale precondition is refused.
	stale := req
	stale.Precondition = "v1:00"
	_, err = src.ExecuteTool(context.Background(), cfg, stale)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	req.Precondition = p.Precondition
	res, err := src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"action":{"type":"move","targetSpaceUuid":"`+sharedUUID+`"},"item":{"contentType":"chart","source":"dbt_explore","uuid":"`+ordersChart+`"}}`, f.bodies["POST /api/v2/content/"+projUUID+"/move"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"project_uuid": projUUID, "chart_uuid": ordersChart, "space_uuid": financeUUID}, res.Undo.Params)

	// Running it again is refused: the chart is already there.
	_, err = src.PlanTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	up, err := src.PlanTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	undo.Precondition = up.Precondition
	_, err = src.ExecuteTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	assert.Equal(t, 2, f.count("POST /api/v2/content/"+projUUID+"/move"))
}

func TestMoveRefusals(t *testing.T) {
	f := newFake(t)
	src := f.source()
	cfg := f.config(allowAll())
	_, err := src.PlanTool(context.Background(), cfg, toolReq(toolMoveChart, map[string]any{"project_uuid": projUUID, "chart_uuid": tileChart, "space_uuid": financeUUID}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a chart saved in a dashboard")
	_, err = src.PlanTool(context.Background(), cfg, toolReq(toolMoveDashboard, map[string]any{"project_uuid": projUUID, "dashboard_uuid": dashUUID, "space_uuid": "5a000000-0000-4000-8000-0000000000ff"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a space outside the project")
	_, err = src.PlanTool(context.Background(), cfg, toolReq(toolMoveDashboard, map[string]any{"project_uuid": projUUID, "dashboard_uuid": "d0000000-0000-4000-8000-0000000000ff", "space_uuid": financeUUID}))
	assert.Equal(t, codes.NotFound, status.Code(err))

	p, err := src.PlanTool(context.Background(), cfg, toolReq(toolMoveDashboard, map[string]any{"project_uuid": projUUID, "dashboard_uuid": dashUUID, "space_uuid": financeUUID}))
	require.NoError(t, err)
	assert.Contains(t, p.Diff, "+ space: Finance")
}

func TestSendScheduledDelivery(t *testing.T) {
	f := newFake(t)
	src := f.source()
	cfg := f.config(allowAll())
	req := toolReq(toolSendDelivery, map[string]any{"scheduler_uuid": schedUUID})
	p, err := src.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Contains(t, string(p.After), "finance@example.com")
	assert.Contains(t, string(p.After), "C123")
	assert.NotContains(t, string(p.After), "secret", "webhook URLs are never shown")
	req.Precondition = p.Precondition
	res, err := src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Contains(t, string(res.After), "job-1")
	assert.Equal(t, 1, f.count("POST /api/v1/schedulers/"+schedUUID+"/send"))

	f.set("GET /api/v1/schedulers/"+schedUUID, j(`{"schedulerUuid":"`+schedUUID+`","name":"Weekly orders","enabled":false,"targets":[{"recipient":"a@example.com"}]}`))
	_, err = src.PlanTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = src.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.count("POST /api/v1/schedulers/"+schedUUID+"/send"))
}

func TestRefreshDBTProject(t *testing.T) {
	f := newFake(t)
	src := f.source()
	cfg := f.config(allowAll())
	req := toolReq(toolRefreshProject, map[string]any{"project_uuid": projUUID})
	p, err := src.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Contains(t, p.Summary, "from github")
	req.Precondition = p.Precondition
	res, err := src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Contains(t, string(res.After), "job-2")

	f.set("GET /api/v1/projects/"+projUUID, j(`{"projectUuid":"`+projUUID+`","name":"Jaffle shop","dbtConnection":{"type":"none"},"warehouseConnection":{"type":"postgres"}}`))
	_, err = src.PlanTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a CLI-deployed project has nothing to pull")
}
