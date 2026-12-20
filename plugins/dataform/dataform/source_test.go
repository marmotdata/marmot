package dataform

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	repoMRN     = "mrn://asset/repository/dataform/acme-analytics.us-central1.analytics"
	rawOrders   = "mrn://asset/table/bigquery/acme-raw.shop.orders"
	stgOrders   = "mrn://asset/table/bigquery/acme-analytics.staging.stg_orders"
	fctOrders   = "mrn://asset/table/bigquery/acme-analytics.marts.fct_orders"
	ordersView  = "mrn://asset/view/bigquery/acme-analytics.marts.orders_v"
	dailyMV     = "mrn://asset/table/bigquery/acme-analytics.marts.daily_mv"
	manualLoad  = "mrn://asset/table/bigquery/acme-analytics.marts.manual_load"
	nightlyMRN  = "mrn://asset/workflow/dataform/acme-analytics.us-central1.analytics.nightly"
	hourlyMRN   = "mrn://asset/workflow/dataform/acme-analytics.us-central1.analytics.hourly"
	uniqueKeyAs = "mrn://asset/assertion/dataform/acme-analytics.assertions.fct_orders_assertions_uniquekey_0"
	notEmptyAs  = "mrn://asset/assertion/dataform/acme-analytics.assertions.orders_not_empty"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), baseConfig(extra))
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		s := e.Source + " " + e.Type + " " + e.Target
		if e.JobMRN != "" {
			s += " job=" + e.JobMRN
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestDiscoverAssets(t *testing.T) {
	res := discover(t, newFake(t), map[string]any{"tags": []string{"dataform"}})
	assets := byMRN(res)
	assert.Len(t, res.Assets, 10)

	repo := assets[repoMRN]
	require.NotNil(t, repo.MRN)
	assert.Equal(t, "Analytics", *repo.Name)
	assert.Equal(t, "Repository", repo.Type)
	assert.Equal(t, map[string]any{
		"repository_id": "analytics", "project_id": testProject, "location": "us-central1", "display_name": "Analytics",
		"service_account": "dataform-runner@acme-analytics.iam.gserviceaccount.com", "created_at": "2026-01-05T10:00:00Z",
		"git_remote_url": "https://github.com/acme/analytics.git", "default_branch": "main",
		"labels": map[string]string{"team": "data"}, "release_configs": []string{"production"},
	}, repo.Metadata)

	stg := assets[stgOrders]
	assert.Equal(t, "Table", stg.Type)
	assert.Equal(t, []string{"BigQuery"}, stg.Providers)
	assert.Equal(t, "Cleaned orders", *stg.Description)
	assert.Equal(t, []string{"daily", "dataform"}, stg.Tags)
	assert.Equal(t, map[string]any{"dataform_repository": "analytics", "dataform_action_type": "table", "dataform_file_path": "definitions/staging/stg_orders.sqlx"}, stg.Metadata)
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stg.Schema["columns"]), &cols))
	assert.Equal(t, []map[string]any{
		{"column_name": "order_id", "data_type": "unknown", "description": "Order key"},
		{"column_name": "customer.email", "data_type": "unknown", "description": "Customer email"},
	}, cols)

	fct := assets[fctOrders]
	assert.Equal(t, "Table", fct.Type)
	assert.Nil(t, fct.Description)
	assert.Nil(t, fct.Schema)
	assert.Equal(t, map[string]any{
		"dataform_repository": "analytics", "dataform_action_type": "incremental_table", "dataform_file_path": "definitions/marts/fct_orders.sqlx",
		"partition_expression": "DATE(ordered_at)", "cluster_expressions": []string{"customer_id"}, "unique_key": []string{"order_id"},
	}, fct.Metadata)

	assert.Equal(t, "View", assets[ordersView].Type)
	assert.Equal(t, "Table", assets[dailyMV].Type, "BigQuery reports a materialized view as a table")
	assert.Equal(t, true, assets[dailyMV].Metadata["dataform_disabled"])
	assert.Equal(t, "operations", assets[manualLoad].Metadata["dataform_action_type"])
	_, declared := assets[rawOrders]
	assert.False(t, declared, "a declared source belongs to BigQuery and is not catalogued")

	uk := assets[uniqueKeyAs]
	assert.Equal(t, "Assertion", uk.Type)
	assert.Equal(t, []string{"Dataform"}, uk.Providers)
	assert.Equal(t, map[string]any{
		"repository": "analytics", "dataset": "acme-analytics.assertions", "file_path": "definitions/marts/fct_orders.sqlx",
		"tested_tables": []string{"acme-analytics.marts.fct_orders"},
	}, uk.Metadata)
	assert.Equal(t, "The view has rows", *assets[notEmptyAs].Description)

	nightly := assets[nightlyMRN]
	assert.Equal(t, "Workflow", nightly.Type)
	assert.Equal(t, map[string]any{
		"workflow_config_id": "nightly", "repository": "analytics", "release_config": "production", "git_commitish": "main",
		"cron_schedule": "0 2 * * *", "time_zone": "Europe/London", "created_at": "2026-01-06T10:00:00Z",
		"included_tags": []string{"daily"}, "include_dependencies": true,
	}, nightly.Metadata)
	assert.Contains(t, assets, hourlyMRN)
}

