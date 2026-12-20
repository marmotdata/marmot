package dbtcloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetByMRN(assets []pluginsdk.Asset, mrn string) *pluginsdk.Asset {
	for i := range assets {
		if assets[i].MRN != nil && *assets[i].MRN == mrn {
			return &assets[i]
		}
	}
	return nil
}

func edgeSet(edges []pluginsdk.LineageEdge, kind string) []string {
	var out []string
	for _, e := range edges {
		if e.Type == kind {
			out = append(out, e.Source+" -> "+e.Target)
		}
	}
	sort.Strings(out)
	return out
}

func TestDiscoverShop(t *testing.T) {
	f := newShopCloud(t)
	var s Source
	result, err := s.Discover(context.Background(), f.config(map[string]any{"zone": "cloud", "target_zone": "wh"}))
	require.NoError(t, err)

	const (
		projectMRN = "mrn://asset/project/dbt-cloud@cloud/1001.2001"
		envMRN     = "mrn://asset/environment/dbt-cloud@cloud/1001.3001"
		nightly    = "mrn://asset/job/dbt-cloud@cloud/1001.4001"
		hourly     = "mrn://asset/job/dbt-cloud@cloud/1001.4002"
		ci         = "mrn://asset/job/dbt-cloud@cloud/1001.4003"
		stgModel   = "mrn://asset/model/dbt@cloud/warehouse.analytics.stg_orders"
		revModel   = "mrn://asset/model/dbt@cloud/warehouse.analytics.customer_revenue"
	)
	// Development environments are left out: they have no jobs or runs.
	assert.Nil(t, assetByMRN(result.Assets, "mrn://asset/environment/dbt-cloud@cloud/1001.3002"))
	var types []string
	for _, a := range result.Assets {
		types = append(types, a.Type)
	}
	sort.Strings(types)
	assert.Equal(t, []string{"Environment", "Job", "Job", "Job", "Model", "Model", "Project", "Table", "Table", "Table", "View"}, types)

	p := assetByMRN(result.Assets, projectMRN)
	require.NotNil(t, p)
	assert.Equal(t, map[string]any{"project_id": "2001", "account_id": "1001", "dbt_project_subdirectory": "transform", "docs_job_id": "4001"}, p.Metadata)
	assert.Equal(t, "Analytics for the shop", *p.Description)

	j := assetByMRN(result.Assets, nightly)
	require.NotNil(t, j)
	assert.Equal(t, "Nightly build", *j.Name)
	assert.Equal(t, map[string]any{
		"job_id": "4001", "environment_id": "3001", "project_id": "2001", "account_id": "1001", "job_type": "scheduled",
		"generate_docs": true, "run_generate_sources": false, "target_name": "prod", "threads": 4,
		"execute_steps": []any{"dbt build", "dbt docs generate"}, "schedule_cron": "0 2 * * *", "schedule_timezone": "UTC",
	}, j.Metadata)

	// Models carry the dbt Cloud project and environment names where plugins/dbt carries its project_name and environment settings.
	m := assetByMRN(result.Assets, stgModel)
	require.NotNil(t, m)
	assert.Equal(t, "shop", m.Metadata["project_name"])
	assert.Equal(t, "Production", m.Metadata["environment"])
	// include_run_results is off by default, as in plugins/dbt.
	assert.NotContains(t, m.Metadata, "last_run_status")
	// catalog.json was read: the owner comes from it.
	assert.Equal(t, "transformer", m.Metadata["owner"])

	assert.Equal(t, []string{projectMRN + " -> " + envMRN, envMRN + " -> " + nightly, envMRN + " -> " + hourly, envMRN + " -> " + ci}, edgeSetOrdered(result.Lineage, "CONTAINS"))
	// Each job builds the models of its latest successful run; the CI job builds into schemas of its own and gets none.
	assert.Equal(t, []string{nightly + " -> " + revModel, nightly + " -> " + stgModel, hourly + " -> " + stgModel}, edgeSet(result.Lineage, "PRODUCES"))
	assert.Len(t, edgeSet(result.Lineage, "DEPENDS_ON"), 2)
	assert.Len(t, edgeSet(result.Lineage, "CREATES"), 2)
	assertLineageOnlyReferencesDiscoveredAssets(t, result.Assets, result.Lineage)
}

