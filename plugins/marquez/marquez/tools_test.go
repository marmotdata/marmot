package marquez

import (
	"context"
	"encoding/json"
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
	for _, s := range specs {
		assert.True(t, s.ReadOnly(), s.Name)
	}
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolJobRuns, map[string]any{"namespace": "shop-etl"}), true)
	assert.Error(t, err, "job is required")
}

func TestReadJobRuns(t *testing.T) {
	f := newFake(t)
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolJobRuns, map[string]any{"namespace": "shop-etl", "job": "orders_stream"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, kindJob, res.TargetKind)
	var out struct {
		Runs []map[string]any `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Runs, 1)
	assert.Equal(t, "0193a1b2-0000-7000-8000-000000000002", out.Runs[0]["run_id"])
	assert.Equal(t, "FAILED", out.Runs[0]["state"])
	assert.Equal(t, "Kafka broker unreachable", out.Runs[0]["error_message"])
	assert.Equal(t, []any{map[string]any{"namespace": "kafka://broker:9092", "name": "orders.events", "version": "d95743d0-ba3f-3302-9c52-ef4078870e1c"}}, out.Runs[0]["outputs"])

	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolJobRuns, map[string]any{"namespace": "shop-etl", "job": "missing"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolJobRuns, map[string]any{"namespace": "shop-etl", "job": ".."}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestReadDatasetVersions(t *testing.T) {
	f := newFake(t)
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolDatasetVersions, map[string]any{"namespace": "postgres://shop-db:5432", "dataset": "shop.public.orders", "limit": int64(5)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Versions []struct {
			Version string   `json:"version"`
			Columns []column `json:"columns"`
		} `json:"versions"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.NotEmpty(t, out.Versions)
	assert.NotEmpty(t, out.Versions[0].Version)
	assert.Equal(t, "amount", out.Versions[0].Columns[2].Name)
	assert.Contains(t, f.requests, "/api/v1/namespaces/postgres:%2F%2Fshop-db:5432/datasets/shop.public.orders/versions", "the namespace is one escaped path segment")
}

func TestPlanToolRefusesReads(t *testing.T) {
	_, err := (&Source{}).PlanTool(context.Background(), nil, toolReq(toolJobRuns, nil))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}
