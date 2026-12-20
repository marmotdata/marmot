package neo4j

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

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest((&Source{}).Tools()))
}

func toolConfig() pluginsdk.RawConfig {
	raw := baseConfig()
	raw["writable_databases"] = []any{"neo4j"}
	return raw
}

func indexRow(name, typ, label, prop, owner string) map[string]any {
	r := row("name", name, "type", typ, "labelsOrTypes", list(label), "properties", list(prop), "state", "ONLINE")
	if owner != "" {
		r["owningConstraint"] = owner
	}
	return r
}

// indexServer is a fake whose Product indexes follow the writes it receives.
func indexServer(initial ...map[string]any) *fakeConn {
	f := newFake()
	f.set("neo4j", labelIndexesQuery, initial...)
	f.set("neo4j", "SHOW INDEXES YIELD name, labelsOrTypes WHERE name = $name RETURN name, labelsOrTypes")
	f.onWrite = func(f *fakeConn, cypher string) {
		k := key("neo4j", labelIndexesQuery)
		switch {
		case strings.HasPrefix(cypher, "CREATE RANGE INDEX `marmot_Product_sku`"):
			f.rows[k] = append(f.rows[k], indexRow("marmot_Product_sku", "RANGE", "Product", "sku", ""))
		case cypher == "DROP INDEX `marmot_Product_sku`":
			var keep []map[string]any
			for _, r := range f.rows[k] {
				if r["name"] != "marmot_Product_sku" {
					keep = append(keep, r)
				}
			}
			f.rows[k] = append([]map[string]any{}, keep...)
		}
	}
	return f
}

func toolReq(tool, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: map[string]any{"database": "neo4j", "label": "Product", "property": "sku"},
		Identity: "user:ada@example.com", Origin: "task_run:42", Precondition: precondition}
}

func TestCreateAndDropIndexRoundTrip(t *testing.T) {
	f := indexServer(indexRow("product_title", "TEXT", "Product", "title", ""))
	s := sourceWith(f)
	ctx := context.Background()

	plan, err := s.PlanTool(ctx, toolConfig(), toolReq(toolCreateIndex, ""))
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/node-label/neo4j@prod/neo4j.product", plan.Target)
	assert.Equal(t, targetLabel, plan.TargetKind)
	assert.JSONEq(t, `{"index":"marmot_Product_sku","exists":false,"covering_indexes":[]}`, string(plan.Before))
	assert.JSONEq(t, `{"exists":true,"covering_indexes":["marmot_Product_sku"]}`, string(plan.After))
	assert.Equal(t, "CREATE RANGE INDEX `marmot_Product_sku` FOR (n:`Product`) ON (n.`sku`)", plan.Diff)
	assert.Empty(t, f.writes, "planning changes nothing")

	_, err = s.ExecuteTool(ctx, toolConfig(), toolReq(toolCreateIndex, "sha256:stale"))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.writes)

	res, err := s.ExecuteTool(ctx, toolConfig(), toolReq(toolCreateIndex, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, []string{"neo4j|CREATE RANGE INDEX `marmot_Product_sku` FOR (n:`Product`) ON (n.`sku`)"}, f.writes)
	assert.Equal(t, map[string]any{"app": "marmot", "marmot_origin": "task_run:42", "marmot_identity": "user:ada@example.com"}, f.metas[len(f.metas)-1])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDropIndex, res.Undo.Tool)

	_, err = s.PlanTool(ctx, toolConfig(), toolReq(toolCreateIndex, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "creating it twice is no change")

	undo, err := s.PlanTool(ctx, toolConfig(), pluginsdk.ToolRequest{Tool: res.Undo.Tool, Params: res.Undo.Params})
	require.NoError(t, err)
	_, err = s.ExecuteTool(ctx, toolConfig(), pluginsdk.ToolRequest{Tool: res.Undo.Tool, Params: res.Undo.Params, Precondition: undo.Precondition, Origin: "task_run:42", Identity: "user:ada@example.com"})
	require.NoError(t, err)
	assert.Equal(t, "neo4j|DROP INDEX `marmot_Product_sku`", f.writes[1])
}

func TestCreateIndexRefusesAPropertyAlreadyIndexed(t *testing.T) {
	f := indexServer(indexRow("product_sku", "RANGE", "Product", "sku", "product_sku_unique"))
	_, err := sourceWith(f).PlanTool(context.Background(), toolConfig(), toolReq(toolCreateIndex, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, "already covered by index product_sku")
}

func TestDropIndexLeavesOtherIndexesAlone(t *testing.T) {
	// No managed index: nothing to drop.
	_, err := sourceWith(indexServer(indexRow("product_sku", "RANGE", "Product", "sku", ""))).PlanTool(context.Background(), toolConfig(), toolReq(toolDropIndex, ""))
	assert.Equal(t, codes.NotFound, status.Code(err))

	// An index with the managed name but another shape was not made by create_index.
	f := indexServer(indexRow("marmot_Product_sku", "TEXT", "Product", "sku", ""))
	_, err = sourceWith(f).PlanTool(context.Background(), toolConfig(), toolReq(toolDropIndex, ""))
	assert.ErrorContains(t, err, "left alone")
	assert.Empty(t, f.writes)
}

func TestWriteToolsNeedAWritableDatabase(t *testing.T) {
	f := indexServer()
	_, err := sourceWith(f).PlanTool(context.Background(), baseConfig(), toolReq(toolCreateIndex, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	raw := toolConfig()
	raw["databases"] = []any{"other"}
	_, err = sourceWith(f).ExecuteTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolIndexStatus, Params: map[string]any{"database": "neo4j", "entity": "node_label", "name": "Product"}})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "reads stay within the catalogued databases too")
}

func TestReadTools(t *testing.T) {
	f := newFake()
	f.set("neo4j", "SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, state, populationPercent, owningConstraint",
		row("name", "knows_since", "type", "RANGE", "properties", list("since"), "state", "POPULATING", "populationPercent", 42.5))
	f.set("neo4j", "SHOW CONSTRAINTS YIELD name, type, entityType, labelsOrTypes, properties")
	res, err := sourceWith(f).ExecuteTool(context.Background(), baseConfig(), pluginsdk.ToolRequest{Tool: toolIndexStatus,
		Params: map[string]any{"database": "neo4j", "entity": "relationship_type", "name": "KNOWS"}})
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/relationship-type/neo4j@prod/neo4j.knows", res.Target)
	assert.JSONEq(t, `{"indexes":[{"name":"knows_since","type":"RANGE","properties":["since"],"state":"POPULATING","population_percent":42.5}],"constraints":[]}`, string(res.Output))

	f.plan = &explained{readOnly: true, plan: op("ProduceResults", "n", op("NodeIndexSeek", "RANGE INDEX n:Product(sku) WHERE sku = $autostring_0"))}
	res, err = sourceWith(f).ExecuteTool(context.Background(), baseConfig(), pluginsdk.ToolRequest{Tool: toolExplainProbe,
		Params: map[string]any{"database": "neo4j", "label": "Product", "property": "sku"}})
	require.NoError(t, err)
	var out struct {
		UsesIndex bool     `json:"uses_index"`
		Operators []string `json:"operators"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.True(t, out.UsesIndex)
	assert.Equal(t, []string{"ProduceResults: n", "NodeIndexSeek: RANGE INDEX n:Product(sku) WHERE sku = $autostring_0"}, out.Operators)
}
