package databricks

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	fixturePipeline  = "8c1f2a3b-4d5e-4f60-9a7b-0c1d2e3f4a5b"
	fixtureDashboard = "01f0a1b2c3d4e5f60718293a4b5c6d7e"
	fixtureWarehouse = "4b9b953939869799"
)

func discover(t *testing.T, f *fakeWorkspace, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := f.source().Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	f.checkMatched(t)
	return result
}

func assetsByMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeStrings(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

const (
	ucTable = "mrn://asset/table/unity-catalog@e2e/shop.sales."
	ucView  = "mrn://asset/view/unity-catalog@e2e/shop.sales."
	catMRN  = "mrn://asset/catalog/unity-catalog@e2e/shop"
	job1001 = "mrn://asset/job/databricks@e2e/1001"
	job1002 = "mrn://asset/job/databricks@e2e/1002"
	pipeMRN = "mrn://asset/pipeline/databricks@e2e/" + fixturePipeline
	dashMRN = "mrn://asset/dashboard/databricks@e2e/" + fixtureDashboard
	bucket  = "mrn://asset/bucket/s3/shop-lake"
)

// The fixture workspace yields every asset kind, and the edges the tables, the workspace and the lineage API describe, as traced in test/e2e/plugins/databricks/expected.json.
func TestDiscoverFixtureWorkspace(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)

	assets := assetsByMRN(result)
	assert.ElementsMatch(t, []string{
		catMRN, ucTable + "orders", ucTable + "customers", ucView + "order_summary", ucView + "daily_revenue",
		"mrn://asset/volume/unity-catalog@e2e/shop.sales.raw_files",
		"mrn://asset/function/unity-catalog@e2e/shop.sales.mask_email",
		"mrn://asset/model/unity-catalog@e2e/shop.sales.churn",
		job1001, job1002, pipeMRN, dashMRN,
		"mrn://asset/warehouse/databricks@e2e/" + fixtureWarehouse,
	}, sortedKeys(assets))

	assert.ElementsMatch(t, []string{
		catMRN + " -CONTAINS-> " + ucTable + "orders",
		catMRN + " -CONTAINS-> " + ucTable + "customers",
		catMRN + " -CONTAINS-> " + ucView + "order_summary",
		catMRN + " -CONTAINS-> " + ucView + "daily_revenue",
		catMRN + " -CONTAINS-> mrn://asset/volume/unity-catalog@e2e/shop.sales.raw_files",
		catMRN + " -CONTAINS-> mrn://asset/function/unity-catalog@e2e/shop.sales.mask_email",
		catMRN + " -CONTAINS-> mrn://asset/model/unity-catalog@e2e/shop.sales.churn",
		bucket + " -FEEDS-> " + ucTable + "orders",
		bucket + " -FEEDS-> " + ucTable + "customers",
		bucket + " -FEEDS-> mrn://asset/volume/unity-catalog@e2e/shop.sales.raw_files",
		ucTable + "orders -FOREIGN_KEY-> " + ucTable + "customers",
		ucTable + "orders -VIEW_OF-> " + ucView + "order_summary",
		ucTable + "customers -VIEW_OF-> " + ucView + "order_summary",
		ucTable + "orders -VIEW_OF-> " + ucView + "daily_revenue",
		job1002 + " -RUNS-> " + pipeMRN,
		pipeMRN + " -PRODUCES-> " + ucView + "daily_revenue",
		ucTable + "customers -FEEDS-> " + ucTable + "orders",
		ucTable + "customers -FEEDS-> " + job1001,
		job1001 + " -PRODUCES-> " + ucTable + "orders",
		ucTable + "orders -FEEDS-> mrn://asset/table/unity-catalog@e2e/finance.reporting.ledger",
		ucView + "daily_revenue -FEEDS-> " + dashMRN,
	}, edgeStrings(result))

	columns := map[string][]pluginsdk.ColumnEdge{}
	for _, e := range result.Lineage {
		if len(e.ColumnLineage) > 0 {
			columns[e.Source+" "+e.Type+" "+e.Target] = e.ColumnLineage
		}
	}
	assert.Equal(t, map[string][]pluginsdk.ColumnEdge{
		ucTable + "customers FEEDS " + ucTable + "orders":         {{FromColumns: []string{"id"}, ToColumn: "customer_id"}},
		ucTable + "orders VIEW_OF " + ucView + "order_summary":    {{FromColumns: []string{"order_date"}, ToColumn: "order_date"}, {FromColumns: []string{"amount"}, ToColumn: "revenue"}},
		ucTable + "customers VIEW_OF " + ucView + "order_summary": {{FromColumns: []string{"country"}, ToColumn: "country"}},
		ucTable + "orders VIEW_OF " + ucView + "daily_revenue":    {{FromColumns: []string{"order_date"}, ToColumn: "order_date"}, {FromColumns: []string{"amount"}, ToColumn: "revenue"}},
	}, columns)

	orders := assets[ucTable+"orders"]
	assert.Equal(t, []string{"Unity Catalog"}, orders.Providers)
	assert.Equal(t, "One row per order", *orders.Description)
	assert.Equal(t, []string{"id"}, orders.Metadata["primary_key"])
	assert.Equal(t, []string{"order_date"}, orders.Metadata["partition_columns"])
	assert.Equal(t, "2026-01-01T00:00:00Z", orders.Metadata["created_at"])
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &cols))
	require.Len(t, cols, 4)
	assert.Equal(t, map[string]any{"column_name": "id", "data_type": "bigint", "is_nullable": false, "is_primary_key": true, "description": "Order key", "type_name": "LONG"}, cols[0])

	catalog := assets[catMRN]
	assert.Equal(t, 1, catalog.Metadata["schema_count"], "information_schema is skipped")
	assert.Equal(t, 4, catalog.Metadata["table_count"])

	job := assets[job1001]
	assert.Equal(t, "load_orders", *job.Name)
	assert.Equal(t, []string{"Databricks"}, job.Providers)
	assert.Equal(t, map[string]any{
		"job_id": "1001", "creator": "ada@example.com", "run_as": "etl@example.com", "created_at": "2026-01-01T00:00:00Z",
		"format": "MULTI_TASK", "max_concurrent_runs": 1, "schedule": "0 0 2 * * ?", "schedule_timezone": "UTC",
		"schedule_pause_status": "UNPAUSED", "job_tags": map[string]string{"team": "data"}, "task_count": 1,
		"task_types": []string{"notebook_task"}, "notebook_paths": []string{"/Repos/etl/load_orders"},
	}, job.Metadata)
	assert.Equal(t, []string{"pipeline_task", "sql_task"}, assets[job1002].Metadata["task_types"])

	wh := assets["mrn://asset/warehouse/databricks@e2e/"+fixtureWarehouse]
	assert.NotContains(t, wh.Metadata, "state", "a warehouse's state changes while it runs, so it is not metadata")

	require.Len(t, result.RunHistory, 1, "job 1002 has no runs")
	assert.Equal(t, job1001, result.RunHistory[0].AssetMRN)
	var types []string
	for _, e := range result.RunHistory[0].Runs {
		types = append(types, e.RunID+":"+e.EventType)
	}
	assert.Equal(t, []string{"5001:START", "5001:COMPLETE", "5002:START", "5002:FAIL"}, types)
	assert.Equal(t, map[string]any{"message": "AnalysisException: [TABLE_OR_VIEW_NOT_FOUND] The table or view `shop`.`raw`.`orders` cannot be found."}, result.RunHistory[0].Runs[3].RunFacets["errorMessage"])
	assert.NotContains(t, result.RunHistory[0].Runs[2].RunFacets, "errorMessage", "only the event that ends the run has its error")

	assert.Len(t, result.Statistics, 4)
	assert.ElementsMatch(t, []pluginsdk.ZoneBinding{
		{Provider: "Unity Catalog", Host: "127.0.0.1:" + strings.Split(f.server.URL, ":")[2], Zone: "e2e"},
		{Provider: "Databricks", Host: "127.0.0.1:" + strings.Split(f.server.URL, ":")[2], Zone: "e2e"},
	}, result.ZoneBindings)

	// One sign-in serves the whole run, with the service principal's secret in a Basic header.
	tokens := f.calls(http.MethodPost, "/oidc/v1/token")
	require.Len(t, tokens, 1)
	assert.True(t, strings.HasPrefix(tokens[0].Header.Get("Authorization"), "Basic "))
	for _, r := range f.calls(http.MethodGet, "/api/2.1/unity-catalog/catalogs") {
		assert.Equal(t, "Bearer e2e-oauth-token", r.Header.Get("Authorization"))
	}
}

