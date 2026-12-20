package looker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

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

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	assert.True(t, byName[toolRunLook].ReadOnly())
	assert.True(t, byName[toolContentUsage].ReadOnly())
	assert.True(t, byName[toolValidateProject].ReadOnly())
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolSendScheduleNow].Reversibility)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolSendScheduleNow].Risk)
	assert.Equal(t, toolMoveLook, byName[toolMoveLook].Inverse)
	assert.Equal(t, toolMoveDashboard, byName[toolMoveDashboard].Inverse)
	assert.Equal(t, pluginsdk.RiskBounded, byName[toolMoveLook].Risk)

	// IDs cannot carry a path, and LookML dashboard IDs are not accepted.
	for tool, params := range map[string]map[string]any{
		toolRunLook:         {"look_id": "../users"},
		toolMoveDashboard:   {"dashboard_id": "ecommerce::overview", "folder_id": "6"},
		toolMoveLook:        {"look_id": "11", "folder_id": "6/../7"},
		toolValidateProject: {"project_id": "a/b"},
	} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(tool, params), true)
		assert.Error(t, err, tool)
	}
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolRunLook, map[string]any{"look_id": "11", "limit": 501}), false)
	assert.Error(t, err, "the row limit is bounded")
}

func TestRunLook(t *testing.T) {
	f := newFake(t)
	f.set("GET /looks/11/run/json", rawBody(`[{"orders.status":"complete","orders.count":3},{"orders.status":"pending","orders.count":1}]`))
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolRunLook, map[string]any{"look_id": "11", "limit": int64(1)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		RowCount  int              `json:"row_count"`
		Truncated bool             `json:"truncated"`
		Rows      []map[string]any `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	// The fake ignores the limit, so the plugin's own cut applies.
	assert.Equal(t, 1, out.RowCount)
	assert.Equal(t, []map[string]any{{"orders.status": "complete", "orders.count": float64(3)}}, out.Rows)
	assert.Equal(t, 1, f.count("GET /looks/11/run/json?limit=1"))

	_, err = f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolRunLook, map[string]any{"look_id": "99"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Equal(t, 1, f.count("GET /looks/99/run/json?limit=50"), "the default limit is 50")
}

func TestRunLookStaysUnderTheReadCap(t *testing.T) {
	f := newFake(t)
	big := strings.Repeat("x", 4000)
	var rows []string
	for i := 0; i < 100; i++ {
		rows = append(rows, fmt.Sprintf(`{"n":%d,"s":%q}`, i, big))
	}
	f.set("GET /looks/11/run/json", rawBody("["+strings.Join(rows, ",")+"]"))
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolRunLook, map[string]any{"look_id": "11", "limit": int64(100)}))
	require.NoError(t, err)
	assert.Less(t, len(res.Output), pluginsdk.MaxReadOutputBytes)
	var out struct {
		RowCount  int  `json:"row_count"`
		Truncated bool `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.True(t, out.Truncated)
	assert.Less(t, out.RowCount, 100)
	assert.NotEmpty(t, res.Warnings)
}

func TestContentUsage(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolContentUsage, map[string]any{"content_type": "look", "content_id": "11"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, float64(42), out["view_count"])
	assert.Equal(t, "2026-12-19T00:00:00.000+00:00", out["last_viewed_at"])

	res, err = f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolContentUsage, map[string]any{"content_type": "dashboard", "content_id": "31"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, float64(7), out["view_count"])
	assert.Equal(t, pluginsdk.TargetKind("looker/dashboard"), res.TargetKind)
}

func TestValidateProject(t *testing.T) {
	f := newFake(t)
	f.set("POST /projects/ecommerce/validate", j(`{"errors":[
		{"code":"unknown_field","severity":"error","kind":"lookml","message":"Unknown field orders.totl","file_path":"ecommerce/orders.view.lkml","line_number":12,"model_id":"ecommerce","explore":"orders"},
		{"severity":"warning","message":"Explore has no description"}
	],"project_digest":"abc"}`))
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolValidateProject, map[string]any{"project_id": "ecommerce"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Counts map[string]int   `json:"counts"`
		Errors []map[string]any `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, map[string]int{"error": 1, "warning": 1}, out.Counts)
	assert.Equal(t, "ecommerce/orders.view.lkml", out.Errors[0]["file_path"])
}

func TestSendScheduleNow(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolSendScheduleNow, map[string]any{"scheduled_plan_id": "41"})

	p, err := s.PlanTool(ctx, f.config(nil), req)
	require.NoError(t, err)
	assert.Zero(t, f.count("POST /scheduled_plans/41/run_once"), "planning sends nothing")
	assert.Contains(t, string(p.After), "finance@example.com")
	assert.NotContains(t, string(p.After), "token=secret", "webhook addresses may hold secrets")
	assert.Contains(t, p.Summary, "2 destinations")

	// Without the plan's precondition the run is refused.
	req.Precondition = "v1:00"
	_, err = s.ExecuteTool(ctx, f.config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Zero(t, f.count("POST /scheduled_plans/41/run_once"))

	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, f.config(nil), req)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	assert.Equal(t, 1, f.count("POST /scheduled_plans/41/run_once"))

	// A schedule someone changed after the plan is stale.
	f.mu.Lock()
	f.routes["GET /scheduled_plans/41"].(map[string]any)["updated_at"] = "2026-12-20T00:00:00.000+00:00"
	f.mu.Unlock()
	_, err = s.ExecuteTool(ctx, f.config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.count("POST /scheduled_plans/41/run_once"))

	_, err = s.PlanTool(ctx, f.config(nil), toolReq(toolSendScheduleNow, map[string]any{"scheduled_plan_id": "42"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a disabled schedule is refused")
}

func TestMoveLookAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolMoveLook, map[string]any{"look_id": "11", "folder_id": "6"})

	p, err := s.PlanTool(ctx, f.config(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "look/11", p.Target)
	assert.Contains(t, p.Diff, "- folder: Finance (5)")
	assert.Contains(t, p.Diff, "+ folder: Marketing (6)")
	assert.Zero(t, f.count("PATCH "), "planning changes nothing")

	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, f.config(nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"folder_id":"6"}`, f.bodies["PATCH /looks/11"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolMoveLook, res.Undo.Tool)
	assert.Equal(t, map[string]any{"look_id": "11", "folder_id": "5"}, res.Undo.Params)

	// Executing the same plan again is stale: the Look has moved.
	_, err = s.ExecuteTool(ctx, f.config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	up, err := s.PlanTool(ctx, f.config(nil), undo)
	require.NoError(t, err)
	undo.Precondition = up.Precondition
	_, err = s.ExecuteTool(ctx, f.config(nil), undo)
	require.NoError(t, err)
	assert.JSONEq(t, `{"folder_id":"5"}`, f.bodies["PATCH /looks/11"])
}

func TestMoveRefusals(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	f.set("GET /looks/12", j(`{"id":"12","title":"Private","folder_id":"7"}`))
	for name, req := range map[string]pluginsdk.ToolRequest{
		"same folder":          toolReq(toolMoveLook, map[string]any{"look_id": "11", "folder_id": "5"}),
		"into a personal one":  toolReq(toolMoveLook, map[string]any{"look_id": "11", "folder_id": "7"}),
		"out of a personal":    toolReq(toolMoveLook, map[string]any{"look_id": "12", "folder_id": "6"}),
		"into an embed folder": toolReq(toolMoveDashboard, map[string]any{"dashboard_id": "31", "folder_id": "8"}),
		"into the users root":  toolReq(toolMoveDashboard, map[string]any{"dashboard_id": "31", "folder_id": "2"}),
		"a missing folder":     toolReq(toolMoveDashboard, map[string]any{"dashboard_id": "31", "folder_id": "404"}),
	} {
		_, err := s.PlanTool(ctx, f.config(nil), req)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
	}
	_, err := s.PlanTool(ctx, f.config(nil), toolReq(toolMoveLook, map[string]any{"look_id": "77", "folder_id": "6"}))
	assert.Equal(t, codes.NotFound, status.Code(err))

	f.failWith("GET /dashboards/31", http.StatusForbidden)
	_, err = s.PlanTool(ctx, f.config(nil), toolReq(toolMoveDashboard, map[string]any{"dashboard_id": "31", "folder_id": "6"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Zero(t, f.count("PATCH "))
}

func TestMoveDashboard(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolMoveDashboard, map[string]any{"dashboard_id": "31", "folder_id": "6"})
	p, err := s.PlanTool(ctx, f.config(nil), req)
	require.NoError(t, err)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, f.config(nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"folder_id":"6"}`, f.bodies["PATCH /dashboards/31"])
	assert.Equal(t, map[string]any{"dashboard_id": "31", "folder_id": "5"}, res.Undo.Params)
}
