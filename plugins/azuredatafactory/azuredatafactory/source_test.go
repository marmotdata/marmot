package azuredatafactory

import (
	"context"
	"encoding/json"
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

func adf(assetType, name string) string {
	if name == "" {
		return "mrn://asset/" + assetType + "/azure-data-factory/sales-adf"
	}
	return "mrn://asset/" + assetType + "/azure-data-factory/sales-adf." + name
}

const (
	sqlOrders = "mrn://asset/table/sql-server@host=sales-sql.database.windows.net:1433/sales.dbo.orders"
	dwOrders  = "mrn://asset/table/sql-server@host=dw01.corp.example.com:1444/dw.mart.orders"
	landing   = "mrn://asset/container/azureblob@host=saleslanding.blob.core.windows.net:443/landing"
	curated   = "mrn://asset/container/azureblob@host=saleslanding.blob.core.windows.net:443/curated"
	exports   = "mrn://asset/container/azureblob@host=saleslanding.blob.core.windows.net:443/exports"
	sfOrders  = "mrn://asset/table/snowflake/analytics.raw.orders"
)

func TestDiscoverCataloguesTheFactory(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"resource_groups": []any{testRG}}))
	require.NoError(t, err)

	assets := byMRN(result)
	want := []string{adf("factory", "")}
	for _, n := range []string{"ls_sql", "ls_blob", "ls_snowflake", "ls_legacy_sql", "ls_rest"} {
		want = append(want, adf("linked-service", n))
	}
	for _, n := range []string{"ds_orders_sql", "ds_orders_csv", "ds_orders_sf", "ds_export", "ds_dw_orders", "ds_api"} {
		want = append(want, adf("dataset", n))
	}
	want = append(want, adf("data-flow", "df_customers"), adf("pipeline", "load_orders"), adf("pipeline", "export_orders"), adf("trigger", "daily"), adf("trigger", "hourly_window"))
	assert.ElementsMatch(t, want, keys(assets))

	factoryID := "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.DataFactory/factories/sales-adf"
	fa := assets[adf("factory", "")]
	assert.Equal(t, "Factory", fa.Type)
	assert.Equal(t, "sales-adf", *fa.Name)
	assert.Equal(t, map[string]any{
		"subscription_id": testSub, "resource_group": testRG, "location": "westeurope", "version": "2018-06-01",
		"created_at": "2026-01-04T08:00:00.0041314Z", "provisioning_state": "Succeeded",
		"repo_type": "FactoryGitHubConfiguration", "repo_account": "example-org", "repo_name": "adf", "collaboration_branch": "main", "root_folder": "/",
		"url": "https://adf.azure.com/en/home?factory=" + strings.ReplaceAll(factoryID, "/", "%2F"),
	}, fa.Metadata, "no lastCommitId, which moves with every publish")

	pl := assets[adf("pipeline", "load_orders")]
	assert.Equal(t, "Pipeline", pl.Type)
	assert.Equal(t, "Loads orders into the warehouse", *pl.Description)
	assert.Equal(t, map[string]any{
		"factory": "sales-adf", "resource_group": testRG, "folder": "ingest",
		"activity_count": 8, "activity_types": []string{"Copy", "ExecuteDataFlow", "ExecutePipeline", "ForEach", "IfCondition", "Lookup"},
		"activities":  []string{"CopyToLanding", "PerRegion", "OldCopy", "Dedupe", "Export"},
		"parameters":  map[string]string{"run_date": "String", "batch_size": "Int"},
		"concurrency": 1, "annotations": []string{"finance"},
		"url": "https://adf.azure.com/en/authoring/pipeline/load_orders?factory=" + strings.ReplaceAll(factoryID, "/", "%2F"),
	}, pl.Metadata)

	sql := assets[adf("dataset", "ds_orders_sql")]
	assert.Equal(t, map[string]any{
		"factory": "sales-adf", "resource_group": testRG, "dataset_type": "AzureSqlTable", "linked_service": "ls_sql",
		"linked_service_type": "AzureSqlDatabase", "table": "dbo.orders", "folder": "sql",
	}, sql.Metadata)
	assert.JSONEq(t, `[{"column_name":"order_id","data_type":"int"},{"column_name":"amount","data_type":"decimal","precision":18,"scale":2}]`, sql.Schema["columns"])
	assert.Equal(t, "landing/orders/orders.csv", assets[adf("dataset", "ds_orders_csv")].Metadata["location"])
	assert.Equal(t, "exports", assets[adf("dataset", "ds_export")].Metadata["location"], "the file parameter has no default, so the path stops at the container")
	assert.Equal(t, map[string]string{"container": "String", "file": "String"}, assets[adf("dataset", "ds_export")].Metadata["parameters"])
	assert.Equal(t, "mart.orders", assets[adf("dataset", "ds_dw_orders")].Metadata["table"])

	lsSQL := assets[adf("linked-service", "ls_sql")]
	assert.Equal(t, map[string]any{
		"factory": "sales-adf", "resource_group": testRG, "linked_service_type": "AzureSqlDatabase", "integration_runtime": "AutoResolveIntegrationRuntime",
		"server": "sales-sql.database.windows.net", "database": "sales", "authentication_type": "SystemAssignedManagedIdentity",
	}, lsSQL.Metadata, "the Key Vault password reference is left out")
	legacy := assets[adf("linked-service", "ls_legacy_sql")]
	assert.Equal(t, map[string]any{
		"factory": "sales-adf", "resource_group": testRG, "linked_service_type": "SqlServer",
		"server": "tcp:dw01.corp.example.com,1444", "database": "dw",
	}, legacy.Metadata, "only the server and database of a connection string are kept")
	assert.Equal(t, "On-premises warehouse", *legacy.Description)
	sf := assets[adf("linked-service", "ls_snowflake")]
	assert.Equal(t, map[string]any{
		"factory": "sales-adf", "resource_group": testRG, "linked_service_type": "SnowflakeV2",
		"account_identifier": "xy12345.west-europe.azure", "database": "ANALYTICS", "warehouse": "TRANSFORM_WH",
	}, sf.Metadata)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, secret := range []string{"Secr3t", "sql-password", "**********", "hunter2", "\"user\""} {
		assert.NotContains(t, string(raw), secret, "no credential reaches the catalog")
	}

	df := assets[adf("data-flow", "df_customers")]
	assert.Equal(t, "Data Flow", df.Type)
	assert.Equal(t, []string{"fromSql"}, df.Metadata["sources"])
	assert.Equal(t, []string{"toDw", "inline"}, df.Metadata["sinks"])
	assert.Equal(t, "Data Flow Script", *df.QueryLanguage)
	assert.Contains(t, *df.Query, "dedupe sink() ~> toDw")

	daily := assets[adf("trigger", "daily")]
	assert.Equal(t, map[string]any{
		"factory": "sales-adf", "resource_group": testRG, "trigger_type": "ScheduleTrigger", "runtime_state": "Started",
		"pipelines": []string{"load_orders"}, "frequency": "Day", "interval": 1, "time_zone": "UTC",
	}, daily.Metadata)
	window := assets[adf("trigger", "hourly_window")]
	assert.Equal(t, []string{"export_orders"}, window.Metadata["pipelines"])
	assert.Equal(t, "Hour", window.Metadata["frequency"])

	got := edges(result)
	wantEdges := []string{
		sqlOrders + " -FEEDS-> " + adf("data-flow", "df_customers"),
		adf("data-flow", "df_customers") + " -PRODUCES-> " + dwOrders,
		sqlOrders + " -FEEDS-> " + adf("pipeline", "load_orders"),
		adf("pipeline", "load_orders") + " -PRODUCES-> " + landing,
		landing + " -FEEDS-> " + adf("pipeline", "load_orders"),
		adf("pipeline", "load_orders") + " -PRODUCES-> " + sfOrders,
		adf("dataset", "ds_api") + " -FEEDS-> " + adf("pipeline", "load_orders"),
		adf("pipeline", "load_orders") + " -DEPENDS_ON-> " + adf("data-flow", "df_customers"),
		adf("pipeline", "load_orders") + " -DEPENDS_ON-> " + adf("pipeline", "export_orders"),
		sfOrders + " -FEEDS-> " + adf("pipeline", "export_orders"),
		adf("pipeline", "export_orders") + " -PRODUCES-> " + curated,
		dwOrders + " -FEEDS-> " + adf("pipeline", "export_orders"),
		adf("pipeline", "export_orders") + " -PRODUCES-> " + exports,
		adf("trigger", "daily") + " -DEPENDS_ON-> " + adf("pipeline", "load_orders"),
		adf("trigger", "hourly_window") + " -DEPENDS_ON-> " + adf("pipeline", "export_orders"),
	}
	for _, m := range want[1:] {
		wantEdges = append(wantEdges, adf("factory", "")+" -CONTAINS-> "+m)
	}
	assert.ElementsMatch(t, wantEdges, got, "the deactivated OldCopy adds no edge:\n%s", strings.Join(got, "\n"))

	assert.Contains(t, f.requests, "GET /subscriptions/"+testSub+"/resourceGroups/"+testRG+"/providers/Microsoft.DataFactory/factories")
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
	a, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(a), strip(b))
}