func TestDiscoverLineage(t *testing.T) {
	res := discover(t, newFake(t), nil)
	assert.Equal(t, sortedCopy([]string{
		// Action dependencies, through the refresh_stats operation that builds nothing.
		rawOrders + " DEPENDS_ON " + stgOrders,
		stgOrders + " DEPENDS_ON " + fctOrders,
		fctOrders + " DEPENDS_ON " + ordersView,
		fctOrders + " DEPENDS_ON " + dailyMV,
		rawOrders + " DEPENDS_ON " + manualLoad,
		// Assertions read the tables they test.
		repoMRN + " CONTAINS " + uniqueKeyAs,
		fctOrders + " DEPENDS_ON " + uniqueKeyAs,
		repoMRN + " CONTAINS " + notEmptyAs,
		ordersView + " DEPENDS_ON " + notEmptyAs,
		// hourly runs every enabled action; daily_mv is disabled.
		repoMRN + " CONTAINS " + hourlyMRN,
		hourlyMRN + " PRODUCES " + stgOrders,
		hourlyMRN + " PRODUCES " + fctOrders,
		hourlyMRN + " PRODUCES " + ordersView,
		hourlyMRN + " PRODUCES " + manualLoad,
		// nightly runs the daily tag with its dependencies.
		repoMRN + " CONTAINS " + nightlyMRN,
		nightlyMRN + " PRODUCES " + stgOrders,
		nightlyMRN + " PRODUCES " + fctOrders,
	}), edges(res))
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	a, _ := json.Marshal(stripSync(discover(t, f, nil)))
	b, _ := json.Marshal(stripSync(discover(t, f, nil)))
	assert.JSONEq(t, string(a), string(b))
}

func stripSync(res *pluginsdk.DiscoveryResult) *pluginsdk.DiscoveryResult {
	for i := range res.Assets {
		res.Assets[i].Sources = nil
	}
	return res
}

func TestDiscoverZones(t *testing.T) {
	res := discover(t, newFake(t), map[string]any{"zone": "dataform-prod", "bigquery_zone": "bq-eu"})
	assets := byMRN(res)
	assert.Contains(t, assets, "mrn://asset/table/bigquery@bq-eu/acme-analytics.staging.stg_orders")
	assert.Contains(t, assets, "mrn://asset/repository/dataform@dataform-prod/acme-analytics.us-central1.analytics")
}

func TestDiscoverOptionsOff(t *testing.T) {
	res := discover(t, newFake(t), map[string]any{"include_workflow_configs": false, "include_assertions": false, "include_columns": false})
	assets := byMRN(res)
	assert.Len(t, res.Assets, 6)
	assert.NotContains(t, assets, nightlyMRN)
	assert.NotContains(t, assets, uniqueKeyAs)
	assert.Nil(t, assets[stgOrders].Schema)
}

func TestDiscoverRepositoryFilter(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"repositories": []string{"other"}})
	assert.Empty(t, res.Assets)
	assert.Zero(t, f.count("GET /v1/"+testRepo+"/releaseConfigs"))
}

