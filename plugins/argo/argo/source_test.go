package argo

import (
	"context"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetByMRN(t *testing.T, result *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range result.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	t.Fatalf("no asset %s", mrn)
	return pluginsdk.Asset{}
}

func edgeSet(result *pluginsdk.DiscoveryResult) map[string]bool {
	out := map[string]bool{}
	for _, e := range result.Lineage {
		out[e.Source+" -"+e.Type+"-> "+e.Target] = true
	}
	return out
}

const (
	childReport  = "mrn://asset/workflowtemplate/argo-workflows@test/data.child-report"
	extract      = "mrn://asset/workflowtemplate/argo-workflows@test/data.extract-orders"
	nightlyETL   = "mrn://asset/workflowtemplate/argo-workflows@test/data.nightly-etl"
	slackNotify  = "mrn://asset/clusterworkflowtemplate/argo-workflows@test/slack-notify"
	hourlyReport = "mrn://asset/cronworkflow/argo-workflows@test/data.hourly-report"
	nightlyCron  = "mrn://asset/cronworkflow/argo-workflows@test/data.nightly-etl-cron"
	projDefault  = "mrn://asset/appproject/argo-cd@test/default"
	projShop     = "mrn://asset/appproject/argo-cd@test/shop"
	appMon       = "mrn://asset/application/argo-cd@test/argocd.monitoring"
	appAPI       = "mrn://asset/application/argo-cd@test/argocd.shop-api"
	appWorker    = "mrn://asset/application/argo-cd@test/argocd.shop-worker"
)

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)

	var mrns []string
	for _, a := range result.Assets {
		mrns = append(mrns, *a.MRN)
	}
	assert.ElementsMatch(t, []string{childReport, extract, nightlyETL, slackNotify, hourlyReport, nightlyCron, projDefault, projShop, appMon, appAPI, appWorker}, mrns)

	etl := assetByMRN(t, result, nightlyETL)
	assert.Equal(t, "nightly-etl", *etl.Name)
	assert.Equal(t, "Nightly load of the orders warehouse", *etl.Description)
	assert.Equal(t, []string{"Argo Workflows"}, etl.Providers)
	assert.Equal(t, map[string]any{
		"namespace": "data", "entrypoint": "pipeline", "templates": []string{"pipeline (dag)", "load (script)"},
		"parameters": []string{"date", "env"}, "created_at": "2026-09-02T09:30:00Z",
	}, etl.Metadata)
	assert.Equal(t, map[string]any{
		"entrypoint": "send", "templates": []string{"send (http)"}, "parameters": []string{"message"}, "created_at": "2026-08-20T12:00:00Z",
	}, assetByMRN(t, result, slackNotify).Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "data", "schedule": "0 2 * * *", "timezone": "Europe/London", "concurrency_policy": "Forbid", "suspended": false,
		"workflow_template": "data/nightly-etl", "created_at": "2026-09-02T09:35:00Z",
	}, assetByMRN(t, result, nightlyCron).Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "data", "schedule": "0 * * * *", "suspended": true, "entrypoint": "main", "templates": []string{"main (steps)"}, "created_at": "2026-09-03T10:00:00Z",
	}, assetByMRN(t, result, hourlyReport).Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "argocd", "project": "shop", "repo_url": "https://github.com/acme/shop-deploy.git", "path": "apps/api", "target_revision": "main",
		"destination_server": "https://kubernetes.default.svc", "destination_namespace": "shop", "auto_sync": true, "prune": true, "self_heal": true,
		"created_at": "2026-07-15T09:10:00Z",
	}, assetByMRN(t, result, appAPI).Metadata)
	assert.Equal(t, map[string]any{
		"namespace": "argocd", "project": "shop", "repo_urls": []string{"git@gitlab.com:acme/platform/charts.git", "https://charts.bitnami.com/bitnami"},
		"destination_name": "in-cluster", "destination_namespace": "shop-jobs", "auto_sync": false, "created_at": "2026-07-16T11:00:00Z",
	}, assetByMRN(t, result, appWorker).Metadata)
	shop := assetByMRN(t, result, projShop)
	assert.Equal(t, "Shop services", *shop.Description)
	assert.Equal(t, []string{"https://kubernetes.default.svc shop", "in-cluster shop-jobs"}, shop.Metadata["destinations"])

	k8s := func(typ, name string) string { return "mrn://asset/" + typ + "/kubernetes@k8s/" + name }
	hint := func(typ, name string) string { return "mrn://asset/" + typ + "/kubernetes@host=10.0.0.5:6443/" + name }
	assert.Equal(t, map[string]bool{
		extract + " -DEPENDS_ON-> " + nightlyETL:       true,
		slackNotify + " -DEPENDS_ON-> " + nightlyETL:   true,
		childReport + " -DEPENDS_ON-> " + hourlyReport: true,
		nightlyETL + " -DEPENDS_ON-> " + nightlyCron:   true,
		// From recent workflows: child-report's workflow is owned by a workflow of nightly-etl.
		childReport + " -DEPENDS_ON-> " + nightlyETL: true,

		projDefault + " -CONTAINS-> " + appMon:                             true,
		appMon + " -DEPLOYS-> " + hint("namespace", "monitoring"):          true,
		appMon + " -DEPLOYS-> " + hint("deployment", "monitoring-grafana"): true,

		projShop + " -CONTAINS-> " + appAPI:                                                         true,
		"mrn://asset/repository/github@git/acme.shop-deploy -FEEDS-> " + appAPI:                     true,
		appAPI + " -DEPLOYS-> " + k8s("namespace", "shop"):                                          true,
		appAPI + " -DEPLOYS-> " + k8s("service", "shop-shop-api"):                                   true,
		appAPI + " -DEPLOYS-> " + k8s("deployment", "shop-shop-api"):                                true,
		projShop + " -CONTAINS-> " + appWorker:                                                      true,
		`mrn://asset/repository/gitlab@git/"gitlab.com".acme.platform.charts -FEEDS-> ` + appWorker: true,
		appWorker + " -DEPLOYS-> " + k8s("namespace", "shop-jobs"):                                  true,
		appWorker + " -DEPLOYS-> " + k8s("statefulset", "shop-jobs-redis"):                          true,
		appWorker + " -DEPLOYS-> " + k8s("cronjob", "shop-jobs-cleanup"):                            true,
	}, edgeSet(result))
	assert.Len(t, result.Lineage, 18)

	// The token goes only to the server it belongs to, and lists are paged.
	assert.Equal(t, "100", f.calls(http.MethodGet, "/wf/api/v1/workflow-templates/data")[0].Query["listOptions.limit"][0])
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	a, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	b, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Equal(t, a, b)
}