func edgeSetOrdered(edges []pluginsdk.LineageEdge, kind string) []string {
	var out []string
	for _, e := range edges {
		if e.Type == kind {
			out = append(out, e.Source+" -> "+e.Target)
		}
	}
	return out
}

// The project's documentation job supplies the artifacts even when another job ran more recently, so which run is read does not swing between jobs.
func TestArtifactRunPrefersConfiguredThenDocsJob(t *testing.T) {
	jobs := []job{{ID: 1}, {ID: 2}, {ID: 3, JobType: "ci"}}
	latest := map[int64]run{1: {ID: 10}, 2: {ID: 20}, 3: {ID: 30}}
	docs := int64(1)

	r, ok := pickArtifactRun(nil, &docs, jobs, latest)
	require.True(t, ok)
	assert.Equal(t, int64(10), r.ID)

	r, _ = pickArtifactRun([]int64{2}, &docs, jobs, latest)
	assert.Equal(t, int64(20), r.ID)

	// Without a docs job the newest successful run wins, but never a CI job's.
	r, _ = pickArtifactRun(nil, nil, jobs, latest)
	assert.Equal(t, int64(20), r.ID)

	_, ok = pickArtifactRun(nil, nil, jobs, map[int64]run{})
	assert.False(t, ok)
}

func TestDocsRunFallsBackToAnotherJobsDocs(t *testing.T) {
	jobs := []job{{ID: 1}, {ID: 2}}
	latest := map[int64]run{1: {ID: 10, HasDocsGenerated: true}, 2: {ID: 20}}
	r, ok := pickDocsRun(latest[2], jobs, latest)
	require.True(t, ok)
	assert.Equal(t, int64(10), r.ID)

	_, ok = pickDocsRun(run{ID: 20}, jobs, map[int64]run{2: {ID: 20}})
	assert.False(t, ok)
}

// R-PLUGIN-8: an artifact that fails to download fails the run, rather than sending models without the fields it would have filled.
func TestDiscoverFailsWhenAnArtifactCannotBeRead(t *testing.T) {
	f := newShopCloud(t)
	f.failArtifact = "5001/catalog.json"
	var s Source
	_, err := s.Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "catalog.json")
	assert.NotContains(t, err.Error(), fakeToken)
}

func TestDiscoverFailsOnABadToken(t *testing.T) {
	f := newShopCloud(t)
	var s Source
	_, err := s.Discover(context.Background(), f.config(map[string]any{"api_token": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong")
}

// A run that did not generate docs has no catalog.json, and the models go without catalog fields; a run_results.json a job's run did not write leaves that job without PRODUCES edges.
func TestDiscoverWithoutDocs(t *testing.T) {
	f := newShopCloud(t)
	f.projects[0]["docs_job_id"] = nil
	f.run(5001)["has_docs_generated"] = false
	delete(f.artifacts, "5001/catalog.json")
	delete(f.artifacts, "5002/run_results.json")
	var s Source
	result, err := s.Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	m := assetByMRN(result.Assets, "mrn://asset/model/dbt/warehouse.analytics.stg_orders")
	require.NotNil(t, m)
	assert.NotContains(t, m.Metadata, "owner")
	assert.Equal(t, []string{
		"mrn://asset/job/dbt-cloud/1001.4001 -> mrn://asset/model/dbt/warehouse.analytics.customer_revenue",
		"mrn://asset/job/dbt-cloud/1001.4001 -> mrn://asset/model/dbt/warehouse.analytics.stg_orders",
	}, edgeSet(result.Lineage, "PRODUCES"))
}

func TestDiscoverScopeFilters(t *testing.T) {
	f := newShopCloud(t)
	var s Source
	result, err := s.Discover(context.Background(), f.config(map[string]any{"project_ids": []string{"9999"}}))
	require.NoError(t, err)
	assert.Empty(t, result.Assets)

	result, err = s.Discover(context.Background(), f.config(map[string]any{"environment_ids": []string{"3002"}}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 1, "only the project: the development environment is never read")
}

func TestDiscoverJobsOff(t *testing.T) {
	f := newShopCloud(t)
	var s Source
	result, err := s.Discover(context.Background(), f.config(map[string]any{"discover_jobs": false}))
	require.NoError(t, err)
	for _, a := range result.Assets {
		assert.NotEqual(t, provider, a.Providers[0])
	}
	assert.Empty(t, edgeSet(result.Lineage, "PRODUCES"))
	assert.Empty(t, edgeSet(result.Lineage, "CONTAINS"))
}

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"account_id": 1, "api_token": "x"})
	require.NoError(t, err)
	assert.Equal(t, defaultAccessURL, cfg.AccessURL)
	assert.True(t, cfg.IncludeCatalog)
	assert.True(t, cfg.DiscoverModels)
	assert.True(t, cfg.DiscoverSources)
	assert.True(t, cfg.DiscoverJobs)
	assert.False(t, cfg.IncludeRunResults)

	cfg, err = parseConfig(pluginsdk.RawConfig{"account_id": 1, "api_token": "x", "include_catalog": false, "discover_jobs": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeCatalog)
	assert.False(t, cfg.DiscoverJobs)
}

func TestValidate(t *testing.T) {
	var s Source
	_, err := s.Validate(pluginsdk.RawConfig{"account_id": 1, "api_token": "x"})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"api_token": "x"})
	require.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"account_id": 1})
	require.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"account_id": 1, "api_token": "x", "project_ids": []string{"abc"}})
	require.Error(t, err)
}

func TestAccessURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://cloud.getdbt.com":          "https://cloud.getdbt.com",
		"https://ab123.us1.dbt.com/":        "https://ab123.us1.dbt.com",
		"http://127.0.0.1:8080":             "http://127.0.0.1:8080",
		"http://localhost:9000":             "http://localhost:9000",
		"http://cloud.getdbt.com":           "",
		"https://cloud.getdbt.com/api":      "",
		"https://user@cloud.getdbt.com":     "",
		"ftp://cloud.getdbt.com":            "",
		"https://cloud.getdbt.com/?x=1":     "",
		"cloud.getdbt.com":                  "",
		"http://192.0.2.10:8080":            "",
		"https://emea.dbt.com#fragment":     "",
		"https://au.dbt.com":                "https://au.dbt.com",
		"https://cloud.getdbt.com:443/":     "https://cloud.getdbt.com:443",
		"http://[::1]:8080":                 "http://[::1]:8080",
		"https://cloud.getdbt.com/accounts": "",
	} {
		got, err := accessURL(raw)
		if want == "" {
			assert.Error(t, err, raw)
			continue
		}
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
}

func TestListAllPages(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		offset := r.URL.Query().Get("offset")
		assert.Equal(t, "100", r.URL.Query().Get("limit"))
		var data []map[string]any
		n := 100
		if offset == "100" {
			n = 30
		}
		for i := 0; i < n; i++ {
			data = append(data, map[string]any{"id": i, "name": "p"})
		}
		writeEnvelope(w, data, 130)
	}))
	defer srv.Close()
	c := newClient(context.Background(), &Config{AccessURL: srv.URL, AccountID: 1, APIToken: "x"})
	projects, err := c.listProjects(context.Background())
	require.NoError(t, err)
	assert.Len(t, projects, 130)
	assert.Equal(t, int32(2), calls.Load())
}

func TestRetriesRateLimitedReads(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "slow down")
			return
		}
		writeEnvelope(w, []map[string]any{}, 0)
	}))
	defer srv.Close()
	c := newClient(context.Background(), &Config{AccessURL: srv.URL, AccountID: 1, APIToken: "x"})
	var waited time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waited = d; return nil }
	_, err := c.listProjects(context.Background())
	require.NoError(t, err)
	assert.Equal(t, time.Second, waited)
	assert.Equal(t, int32(2), calls.Load())
}

func TestBuiltModels(t *testing.T) {
	built, err := builtModels(readTestdata(t, "shop/run_results.json"))
	require.NoError(t, err)
	assert.Equal(t, []string{"model.shop.stg_orders", "model.shop.fct_customer_revenue"}, built)
	_, err = builtModels([]byte("not json"))
	assert.Error(t, err)
}

func TestMetaDeclaresMarmotVersion(t *testing.T) {
	m := Meta()
	assert.True(t, strings.HasPrefix(m.MarmotVersion, ">="))
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}
