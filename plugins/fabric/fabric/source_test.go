package fabric

import (
	"context"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		require.NotContains(t, out, *a.MRN, "duplicate asset")
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func m(assetType string, path ...string) string {
	return (&Config{}).AssetMRN(assetType, mrnProvider, path...)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.throttleOnce = true
	res, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"read_definitions": true}))
	require.NoError(t, err)
	got := assetsByMRN(t, res)

	ws := m(workspaceType, testWS)
	lake := m(lakehouseType, testLake)
	lakeSQL := m(sqlEndpointType, testLakeSQL)
	wh := m(warehouseType, testWH)
	mirror := m(mirroredDatabaseType, testMirror)
	orders := m(tableType, testLake, "dbo", "orders")
	customers := m(tableType, testLake, "dbo", "customers")
	mirrored := m(tableType, testMirror, "PUBLIC", "CUSTOMERS")

	assert.Equal(t, "mrn://asset/workspace/power-bi/"+testWS, ws, "the workspace MRN is the powerbi plugin's")
	assert.Equal(t, "mrn://asset/table/power-bi/"+testLake+".dbo.orders", orders)

	// 1 workspace, 12 items (the semantic model is left to powerbi), 2 lakehouse tables, 1 mirrored table.
	assert.Len(t, got, 16)
	assert.NotContains(t, got, m("Semantic Model", testModel))

	w := got[ws]
	assert.Equal(t, "Data engineering", *w.Name)
	assert.Equal(t, []string{"Fabric"}, w.Providers)
	assert.Equal(t, map[string]any{"workspace_id": testWS, "type": "Workspace", "capacity_id": "55555555-5555-4555-8555-000000000001", "capacity_region": "West Europe", "url": "https://app.fabric.microsoft.com/groups/" + testWS}, w.Metadata)

	l := got[lake]
	assert.Equal(t, "Lakehouse", l.Type)
	assert.Equal(t, "Raw and curated sales", *l.Description)
	assert.Equal(t, map[string]any{
		"item_id": testLake, "item_type": "Lakehouse", "workspace_id": testWS, "workspace": "Data engineering",
		"sensitivity_label_id": "b7b4f4d9-3f0d-4b3e-8f3d-4f6d3f4f3f4f",
		"onelake_tables_path":  "https://onelake.dfs.fabric.microsoft.com/" + testWS + "/" + testLake + "/Tables",
		"onelake_files_path":   "https://onelake.dfs.fabric.microsoft.com/" + testWS + "/" + testLake + "/Files",
		"sql_endpoint_id":      testLakeSQL, "connection_string": "abc.datawarehouse.fabric.microsoft.com",
	}, l.Metadata)

	whA := got[wh]
	assert.Equal(t, "2026-01-04T08:00:00.00", whA.Metadata["created_at"])
	assert.NotContains(t, whA.Metadata, "last_updated", "a drifting time is never metadata")

	assert.Equal(t, "Snowflake", got[mirror].Metadata["source_type"])
	assert.Equal(t, "SALES", got[mirror].Metadata["source_database"])
	assert.Equal(t, "ReadWrite", got[m(kqlDatabaseType, testKQL)].Metadata["database_type"])

	c := got[customers]
	assert.Equal(t, lake, *c.ParentMRN)
	assert.Equal(t, map[string]any{
		"item_id": testLake, "item": "sales_lake", "workspace_id": testWS, "schema": "dbo", "table_type": "External", "format": "Delta",
		"location":      "abfss://" + testWS + "@onelake.dfs.fabric.microsoft.com/" + testLake + "/Tables/customers",
		"shortcut_type": "AdlsGen2", "shortcut_location": "https://contosolake.dfs.core.windows.net/raw/customers",
	}, c.Metadata)
	assert.Equal(t, "PUBLIC", got[mirrored].Metadata["source_schema"])

	e := edges(res)
	for _, want := range []string{
		ws + " -CONTAINS-> " + lake,
		ws + " -CONTAINS-> " + m(environmentType, testEnv),
		ws + " -CONTAINS-> " + m(eventstreamType, testES),
		lake + " -FEEDS-> " + lakeSQL,
		mirror + " -FEEDS-> " + m(sqlEndpointType, testMirSQL),
		m(eventhouseType, testEH) + " -CONTAINS-> " + m(kqlDatabaseType, testKQL),
		lake + " -CONTAINS-> " + orders,
		lake + " -CONTAINS-> " + customers,
		"mrn://asset/container/azureblob@host=contosolake.blob.core.windows.net/raw -FEEDS-> " + customers,
		"mrn://asset/bucket/s3/my-bucket -FEEDS-> " + lake,
		wh + " -FEEDS-> " + lake,
		m(tableType, testWH, "sales", "ledger") + " -FEEDS-> " + lake,
		mirror + " -CONTAINS-> " + mirrored,
		"mrn://asset/table/snowflake/sales.public.customers -FEEDS-> " + mirrored,
		m(dataPipelineType, testPipeline) + " -DEPENDS_ON-> " + m(notebookType, testNotebook),
		m(dataPipelineType, testPipeline) + " -DEPENDS_ON-> " + m(sparkJobDefinitionType, testSJD),
		m(dataPipelineType, testPipeline) + " -DEPENDS_ON-> " + m(semanticModelType, testModel),
	} {
		assert.Contains(t, e, want)
	}
	// 12 items in the workspace, 2+1 tables, 2 SQL endpoints, 1 KQL database, 4 shortcut edges, 1 mirror source, 3 pipeline steps.
	assert.Len(t, e, 12+3+2+1+4+1+3)

	// The continuationUri points elsewhere; the plugin pages by token on its own base.
	assert.Contains(t, f.requests, "GET /v1/workspaces?continuationToken=page2")
	for _, r := range f.requests {
		assert.NotContains(t, r, "elsewhere")
	}
	assert.Equal(t, 1, f.tokenCalls)
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	cfg := secretConfig(map[string]any{"read_definitions": true})
	a, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	f.opPolls = 0
	b, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, edges(a), edges(b))
	for i := range a.Assets {
		assert.Equal(t, *a.Assets[i].MRN, *b.Assets[i].MRN)
		assert.Equal(t, a.Assets[i].Metadata, b.Assets[i].Metadata)
	}
}

