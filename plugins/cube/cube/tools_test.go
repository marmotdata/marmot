package cube

import (
	"context"
	"encoding/json"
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
	assert.True(t, byName[toolQuery].ReadOnly())
	assert.True(t, byName[toolGeneratedSQL].ReadOnly())
	assert.Equal(t, pluginsdk.ReversibilitySelfHealing, byName[toolBuildPreAgg].Reversibility)
	assert.Equal(t, pluginsdk.RiskBounded, byName[toolBuildPreAgg].Risk)

	for name, c := range map[string]struct {
		tool   string
		params map[string]any
	}{
		"limit too high":         {toolQuery, map[string]any{"measures": "orders.count", "limit": 501}},
		"limit too low":          {toolQuery, map[string]any{"measures": "orders.count", "limit": 0}},
		"member is not a name":   {toolQuery, map[string]any{"measures": "orders.count; drop"}},
		"member without cube":    {toolQuery, map[string]any{"dimensions": "status"}},
		"bad date":               {toolQuery, map[string]any{"time_dimension": "orders.created_at", "date_from": "yesterday", "date_to": "2026-01-01"}},
		"bad granularity":        {toolQuery, map[string]any{"time_dimension": "orders.created_at", "granularity": "fortnight"}},
		"bad operator":           {toolQuery, map[string]any{"measures": "orders.count", "filter_member": "orders.status", "filter_operator": "like"}},
		"sql takes no limit":     {toolGeneratedSQL, map[string]any{"measures": "orders.count", "limit": 5}},
		"pre-aggregation path":   {toolBuildPreAgg, map[string]any{"pre_aggregation": "orders/../x"}},
		"pre-aggregation needed": {toolBuildPreAgg, map[string]any{}},
	} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(c.tool, c.params), false)
		assert.Error(t, err, name)
	}
}