func TestDiscoverReleaseConfigFilter(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"release_configs": []string{"staging"}})
	// The repository stays; nothing is compiled for staging, so it builds nothing and its workflow configs, which run production, are left out.
	assert.Len(t, res.Assets, 1)
	assert.Zero(t, f.count("GET /v1/"+testCR+":query"))
	assert.Zero(t, f.count("GET /v1/"+testRepo+"/compilationResults"))
}

func TestDiscoverFallsBackToLatestCompilation(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/"+testRepo+"/releaseConfigs", map[string]any{})
	f.set("GET /v1/"+testRepo+"/compilationResults", map[string]any{"compilationResults": []any{
		map[string]any{"name": testRepo + "/compilationResults/ws-9", "workspace": testRepo + "/workspaces/ada"},
		map[string]any{"name": testRepo + "/compilationResults/broken", "compilationErrors": []any{map[string]any{"message": "boom"}}},
		map[string]any{"name": testCR, "gitCommitish": "main"},
	}})
	res := discover(t, f, nil)
	assets := byMRN(res)
	assert.Contains(t, assets, stgOrders)
	// No release config, so no workflow config can run and none is catalogued.
	assert.NotContains(t, assets, nightlyMRN)
}

// A read that fails for one repository, release or compilation fails the run, so a denied read never withdraws what the catalog holds (R-PLUGIN-8).
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, key := range []string{
		"GET /v1/projects/acme-analytics/locations/us-central1/repositories",
		"GET /v1/" + testRepo + "/releaseConfigs",
		"GET /v1/" + testRepo + "/workflowConfigs",
		"GET /v1/" + testCR + ":query",
	} {
		t.Run(key, func(t *testing.T) {
			f := newFake(t)
			f.failWith(key, http.StatusForbidden)
			_, err := f.source().Discover(context.Background(), baseConfig(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverPaginates(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/"+testRepo+"/workflowConfigs", map[string]any{"nextPageToken": "p2", "workflowConfigs": []any{
		map[string]any{"name": testRepo + "/workflowConfigs/nightly", "releaseConfig": testRepo + "/releaseConfigs/production"},
	}})
	// The fake answers every page alike, so a client that ignored the token would loop; one that follows it stops at the page cap of zero (none) only when the token clears. Swap the route after the first read to end it.
	f.srv.Config.Handler = pageOnce(f, "GET /v1/"+testRepo+"/workflowConfigs", map[string]any{"workflowConfigs": []any{
		map[string]any{"name": testRepo + "/workflowConfigs/hourly", "releaseConfig": testRepo + "/releaseConfigs/production"},
	}})
	res := discover(t, f, nil)
	assets := byMRN(res)
	assert.Contains(t, assets, nightlyMRN)
	assert.Contains(t, assets, hourlyMRN)
}

// pageOnce answers key's second page, asked for with pageToken p2, with page2.
func pageOnce(f *fake, key string, page2 any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path == key && r.URL.Query().Get("pageToken") == "p2" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(page2)
			return
		}
		f.serve(w, r)
	})
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"project_id": testProject})
	assert.Error(t, err, "location is required")
	_, err = s.Validate(baseConfig(map[string]any{"location": "us/central"}))
	assert.Error(t, err)
	_, err = s.Validate(baseConfig(map[string]any{"repositories": []string{"../x"}}))
	assert.Error(t, err)
	_, err = s.Validate(baseConfig(map[string]any{"tools": map[string]any{"workflow_configs": []string{"nightly"}}}))
	assert.Error(t, err, "a tools entry names the repository too")
	_, err = s.Validate(baseConfig(map[string]any{"tools": map[string]any{"workflow_configs": []string{"analytics/nightly"}}}))
	assert.NoError(t, err)
}

func TestDefaults(t *testing.T) {
	c, err := loadConfig(baseConfig(nil))
	require.NoError(t, err)
	assert.True(t, c.IncludeWorkflows)
	assert.True(t, c.IncludeAssertions)
	assert.True(t, c.IncludeColumns)
	assert.False(t, c.UseDataLineageAPI)
	assert.Equal(t, 1000, c.MaxLineageLinks)
	assert.Equal(t, "us-central1", c.LineageLocation)

	c, err = loadConfig(baseConfig(map[string]any{"include_columns": false, "lineage_location": "us"}))
	require.NoError(t, err)
	assert.False(t, c.IncludeColumns)
	assert.Equal(t, "us", c.LineageLocation)
}