func TestDiscoverWithoutDefinitionsReadsNoDefinition(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"workspaces": []any{strings.ToUpper(testWS)}}))
	require.NoError(t, err)
	for _, r := range f.requests {
		assert.NotContains(t, r, "getDefinition")
		assert.NotEqual(t, "GET /v1/workspaces?", r, "configured workspaces are read one by one")
	}
	assert.NotContains(t, assetsByMRN(t, res)[m(mirroredDatabaseType, testMirror)].Metadata, "source_type")
	for _, e := range edges(res) {
		assert.NotContains(t, e, "DEPENDS_ON")
		assert.NotContains(t, e, "snowflake")
	}
}

func TestDiscoverWithoutTablesOrShortcuts(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"include_tables": false, "include_shortcuts": false}))
	require.NoError(t, err)
	for _, a := range res.Assets {
		assert.NotEqual(t, tableType, a.Type)
	}
	for _, r := range f.requests {
		assert.NotContains(t, r, "/tables")
		assert.NotContains(t, r, "/shortcuts")
		assert.NotContains(t, r, "getTablesMirroringStatus")
	}
}

// A table listing the plugin cannot read fails the run instead of sending the lakehouse without its tables (R-PLUGIN-8).
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	f := newFake(t)
	f.failTables = true
	_, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing the tables of lakehouse sales_lake")
	assert.Contains(t, err.Error(), "InsufficientPrivileges")
}

func TestSignInFailureHidesTheSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"client_secret": "wrong-secret"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_client")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestAccessTokenSkipsSignIn(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"access_token": testToken, "include_tables": false, "include_shortcuts": false})
	require.NoError(t, err)
	assert.Zero(t, f.tokenCalls)
}

func TestConnectionWithoutTokenIsRefused(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn-1"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.requests)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name  string
		cfg   pluginsdk.RawConfig
		error string
	}{
		{"secret", secretConfig(nil), ""},
		{"domain tenant", pluginsdk.RawConfig{"tenant_id": "contoso.onmicrosoft.com", "client_id": testClient, "client_secret": "x"}, ""},
		{"token", pluginsdk.RawConfig{"access_token": "t"}, ""},
		{"nothing", pluginsdk.RawConfig{}, "set tenant_id and client_id"},
		{"bad client", pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": "nope", "client_secret": "x"}, "client_id must be"},
		{"bad tenant", pluginsdk.RawConfig{"tenant_id": "a b", "client_id": testClient, "client_secret": "x"}, "tenant_id must be"},
		{"bad workspace", secretConfig(map[string]any{"workspaces": []any{"x"}}), "is not a workspace ID"},
		{"bad tools workspace", secretConfig(map[string]any{"tools": map[string]any{"workspaces": []any{"x"}}}), "is not a workspace ID"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := s.Validate(c.cfg)
			if c.error == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.error)
		})
	}

	out, err := s.Validate(pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"], "no secret signs in with Marmot's identity")
}

func TestDefaults(t *testing.T) {
	c, err := parseConfig(secretConfig(nil))
	require.NoError(t, err)
	assert.True(t, c.IncludeTables)
	assert.True(t, c.IncludeShortcuts)
	assert.False(t, c.ReadDefinitions)
	c, err = parseConfig(secretConfig(map[string]any{"include_tables": false}))
	require.NoError(t, err)
	assert.False(t, c.IncludeTables)
}

func TestMeta(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	var ids []string
	for _, s := range meta.SignIn {
		ids = append(ids, s.ID)
	}
	assert.True(t, slices.Contains(ids, signInSecret))
	assert.True(t, slices.Contains(ids, signInFederated))
}

func TestPipelineInvocations(t *testing.T) {
	inv, err := pipelineInvocations([]byte(pipelineContent))
	require.NoError(t, err)
	assert.Equal(t, []invocation{
		{notebookType, testNotebook}, {sparkJobDefinitionType, testSJD}, {semanticModelType, testModel},
	}, inv)

	inv, err = pipelineInvocations([]byte(`{"properties":{"activities":[
	  {"type":"IfCondition","typeProperties":{"ifTrueActivities":[{"type":"InvokePipeline","typeProperties":{"pipelineId":"` + testPipeline + `"}}],
	   "ifFalseActivities":[{"type":"RefreshDataflow","typeProperties":{"dataflowId":"` + testEnv + `"}}]}},
	  {"type":"Switch","typeProperties":{"cases":[{"value":"a","activities":[{"type":"ExecutePipeline","typeProperties":{"pipeline":{"referenceName":"` + testSJD + `","type":"PipelineReference"}}}]}]}}
	]}}`))
	require.NoError(t, err)
	assert.Equal(t, []invocation{{dataPipelineType, testPipeline}, {dataflowType, testEnv}, {dataPipelineType, testSJD}}, inv)

	_, err = pipelineInvocations(nil)
	assert.Error(t, err)
}