func TestRunSemanticQuery(t *testing.T) {
	f := newFake(t)
	f.load = []string{`{"data":[{"orders.status":"completed","orders.created_at.month":"2026-01-01T00:00:00.000","orders.count":"2"}],"dataSource":"default","dbType":"postgres",
		"annotation":{"measures":{"orders.count":{"title":"Orders Count","type":"number"}},"dimensions":{"orders.status":{"title":"Orders Status","type":"string"}},"timeDimensions":{"orders.created_at.month":{"title":"Orders Created at","type":"time"}}},
		"usedPreAggregations":{"dev_pre_aggregations.orders_daily_by_status":{"preAggregationId":"orders.daily_by_status"}}}`}
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolQuery, map[string]any{
		"measures": "orders.count", "dimensions": "orders.status", "segments": "orders.completed",
		"time_dimension": "orders.created_at", "granularity": "month", "date_from": "2026-01-01", "date_to": "2026-03-31",
		"filter_member": "orders.status", "filter_operator": "notEquals", "filter_value": "cancelled",
		"order_by": "orders.count", "order": "desc", "limit": int64(5),
	}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Empty(t, res.Before)

	var out struct {
		Columns  []queryColumn `json:"columns"`
		Rows     [][]any       `json:"rows"`
		RowCount int           `json:"row_count"`
		PreAggs  []string      `json:"used_pre_aggregations"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, []queryColumn{
		{Name: "orders.status", Title: "Orders Status", Type: "string"},
		{Name: "orders.created_at.month", Title: "Orders Created at", Type: "time"},
		{Name: "orders.count", Title: "Orders Count", Type: "number"},
	}, out.Columns)
	assert.Equal(t, [][]any{{"completed", "2026-01-01T00:00:00.000", "2"}}, out.Rows)
	assert.Equal(t, []string{"orders.daily_by_status"}, out.PreAggs)

	f.mu.Lock()
	sent := f.bodies[len(f.bodies)-1]
	reqID := f.headers[len(f.headers)-1].Get("X-Request-Id")
	f.mu.Unlock()
	assert.JSONEq(t, `{"query":{"measures":["orders.count"],"dimensions":["orders.status"],"segments":["orders.completed"],
		"timeDimensions":[{"dimension":"orders.created_at","granularity":"month","dateRange":["2026-01-01","2026-03-31"]}],
		"filters":[{"member":"orders.status","operator":"notEquals","values":["cancelled"]}],"order":[["orders.count","desc"]],"limit":5}}`, sent)
	assert.True(t, strings.HasPrefix(reqID, "task_run:5e1f0000-0000-4000-8000-000000000001-"), reqID)
}

func TestRunSemanticQueryRefusesUnknownMembers(t *testing.T) {
	f := newFake(t)
	for name, params := range map[string]map[string]any{
		"unknown measure":        {"measures": "orders.revenue"},
		"dimension as measure":   {"measures": "orders.status"},
		"measure as dimension":   {"dimensions": "orders.count"},
		"not a time dimension":   {"time_dimension": "orders.status", "granularity": "day"},
		"unknown segment":        {"measures": "orders.count", "segments": "orders.big"},
		"order not in query":     {"measures": "orders.count", "order_by": "orders.status"},
		"nothing selected":       {"segments": "orders.completed"},
		"filter needs operator":  {"measures": "orders.count", "filter_member": "orders.status"},
		"filter needs value":     {"measures": "orders.count", "filter_member": "orders.status", "filter_operator": "equals"},
		"range needs both ends":  {"time_dimension": "orders.created_at", "date_from": "2026-01-01"},
		"granularity needs time": {"measures": "orders.count", "granularity": "day"},
		"listed twice":           {"measures": "orders.count, orders.count"},
	} {
		_, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolQuery, params))
		require.Error(t, err, name)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
	}
	for _, r := range f.requestLog() {
		assert.NotEqual(t, "POST /load", r, "a refused query never reaches Cube")
	}
}

func TestGetGeneratedSQL(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolGeneratedSQL, map[string]any{
		"measures": "orders.count", "filter_member": "orders.status", "filter_operator": "equals", "filter_value": "completed",
	}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, `SELECT count("orders".id) "orders__count" FROM shop.orders AS "orders" WHERE ("orders".status = $1) LIMIT 10`, out["sql"])
	assert.Equal(t, []any{"completed"}, out["params"])
	assert.Equal(t, "default", out["data_source"])
	for _, r := range f.requestLog() {
		assert.NotEqual(t, "POST /load", r)
	}
}

func TestBuildPreAggregation(t *testing.T) {
	f := newFake(t)
	buildPollPause = 0
	cfg := f.config(map[string]any{"allow_pre_aggregation_builds": true, "security_context": map[string]any{"tenant": "acme"}})
	req := toolReq(toolBuildPreAgg, map[string]any{"pre_aggregation": "orders.daily_by_status"})

	plan, err := f.source().PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, "pre_aggregation/orders.daily_by_status", plan.Target)
	assert.Equal(t, kindPreAggregation, plan.TargetKind)
	assert.Contains(t, plan.Summary, "UTC")
	assert.NotEmpty(t, plan.Precondition)
	assert.Empty(t, f.jobs, "planning starts no build")

	// A stale precondition is refused and starts nothing.
	stale := req
	stale.Precondition = "v1:00"
	_, err = f.source().ExecuteTool(context.Background(), cfg, stale)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.jobs)

	req.Precondition = plan.Precondition
	res, err := f.source().ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "1 done")
	assert.Nil(t, res.Undo)
	require.Len(t, f.jobs, 2)
	assert.Equal(t, "post", f.jobs[0]["action"])
	assert.Equal(t, map[string]any{
		"preAggregations": []any{"orders.daily_by_status"},
		"contexts":        []any{map[string]any{"securityContext": map[string]any{"tenant": "acme"}}},
		"timezones":       []any{"UTC"},
	}, f.jobs[0]["selector"])
	assert.Equal(t, "get", f.jobs[1]["action"])
}

func TestBuildPreAggregationRefusals(t *testing.T) {
	f := newFake(t)
	// Off by default.
	_, err := f.source().PlanTool(context.Background(), f.config(nil), toolReq(toolBuildPreAgg, map[string]any{"pre_aggregation": "orders.daily_by_status"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	allowed := f.config(map[string]any{"allow_pre_aggregation_builds": true})
	for _, id := range []string{"orders.nope", "nope.daily", "sales.daily_by_status"} {
		_, err := f.source().PlanTool(context.Background(), allowed, toolReq(toolBuildPreAgg, map[string]any{"pre_aggregation": id}))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), id)
	}
	_, err = f.source().PlanTool(context.Background(), allowed, toolReq(toolQuery, map[string]any{"measures": "orders.count"}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "a read has no plan")
	assert.Empty(t, f.jobs)
}