func TestDiscoverEveryNamespace(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflow-templates/", File: "workflow-templates-data.json"})
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/cron-workflows/", Body: `{"metadata":{},"items":[]}`})
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/", Body: `{"metadata":{},"items":[]}`})
	cfg := f.config(map[string]any{"argocd_url": nil, "argocd_token": nil})
	delete(cfg, "namespaces")
	delete(cfg, "argocd_url")
	result, err := (&Source{}).Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, result.Assets, 4)
}

func TestDiscoverFollowsContinueTokens(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/cron-workflows/data", Body: `{"metadata":{"continue":"page2"},"items":[{"metadata":{"name":"a","namespace":"data"},"spec":{"schedules":["@daily"],"workflowSpec":{}}}]}`})
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/cron-workflows/data", Query: map[string]string{"listOptions.continue": "page2"}, Body: `{"metadata":{},"items":[{"metadata":{"name":"b","namespace":"data"},"spec":{"schedules":["@hourly"],"workflowSpec":{}}}]}`})
	cfg := f.config(map[string]any{"page_size": 1})
	delete(cfg, "argocd_url")
	result, err := (&Source{}).Discover(context.Background(), cfg)
	require.NoError(t, err)
	assetByMRN(t, result, "mrn://asset/cronworkflow/argo-workflows@test/data.a")
	assetByMRN(t, result, "mrn://asset/cronworkflow/argo-workflows@test/data.b")
}

