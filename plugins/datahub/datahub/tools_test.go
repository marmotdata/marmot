package datahub

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:2b9d3c1e-0000-4000-8000-000000000001"

func entityReq(urn string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: toolGetEntity, Identity: "user:ada@example.com", Origin: testOrigin, Params: map[string]any{"urn": urn}}
}

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	// The plugin has no write tools.
	for _, s := range specs {
		assert.True(t, s.ReadOnly(), s.Name)
	}
	_, err := pluginsdk.CheckToolRequest(specs, entityReq("not a urn"), true)
	assert.Error(t, err)
	_, err = pluginsdk.CheckToolRequest(specs, entityReq("urn:li:dataset:(urn:li:dataPlatform:snowflake,a.b.c,PROD)"), true)
	assert.NoError(t, err)
}

func TestReadEntity(t *testing.T) {
	f := newFake(t)
	urn := "urn:li:dataset:(urn:li:dataPlatform:snowflake,analytics.public.orders,PROD)"
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(map[string]any{"link_to_datahub": false}), entityReq(urn))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, kindEntity, res.TargetKind)

	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, urn, out["urn"])
	assert.Equal(t, "DATASET", out["type"])
	assert.Equal(t, "orders", out["name"])
	assert.Equal(t, "snowflake", out["platform"])
	assert.Equal(t, "Every order placed in the web shop", out["description"])
	assert.Equal(t, []any{"Alice Smith", "Data Engineering"}, out["owners"])
	assert.Equal(t, []any{"Tier1"}, out["tags"])
	assert.Equal(t, []any{"Customer"}, out["glossary_terms"])
	assert.Equal(t, "Commerce", out["domain"])
	// The tool always links to the entity's page.
	assert.Equal(t, f.server.URL+"/dataset/urn:li:dataset:%28urn:li:dataPlatform:snowflake%2Canalytics.public.orders%2CPROD%29", out["url"])

	calls := f.calls(opEntity)
	require.Len(t, calls, 1)
	assert.Equal(t, urn, calls[0].Variables["urn"])
}

func TestReadEntityNotFound(t *testing.T) {
	f := newFake(t)
	f.overrides[opEntity] = `{"data":{"entity":null}}`
	_, err := (&Source{}).ExecuteTool(t.Context(), f.config(nil), entityReq("urn:li:dataset:(urn:li:dataPlatform:x,y,PROD)"))
	assert.Equal(t, codes.NotFound, status.Code(err))

	_, err = (&Source{}).ExecuteTool(t.Context(), f.config(map[string]any{"token": "wrong"}), entityReq("urn:li:dataset:(urn:li:dataPlatform:x,y,PROD)"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestPlanToolRefuses(t *testing.T) {
	_, err := (&Source{}).PlanTool(t.Context(), nil, entityReq("urn:li:x:y"))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}