// Two runs over the same workspace send the same assets and edges in the same order, so the second changes nothing.
func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	first, second := discover(t, f, nil), discover(t, f, nil)
	assert.Equal(t, edgeStrings(first), edgeStrings(second))
	for i := range first.Lineage {
		assert.Equal(t, first.Lineage[i], second.Lineage[i])
	}
	for i := range first.Assets {
		assert.Equal(t, first.Assets[i].Metadata, second.Assets[i].Metadata)
	}
}

// A read that fails for one object fails the run rather than sending the object without it (R-PLUGIN-8).
func TestDiscoverFailsTheRunWhenAReadFails(t *testing.T) {
	for _, name := range []string{"volumes", "tables page 2", "pipeline", "runs of 1001", "dashboards", "table lineage shop.sales.orders", "column lineage shop.sales.orders.amount", "model versions"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			for _, r := range loadRoutes(t) {
				if r.Name == name {
					r.Status = http.StatusForbidden
					r.Response = json.RawMessage(`{"error_code":"PERMISSION_DENIED","message":"User does not have READ on the object"}`)
					f.override(r)
				}
			}
			_, err := f.source().Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "PERMISSION_DENIED")
		})
	}
}

func TestDiscoverWithEverythingOffReadsOnlyCatalogsAndTables(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{
		"include_volumes": false, "include_functions": false, "include_models": false, "include_jobs": false,
		"include_pipelines": false, "include_warehouses": false, "include_dashboards": false,
		"lineage_source": "none", "include_column_lineage": false,
	})
	assert.Len(t, result.Assets, 5)
	assert.Empty(t, f.calls(http.MethodGet, "/api/2.2/jobs/list"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/2.0/lineage-tracking/table-lineage"))
}

// A listing whose columns are left out is completed with a read of the table on its own.
func TestDiscoverCompletesTablesListedWithoutColumns(t *testing.T) {
	f := newFake(t)
	var page2 route
	for _, r := range loadRoutes(t) {
		if r.Name == "tables page 2" {
			page2 = r
		}
	}
	var body struct {
		Tables []map[string]any `json:"tables"`
	}
	require.NoError(t, json.Unmarshal(page2.Response, &body))
	full := jsonRaw(t, body.Tables[1])
	delete(body.Tables[1], "columns")
	page2.Response = jsonRaw(t, body)
	f.override(page2)
	f.override(route{Name: "get daily_revenue", Method: http.MethodGet, Path: "/api/2.1/unity-catalog/tables/shop.sales.daily_revenue", Response: full})

	result := discover(t, f, nil)
	assert.Contains(t, assetsByMRN(result)[ucView+"daily_revenue"].Schema["columns"], "revenue")
}

func TestValidate(t *testing.T) {
	base := func(extra map[string]any) pluginsdk.RawConfig {
		c := pluginsdk.RawConfig{"host": "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com/", "token": "dapi-token"}
		for k, v := range extra {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
		return c
	}
	t.Run("defaults", func(t *testing.T) {
		s := &Source{}
		_, err := s.Validate(base(nil))
		require.NoError(t, err)
		c := s.config
		assert.Equal(t, "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com", c.Host)
		assert.True(t, c.IncludeColumns && c.IncludeVolumes && c.IncludeFunctions && c.IncludeModels)
		assert.True(t, c.IncludeJobs && c.IncludePipelines && c.IncludeWarehouses && c.IncludeDashboards && c.IncludeRunHistory)
		assert.False(t, c.IncludeColumnLineage)
		assert.Equal(t, "api", c.LineageSource)
		assert.Equal(t, []string{"system", "__databricks_internal", "samples"}, c.ExcludeCatalogs)
		assert.Equal(t, 90, c.LineageDays)
		assert.Equal(t, 25, c.RunHistoryLimit)
		assert.Equal(t, 100, c.PageSize)
	})
	t.Run("false switches stay false", func(t *testing.T) {
		s := &Source{}
		_, err := s.Validate(base(map[string]any{"include_jobs": false, "include_columns": false}))
		require.NoError(t, err)
		assert.False(t, s.config.IncludeJobs)
		assert.False(t, s.config.IncludeColumns)
		assert.True(t, s.config.IncludeVolumes)
	})
	for name, tc := range map[string]struct {
		extra map[string]any
		want  string
	}{
		"http host":               {map[string]any{"host": "http://dbc.cloud.databricks.com"}, "https"},
		"no credential":           {map[string]any{"token": nil}, "personal access token"},
		"token and principal":     {map[string]any{"client_id": "sp", "client_secret": "s"}, "not both"},
		"id without secret":       {map[string]any{"token": nil, "client_id": "sp"}, "client_secret"},
		"secret without id":       {map[string]any{"token": nil, "client_secret": "s"}, "client_id"},
		"system tables, no wh":    {map[string]any{"lineage_source": "system_tables"}, "warehouse"},
		"unknown lineage source":  {map[string]any{"lineage_source": "guess"}, "lineage_source must be one of"},
		"bad tools warehouse":     {map[string]any{"tools": map[string]any{"warehouse_ids": []any{"../x"}}}, "tools.warehouse_ids"},
		"connected with a secret": {map[string]any{"token": nil, "connection": "moa1.grant", "client_secret": "s"}, "needs no OAuth secret"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(base(tc.extra))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	t.Run("principal alone", func(t *testing.T) {
		_, err := (&Source{}).Validate(base(map[string]any{"token": nil, "client_id": "sp", "client_secret": "s"}))
		require.NoError(t, err)
	})
	t.Run("connected pipeline needs no credential to save", func(t *testing.T) {
		_, err := (&Source{}).Validate(base(map[string]any{"token": nil, "connection": "moa1.grant"}))
		require.NoError(t, err)
	})
}

// A connected pipeline signs in with the access token Marmot writes into token before each call, and never with the connection itself.
func TestConnectedPipelineUsesTheExchangedToken(t *testing.T) {
	f := newFake(t)
	f.remove("oauth token")
	config := map[string]any{"host": f.server.URL, "connection": "moa1.grant.c2ln", "token": "connected-access-token", "lineage_source": "none",
		"include_jobs": false, "include_pipelines": false, "include_warehouses": false, "include_dashboards": false}
	_, err := f.source().Discover(context.Background(), config)
	require.NoError(t, err)
	f.checkMatched(t)
	calls := f.calls(http.MethodGet, "/api/2.1/unity-catalog/catalogs")
	require.NotEmpty(t, calls)
	assert.Equal(t, "Bearer connected-access-token", calls[0].Header.Get("Authorization"))
	assert.Empty(t, f.calls(http.MethodPost, "/oidc/v1/token"))
}

func TestConnectedPipelineWithoutAnExchangedTokenSaysSo(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), map[string]any{"host": f.server.URL, "connection": "moa1.grant.c2ln"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.requests, "nothing is sent without a token")
}

// The connection field is hidden and sensitive, and the credentials it replaces are shown only without one.
func TestConnectionFieldSpec(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, field := range Meta().ConfigSpec {
		fields[field.Name] = field
	}
	assert.True(t, fields["connection"].Sensitive)
	assert.True(t, fields["connection"].Hidden)
	for _, name := range []string{"token", "client_id", "client_secret"} {
		require.NotNil(t, fields[name].ShowWhen, name)
		assert.Equal(t, "connection", fields[name].ShowWhen.Field, name)
	}
	assert.True(t, fields["token"].Sensitive)
	assert.True(t, fields["client_secret"].Sensitive)
	require.NoError(t, pluginsdk.ValidateConfigSpec(Meta().ConfigSpec))
	require.NoError(t, pluginsdk.ValidateSignIn(Meta().SignIn, Meta().ConfigSpec))
}

func TestRetriesTooManyRequests(t *testing.T) {
	f := newFake(t)
	attempts := 0
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/2.0/sql/warehouses" && attempts < 2 {
			attempts++
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		f.serve(w, r)
	})
	discover(t, f, nil)
	assert.Equal(t, 2, attempts)
}