// A read that fails fails the run rather than sending fewer assets (R-PLUGIN-8).
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for name, r := range map[string]route{
		"cluster templates": {Method: http.MethodGet, Path: "/wf/api/v1/cluster-workflow-templates", Status: http.StatusForbidden, Body: `{"code":7,"message":"forbidden"}`},
		"recent workflows":  {Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Status: http.StatusForbidden, Body: `{"code":7,"message":"forbidden"}`},
		"projects":          {Method: http.MethodGet, Path: "/cd/api/v1/projects", Status: http.StatusForbidden, Body: `{"error":"permission denied","message":"permission denied"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.override(r)
			_, err := (&Source{}).Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverWithoutOptionalParts(t *testing.T) {
	f := newFake(t)
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{
		"include_cluster_templates": false, "include_cron_workflows": false, "workflow_lineage": false,
		"include_projects": false, "deployment_lineage": false,
	}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 6)
	// Only extract-orders -> nightly-etl is left: slack-notify is not catalogued.
	assert.Equal(t, map[string]bool{extract + " -DEPENDS_ON-> " + nightlyETL: true}, edgeSet(result))
	assert.Empty(t, f.calls(http.MethodGet, "/wf/api/v1/cluster-workflow-templates"))
	assert.Empty(t, f.calls(http.MethodGet, "/cd/api/v1/projects"))
}

func TestDiscoverProjectFilter(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/cd/api/v1/applications", Query: map[string]string{"projects": "shop"}, File: "applications.json"})
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"projects": []any{"shop"}}))
	require.NoError(t, err)
	for _, a := range result.Assets {
		assert.NotEqual(t, appMon, *a.MRN)
		assert.NotEqual(t, projDefault, *a.MRN)
	}
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"no server":            {},
		"argocd without token": {"argocd_url": "https://argocd.example.com"},
		"bad scheme":           {"workflows_url": "ftp://argo.example.com"},
		"credentials in url":   {"workflows_url": "https://u:p@argo.example.com"},
		"bad namespace":        {"workflows_url": "https://argo.example.com", "namespaces": []any{"Data"}},
		"bad git provider":     {"workflows_url": "https://argo.example.com", "git_providers": map[string]any{"git.example.com": "bitbucket"}},
		"bad cron entry":       {"workflows_url": "https://argo.example.com", "tools": map[string]any{"cron_workflows": []any{"nightly"}}},
		"too many workflows":   {"workflows_url": "https://argo.example.com", "recent_workflows": 501},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(cfg)
			assert.Error(t, err)
		})
	}
	_, err := s.Validate(pluginsdk.RawConfig{"argocd_url": "https://argocd.example.com/argo-cd/", "argocd_token": "t"})
	assert.NoError(t, err)
}

func TestDefaults(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"workflows_url": "https://argo.example.com/"})
	require.NoError(t, err)
	assert.True(t, config.IncludeClusterTemplates)
	assert.True(t, config.IncludeCronWorkflows)
	assert.True(t, config.WorkflowLineage)
	assert.True(t, config.IncludeProjects)
	assert.True(t, config.DeploymentLineage)
	assert.Equal(t, 100, config.RecentWorkflows)
	assert.Equal(t, 100, config.PageSize)
	assert.Equal(t, "https://argo.example.com", config.WorkflowsURL)

	config, err = loadConfig(pluginsdk.RawConfig{"workflows_url": "https://argo.example.com", "include_cluster_templates": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeClusterTemplates)
}