func TestDiscoverWholeSubscriptionFollowsNextLink(t *testing.T) {
	f := newFake(t)
	f.paged = true
	result, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)
	assert.Contains(t, keys(byMRN(result)), adf("factory", ""))
	assert.Contains(t, f.requests, "GET /subscriptions/"+testSub+"/providers/Microsoft.DataFactory/factories")
}

func TestDiscoverRefusesANextLinkOffResourceManager(t *testing.T) {
	f := newFake(t)
	f.paged = true
	f.nextLinkHost = "https://attacker.example.com"
	_, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not on")
}

func TestDiscoverFiltersFactoriesByName(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"factories": []any{"other-adf"}}))
	require.NoError(t, err)
	assert.Empty(t, result.Assets)
	for _, r := range f.requests {
		assert.NotContains(t, r, "/pipelines", "a factory left out is not read")
	}
}

// A list that fails fails the run, so a partial read never withdraws what the catalog holds (R-PLUGIN-8).
func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	for _, part := range []string{"pipelines", "datasets", "linkedservices", "dataflows", "triggers"} {
		t.Run(part, func(t *testing.T) {
			f := newFake(t)
			f.failPath = factoryBase + "/" + part
			_, err := f.source().Discover(context.Background(), secretConfig(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverRetriesThrottling(t *testing.T) {
	f := newFake(t)
	f.throttleOnce = true
	_, err := f.source().Discover(context.Background(), secretConfig(nil))
	require.NoError(t, err)
}

func TestSignInFailureLeavesOutTheSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), secretConfig(map[string]any{"client_secret": "wrong-secret"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_client")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestLinkedServiceZonesWinOverHostHints(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), secretConfig(map[string]any{
		"zone":                 "adf-prod",
		"linked_service_zones": map[string]any{"sales-adf/ls_sql": "sql-prod", "ls_snowflake": "sf-prod"},
	}))
	require.NoError(t, err)
	got := strings.Join(edges(result), "\n")
	assert.Contains(t, got, "mrn://asset/table/sql-server@sql-prod/sales.dbo.orders -FEEDS-> mrn://asset/pipeline/azure-data-factory@adf-prod/sales-adf.load_orders")
	assert.Contains(t, got, "mrn://asset/table/snowflake@sf-prod/analytics.raw.orders")
	assert.Contains(t, got, landing, "a linked service without a zone keeps its host hint")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	out, err := s.Validate(secretConfig(nil))
	require.NoError(t, err)
	assert.Empty(t, pluginsdk.Audience(out), "a client secret needs no identity token")

	fed := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "subscription_id": testSub}
	out, err = s.Validate(fed)
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", pluginsdk.Audience(out))

	for name, cfg := range map[string]pluginsdk.RawConfig{
		"no subscription":    {"tenant_id": testTenant, "client_id": testClient, "client_secret": testSecret},
		"bad subscription":   secretConfig(map[string]any{"subscription_id": "nope"}),
		"no client":          {"tenant_id": testTenant, "client_secret": testSecret, "subscription_id": testSub},
		"bad client":         secretConfig(map[string]any{"client_id": "nope"}),
		"bad resource group": secretConfig(map[string]any{"resource_groups": []any{"rg/../x"}}),
		"bad factory":        secretConfig(map[string]any{"factories": []any{"-bad"}}),
		"bad tools scope":    secretConfig(map[string]any{"tools": map[string]any{"factories": []any{"sales-adf"}}}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(cfg)
			assert.Error(t, err)
		})
	}
}

func TestMetaSchemasAndSignIn(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec))
	assert.Len(t, meta.AssetSchemas, 6)
	for _, f := range meta.ConfigSpec {
		if f.Name == "client_secret" {
			assert.True(t, f.Sensitive)
		}
	}
}
