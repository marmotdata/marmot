package powerbi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

const (
	wsMRN       = "mrn://asset/workspace/power-bi/" + testWS
	modelMRN    = "mrn://asset/semantic-model/power-bi/" + testDataset
	reportMRN   = "mrn://asset/report/power-bi/c6d072d1-ed20-4b60-8329-16c4b934203b"
	dashMRN     = "mrn://asset/dashboard/power-bi/80814ece-9302-49e3-b6bc-bad2f7a86c1a"
	dataflowMRN = "mrn://asset/dataflow/power-bi/" + testDataflow
	martMRN     = "mrn://asset/datamart/power-bi/9df8d63c-db5b-44c3-a8e3-9f8c8ec1eec2"
	lakeMRN     = "mrn://asset/lakehouse/power-bi/1a2b3c4d-0000-4000-8000-000000000001"
)

func tableAssetMRN(name string) string {
	return "mrn://asset/table/power-bi/" + testDataset + "." + strings.ToLower(name)
}

func TestDiscoverCataloguesTheScan(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)

	assets := byMRN(result)
	assert.ElementsMatch(t, []string{
		wsMRN, modelMRN, tableAssetMRN("DW_Revenues"), tableAssetMRN("Customers"), tableAssetMRN("Orders"),
		reportMRN, dashMRN, dataflowMRN, martMRN, lakeMRN,
	}, keys(assets), "the auto date table is left out")

	ws := assets[wsMRN]
	assert.Equal(t, "Workspace", ws.Type)
	assert.Equal(t, "Sales", *ws.Name)
	assert.Equal(t, map[string]any{
		"workspace_id": testWS, "type": "Workspace", "state": "Active", "is_on_dedicated_capacity": true,
		"capacity_id": "0f084df7-c13d-451b-af5f-ed0c466403b2", "url": "https://app.powerbi.com/groups/" + testWS,
	}, ws.Metadata)

	model := assets[modelMRN]
	assert.Equal(t, "Semantic Model", model.Type)
	assert.Equal(t, 3, model.Metadata["table_count"])
	assert.Equal(t, []string{"Sql"}, model.Metadata["datasource_types"])
	assert.Equal(t, "2020-06-10T10:00:00.000Z", model.Metadata["created_at"])

	revenues := assets[tableAssetMRN("DW_Revenues")]
	assert.Equal(t, "Table", revenues.Type)
	assert.Equal(t, modelMRN, *revenues.ParentMRN)
	assert.Equal(t, "My table", *revenues.Description)
	assert.JSONEq(t, `[{"column_name":"Amount","data_type":"Double","format_string":"0.00"},{"column_name":"RowNumber-2662979B","data_type":"Int64","is_hidden":true}]`, revenues.Schema["columns"])
	assert.JSONEq(t, `[{"name":"Total","expression":"SUM(DW_Revenues[Amount])","description":"Total revenue"}]`, revenues.Schema["measures"])
	assert.Equal(t, "Power Query M", *revenues.QueryLanguage)
	assert.Equal(t, 1, revenues.Metadata["measure_count"])

	report := assets[reportMRN]
	assert.Equal(t, "Certified", report.Metadata["endorsement"])
	assert.Equal(t, "https://app.powerbi.com/groups/"+testWS+"/reports/c6d072d1-ed20-4b60-8329-16c4b934203b", report.Metadata["url"])
	assert.Equal(t, 2, assets[dashMRN].Metadata["tile_count"])
	assert.Equal(t, "Lakehouse", assets[lakeMRN].Type)
	assert.Equal(t, "Raw files", *assets[lakeMRN].Description)

	got := edges(result)
	for _, want := range []string{
		wsMRN + " -CONTAINS-> " + modelMRN,
		wsMRN + " -CONTAINS-> " + lakeMRN,
		modelMRN + " -CONTAINS-> " + tableAssetMRN("Orders"),
		"mrn://asset/table/sql-server@host=sqlserver.database.windows.net:1433/db.db_schema.db_schema_item -FEEDS-> " + tableAssetMRN("DW_Revenues"),
		"mrn://asset/table/snowflake/sales.public.customers -FEEDS-> " + tableAssetMRN("Customers"),
		"mrn://asset/table/unity-catalog/main.sales.orders -FEEDS-> " + tableAssetMRN("Orders"),
		dataflowMRN + " -FEEDS-> " + modelMRN,
		dataflowMRN + " -FEEDS-> " + martMRN,
		"mrn://asset/database/sql-server@host=sqlserver.database.windows.net:1433/db -FEEDS-> " + dataflowMRN,
		modelMRN + " -FEEDS-> " + reportMRN,
		reportMRN + " -FEEDS-> " + dashMRN,
		modelMRN + " -FEEDS-> " + dashMRN,
	} {
		assert.Contains(t, got, want)
	}
	assert.Len(t, got, 18, "6 CONTAINS from the workspace, 3 from the model, 3 upstream tables, 6 between items:\n%s", strings.Join(got, "\n"))

	require.Len(t, f.scanBodies, 1)
	assert.Equal(t, []any{testWS}, f.scanBodies[0]["workspaces"])
	assert.Contains(t, f.requests, "GET /v1.0/myorg/admin/workspaces/modified?excludeInActiveWorkspaces=true&excludePersonalWorkspaces=true")
	assert.Contains(t, f.requests, "POST /v1.0/myorg/admin/workspaces/getInfo?datasetExpressions=true&datasetSchema=true&datasourceDetails=true&lineage=true")
	assert.Equal(t, 1, f.tokenCalls, "the token is reused")
}

