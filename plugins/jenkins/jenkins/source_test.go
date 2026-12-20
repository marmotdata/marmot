package jenkins

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mrnData       = "mrn://asset/folder/jenkins/data"
	mrnOrdersETL  = "mrn://asset/job/jenkins/data.orders-etl"
	mrnReport     = "mrn://asset/job/jenkins/data.report"
	mrnShop       = "mrn://asset/folder/jenkins/data.shop"
	mrnShopMain   = "mrn://asset/job/jenkins/data.shop.main"
	mrnDeployAPI  = "mrn://asset/job/jenkins/deploy-api"
	mrnPlatform   = "mrn://asset/folder/jenkins/platform"
	mrnReleases   = "mrn://asset/view/jenkins/releases"
	mrnBuiltIn    = "mrn://asset/node/jenkins/built-in-node"
	mrnAgent      = "mrn://asset/node/jenkins/agent-1"
	mrnGHOrders   = "mrn://asset/repository/github/shop.orders-etl"
	mrnGHStore    = "mrn://asset/repository/github/shop.storefront"
	mrnGLDeploy   = `mrn://asset/repository/gitlab/"gitlab.com".shop.platform.deploy`
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"
	edgeFeeds     = "FEEDS"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := (&Source{}).Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return result
}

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
	sort.Strings(out)
	return out
}

func edge(source, edgeType, target string) string { return source + " -" + edgeType + "-> " + target }

func TestDiscoverCataloguesFoldersJobsViewsAndNodes(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	assets := byMRN(result)

	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{mrnData, mrnOrdersETL, mrnReport, mrnShop, mrnShopMain, mrnDeployAPI, mrnPlatform, mrnReleases, mrnBuiltIn, mrnAgent}, mrns, "the all view is left out")

	deploy := assets[mrnDeployAPI]
	assert.Equal(t, "Job", deploy.Type)
	assert.Equal(t, "deploy-api", *deploy.Name)
	assert.Equal(t, "Deploys the API.", *deploy.Description)
	assert.Equal(t, []string{"Jenkins"}, deploy.Providers)
	assert.Equal(t, f.srv.URL+"/job/deploy-api/", deploy.ExternalLinks[0].URL)
	assert.Equal(t, map[string]any{
		"full_name": "deploy-api", "job_kind": "freestyle", "job_class": "hudson.model.FreeStyleProject",
		"disabled": false, "buildable": true, "concurrent_build": false, "label_expression": "linux",
		"parameters": []map[string]any{
			{"name": "ENVIRONMENT", "type": "ChoiceParameterDefinition", "choices": []string{"staging", "production"}, "default": "staging"},
			{"name": "VERSION", "type": "StringParameterDefinition", "default": "latest"},
			{"name": "DRY_RUN", "type": "BooleanParameterDefinition", "default": false},
			{"name": "TOKEN", "type": "PasswordParameterDefinition"},
		},
		"last_build_result": "SUCCESS",
		"poll_schedule":     "H/5 * * * *",
		"scm_type":          "git",
		"repository_urls":   []string{"git@gitlab.com:shop/platform/deploy.git"},
		"branches":          []string{"*/release"},
	}, deploy.Metadata)

	etl := assets[mrnOrdersETL]
	assert.Equal(t, map[string]any{
		"full_name": "data/orders-etl", "job_kind": "pipeline", "job_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob",
		"disabled": false, "buildable": true, "concurrent_build": true,
		"last_build_result": "FAILURE",
		"schedule":          "H 3 * * *",
		"scm_type":          "git",
		"script_path":       "ci/Jenkinsfile",
		"repository_urls":   []string{"https://github.com/shop/orders-etl.git"},
		"branches":          []string{"*/main"},
	}, etl.Metadata, "the credentials in the remote never reach the catalog")

	assert.Equal(t, map[string]any{"full_name": "data", "job_kind": "folder", "job_class": "com.cloudbees.hudson.plugins.folder.Folder"}, assets[mrnData].Metadata)
	assert.Equal(t, "Folder", assets[mrnShop].Type)
	assert.Equal(t, map[string]any{
		"full_name": "data/shop", "job_kind": "multibranch", "job_class": "org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject",
		"scm_type": "github", "repository_urls": []string{"https://github.com/shop/storefront"},
	}, assets[mrnShop].Metadata)
	assert.Equal(t, map[string]any{
		"full_name": "platform", "job_kind": "organization_folder", "job_class": "jenkins.branch.OrganizationFolder",
		"scm_type": "github", "scm_owner": "shop",
	}, assets[mrnPlatform].Metadata)
	assert.Equal(t, "UNSTABLE", assets[mrnShopMain].Metadata["last_build_result"])

	assert.Equal(t, map[string]any{"view_class": "hudson.model.ListView", "jobs": []string{"deploy-api"}}, assets[mrnReleases].Metadata)
	assert.Equal(t, "Release jobs", *assets[mrnReleases].Description)
	assert.Equal(t, map[string]any{"node_kind": "built_in", "node_class": "hudson.model.Hudson$MasterComputer", "num_executors": 0}, assets[mrnBuiltIn].Metadata)
	assert.Equal(t, map[string]any{"node_kind": "agent", "node_class": "hudson.slaves.SlaveComputer", "num_executors": 2, "labels": []string{"linux"}}, assets[mrnAgent].Metadata)

	for _, a := range result.Assets {
		assert.NotContains(t, strings.ToLower(toJSON(t, a)), "s3cret")
		assert.NotContains(t, toJSON(t, a), "should-never-appear")
	}
}