func keys(m map[string]pluginsdk.Asset) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	first, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)
	f.statuses = []string{"Succeeded"}
	second, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(first), strip(second))
}

func TestDiscoverWithoutTables(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"include_tables": false}))
	require.NoError(t, err)
	assert.NotContains(t, keys(byMRN(result)), tableAssetMRN("Orders"))
	assert.Contains(t, edges(result), "mrn://asset/table/unity-catalog/main.sales.orders -FEEDS-> "+modelMRN, "upstream tables then feed the model")
}

func TestDiscoverOnlyConfiguredWorkspacesInBatchesOf100(t *testing.T) {
	f := newFake(t)
	f.scanResult = `{"workspaces": [], "datasourceInstances": []}`
	f.statuses = []string{"Succeeded"}
	var ids []any
	for i := 0; i < 150; i++ {
		ids = append(ids, fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
	}
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"workspaces": ids}))
	require.NoError(t, err)
	require.Len(t, f.scanBodies, 2)
	assert.Len(t, f.scanBodies[0]["workspaces"], 100)
	assert.Len(t, f.scanBodies[1]["workspaces"], 50)
	for _, r := range f.requests {
		assert.NotContains(t, r, "/workspaces/modified", "configured workspaces are not listed")
	}
}

func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	t.Run("schema error", func(t *testing.T) {
		f := newFake(t)
		f.scanResult = strings.Replace(scanFixture, `"name": "Revenue", `, `"name": "Revenue", "schemaRetrievalError": "Unable to retrieve schema", `, 1)
		_, err := f.source().Discover(context.Background(), secretConfig(nil))
		require.ErrorContains(t, err, "could not read its schema")
	})
	t.Run("failed scan", func(t *testing.T) {
		f := newFake(t)
		f.statuses = []string{"Failed"}
		_, err := f.source().Discover(context.Background(), secretConfig(nil))
		require.ErrorContains(t, err, "the scan could not finish")
	})
	t.Run("throttled once then served", func(t *testing.T) {
		f := newFake(t)
		f.throttleOnce = true
		_, err := f.source().Discover(context.Background(), secretConfig(nil))
		require.NoError(t, err)
	})
}

func TestSignInErrorsCarryNoSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"client_secret": "wrong-secret"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_client")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

// Connected, Marmot sets access_token before every call and the plugin uses it as it is, without signing in itself.
func TestConnectedPipelineUsesTheTokenMarmotSet(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "moa1.grant", "access_token": testToken})
	require.NoError(t, err)
	assert.Zero(t, f.tokenCalls)
	for _, a := range f.auths {
		assert.Equal(t, "Bearer "+testToken, a)
	}

	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "moa1.grant"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)
}

func TestValidate(t *testing.T) {
	s := &Source{}

	raw := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient}
	out, err := s.Validate(raw)
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"], "without a secret the plugin federates with Marmot's identity")

	out, err = s.Validate(secretConfig(map[string]any{"audience": "api://AzureADTokenExchange"}))
	require.NoError(t, err)
	assert.NotContains(t, out, "audience", "a client secret signs in by itself")

	_, err = s.Validate(pluginsdk.RawConfig{"connection": "moa1.grant"})
	require.NoError(t, err, "a connected pipeline needs no app registration")

	for name, cfg := range map[string]pluginsdk.RawConfig{
		"nothing":                 {},
		"bad client":              secretConfig(map[string]any{"client_id": "not-a-uuid"}),
		"bad workspace":           secretConfig(map[string]any{"workspaces": []any{"sales"}}),
		"bad tools":               secretConfig(map[string]any{"tools": map[string]any{"workspaces": []any{"x"}}}),
		"timeout":                 secretConfig(map[string]any{"scan_timeout_seconds": 5}),
		"federated domain tenant": {"tenant_id": "contoso.onmicrosoft.com", "client_id": testClient},
	} {
		_, err := s.Validate(cfg)
		assert.Error(t, err, name)
	}
}

func TestMetaAndSignIn(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec))
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range meta.ConfigSpec {
		fields[f.Name] = f
	}
	assert.True(t, fields["connection"].Hidden)
	assert.True(t, fields["connection"].Sensitive)
	assert.True(t, fields["client_secret"].Sensitive)
	assert.True(t, fields["access_token"].Sensitive)
	for _, name := range []string{"tenant_id", "client_id", "client_secret", "access_token"} {
		require.NotNil(t, fields[name].ShowWhen, name)
		assert.Equal(t, pluginsdk.ShowWhenUnset, fields[name].ShowWhen.Operator, name)
	}
	assert.Equal(t, "Discovery", fields["workspaces"].Group)
	assert.Equal(t, "Advanced", fields["scan_timeout_seconds"].Group)
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestItemType(t *testing.T) {
	for key, want := range map[string]string{
		"Lakehouse":            "Lakehouse",
		"warehouses":           "Warehouse",
		"datamarts":            "Datamart",
		"SQLAnalyticsEndpoint": "SQL Analytics Endpoint",
		"KQLDatabase":          "KQL Database",
		"Notebook":             "Notebook",
		"SemanticModel":        "Semantic Model",
	} {
		assert.Equal(t, want, itemType(key), key)
	}
}