func TestDiscoverLineage(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	assert.Equal(t, sorted(
		edge(mrnData, edgeContains, mrnOrdersETL),
		edge(mrnData, edgeContains, mrnReport),
		edge(mrnData, edgeContains, mrnShop),
		edge(mrnShop, edgeContains, mrnShopMain),
		edge(mrnGHOrders, edgeFeeds, mrnOrdersETL),
		edge(mrnGHStore, edgeFeeds, mrnShop),
		edge(mrnGLDeploy, edgeFeeds, mrnDeployAPI),
		// orders-etl's ReverseBuildTrigger watches ../deploy-api; missing-job names nothing.
		edge(mrnDeployAPI, edgeDependsOn, mrnOrdersETL),
		// report's script builds orders-etl, relative to its folder, and ../deploy-api; a name built at run time is skipped.
		edge(mrnReport, edgeDependsOn, mrnOrdersETL),
		edge(mrnReport, edgeDependsOn, mrnDeployAPI),
	), edges(result))
}

func TestDiscoverLineageOff(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"discover_lineage": false})
	assert.Empty(t, result.Lineage)
	assert.Len(t, result.Assets, 10)
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	assert.Equal(t, toJSON(t, discover(t, f, nil)), toJSON(t, discover(t, f, nil)))
}

func TestDiscoverScopedToFolders(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"folders": []any{"data/shop", "nowhere"}, "include_nodes": false})
	var mrns []string
	for m := range byMRN(result) {
		mrns = append(mrns, m)
	}
	// The releases view lists no job in scope, so it is left out too.
	assert.ElementsMatch(t, []string{mrnShop, mrnShopMain}, mrns)
	assert.Equal(t, sorted(edge(mrnShop, edgeContains, mrnShopMain), edge(mrnGHStore, edgeFeeds, mrnShop)), edges(result))
}

func TestDiscoverWithoutConfigReadsNoConfigXML(t *testing.T) {
	f := newFake(t)
	f.failWith("/job/deploy-api/config.xml", http.StatusForbidden)
	result := discover(t, f, map[string]any{"include_config": false, "include_views": false, "include_nodes": false})
	deploy := byMRN(result)[mrnDeployAPI]
	assert.NotContains(t, deploy.Metadata, "scm_type")
	assert.NotContains(t, deploy.Metadata, "poll_schedule")
	assert.Len(t, result.Assets, 7)
}

// A read that fails for one job fails the run rather than sending the job without its configuration (R-PLUGIN-8).
func TestDiscoverFailsOnPartialReads(t *testing.T) {
	for _, path := range []string{"/job/deploy-api/config.xml", "/job/data/api/json", "/api/json", "/computer/api/json"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.failWith(path, http.StatusForbidden)
			_, err := (&Source{}).Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverRejectsBadCredentials(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"api_token": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestValidate(t *testing.T) {
	ok := pluginsdk.RawConfig{"url": "https://jenkins.example.com/", "username": "marmot", "api_token": "t"}
	_, err := (&Source{}).Validate(ok)
	require.NoError(t, err)

	for name, change := range map[string]map[string]any{
		"missing url":         {"url": nil},
		"missing token":       {"api_token": nil},
		"not http":            {"url": "ftp://jenkins.example.com"},
		"credentials in url":  {"url": "https://u:p@jenkins.example.com"},
		"query in url":        {"url": "https://jenkins.example.com/?a=b"},
		"depth too large":     {"max_depth": 51},
		"dot folder":          {"folders": []any{"data/../x"}},
		"empty tool job":      {"tools": map[string]any{"jobs": []any{""}}},
		"control in tool job": {"tools": map[string]any{"jobs": []any{"a\nb"}}},
	} {
		t.Run(name, func(t *testing.T) {
			c := pluginsdk.RawConfig{}
			for k, v := range ok {
				c[k] = v
			}
			for k, v := range change {
				if v == nil {
					delete(c, k)
				} else {
					c[k] = v
				}
			}
			_, err := (&Source{}).Validate(c)
			assert.Error(t, err)
		})
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"url": "https://jenkins.example.com/ci/", "username": "u", "api_token": "t"})
	require.NoError(t, err)
	assert.True(t, config.IncludeConfig)
	assert.True(t, config.IncludeViews)
	assert.True(t, config.IncludeNodes)
	assert.True(t, config.DiscoverLineage)
	assert.Equal(t, []string{"github.com"}, config.GitHubHosts)
	assert.Equal(t, []string{"gitlab.com"}, config.GitLabHosts)
	assert.Equal(t, 10, config.MaxDepth)

	config, err = loadConfig(pluginsdk.RawConfig{"url": "https://jenkins.example.com", "username": "u", "api_token": "t", "include_config": false, "discover_lineage": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeConfig, "an explicit false is kept (R-PLUGIN-3)")
	assert.False(t, config.DiscoverLineage)
}

func TestJobPathEscapesEachSegment(t *testing.T) {
	assert.Equal(t, "/job/data/job/orders%20etl", jobPath("data/orders etl"))
	assert.Equal(t, "/job/a%3Fb/job/c%23d", jobPath("a?b/c#d"))
	assert.Equal(t, "", jobPath(""))
}

func TestBaseURLWithPathPrefix(t *testing.T) {
	base, err := parseBaseURL("https://ci.example.com/jenkins/")
	require.NoError(t, err)
	c := newClient(http.DefaultClient, base, "u", "t")
	assert.Equal(t, "https://ci.example.com/jenkins/job/a/job/b/", c.itemURL("a/b"))
	assert.Equal(t, "https://ci.example.com/jenkins/job/a/api/json?tree=x", c.endpoint("/job/a/api/json", map[string][]string{"tree": {"x"}}))
}

func sorted(s ...string) []string {
	sort.Strings(s)
	return s
}
