package gitea

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedFake builds the same shape of organisation the E2E fixture seeds: a busy repository, a quiet one, an archived one and a private one.
func seedFake(t *testing.T) *fakeGitea {
	f := newFake(t)
	f.addRepo("pipelines", func(r *fakeRepo) {
		r.repo.Description = "Batch pipelines"
		r.repo.Topics = []string{"etl", "orders"}
		r.repo.Language = "Python"
		r.languages = map[string]int64{"Shell": 10, "Python": 200}
		r.files["orders.py"] = "import os\nprint(1)\n"
		r.files[".gitea/workflows/ci.yml"] = "name: CI\n"
		r.workflows = []workflow{{ID: "ci.yml", Name: "CI", Path: ".gitea/workflows/ci.yml", State: "active", HTMLURL: r.repo.HTMLURL + "/src/branch/main/.gitea/workflows/ci.yml"}}
		r.teams = []team{
			{Name: "Owners", Permission: "owner", IncludesAllRepositories: true},
			{Name: "data-eng", Permission: "none", UnitsMap: map[string]string{"repo.code": "write"}},
			{Name: "analysts", Permission: "none", UnitsMap: map[string]string{"repo.code": "read"}},
		}
		r.labels = []label{{ID: 1, Name: "data-quality"}, {ID: 2, Name: "kind/bug", Exclusive: true}}
		recent := time.Now().Add(-24 * time.Hour)
		stale := time.Now().Add(-90 * 24 * time.Hour)
		feature := branch{Name: "feature/dedupe"}
		feature.Commit.ID = "b" + "0123456789012345678901234567890123456789"[:39]
		feature.Commit.Timestamp = &stale
		old := branch{Name: "old-experiment"}
		old.Commit.ID = "d" + "0123456789012345678901234567890123456789"[:39]
		old.Commit.Timestamp = &stale
		fresh := branch{Name: "fresh"}
		fresh.Commit.ID = "e" + "0123456789012345678901234567890123456789"[:39]
		fresh.Commit.Timestamp = &recent
		r.branches = append(r.branches, feature, old, fresh)
		head := r.repo
		r.pulls = []pullRequest{{Number: 1, Title: "Dedupe orders", Body: "Removes duplicate rows.", State: "open", HTMLURL: r.repo.HTMLURL + "/pulls/1",
			User: account{Login: "e2e-admin"}, Labels: []label{{ID: 1, Name: "data-quality"}}, Head: prBranch{Ref: "feature/dedupe", SHA: feature.Commit.ID, Repo: &head},
			Base: prBranch{Ref: "main"}, CreatedAt: t0, UpdatedAt: t0}}
		r.issues = []issue{
			{Number: 1, Title: "Dedupe orders", State: "open", PullRequest: &struct{}{}, User: account{Login: "e2e-admin"}},
			{Number: 2, Title: "Orders double counted", Body: "Daily totals are high.", State: "open", HTMLURL: r.repo.HTMLURL + "/issues/2",
				User: account{Login: "e2e-admin"}, Labels: []label{{ID: 1, Name: "data-quality"}}, CreatedAt: t0, UpdatedAt: t0},
			{Number: 3, Title: "Old question", State: "closed", User: account{Login: "e2e-admin"}},
		}
	})
	f.addRepo("warehouse-models", func(r *fakeRepo) {
		r.repo.Description = "dbt models"
		r.repo.HasActions = false
	})
	f.addRepo("legacy-reports", func(r *fakeRepo) { r.repo.Archived = true })
	f.addRepo("secrets", func(r *fakeRepo) { r.repo.Private = true })
	return f
}

func discover(t *testing.T, f *fakeGitea, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(context.Background(), f.config(extra))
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

func TestDiscoverCataloguesTheOrganisation(t *testing.T) {
	f := seedFake(t)
	res := discover(t, f, map[string]any{"zone": "z"})
	assets := byMRN(res)

	org := assets["mrn://asset/organization/gitea@z/analytics"]
	require.NotNil(t, org.MRN)
	assert.Equal(t, "Data team", *org.Description)
	assert.Equal(t, map[string]any{"name": "analytics", "full_name": "Analytics", "website": "https://analytics.example.com", "visibility": "public", "url": "https://git.example.com/analytics"}, org.Metadata, "links follow the server's html_url, not the address the API is reached at")

	repo := assets["mrn://asset/repository/gitea@z/analytics.pipelines"]
	require.NotNil(t, repo.MRN, "pipelines repository")
	assert.Equal(t, "analytics/pipelines", *repo.Name)
	assert.Equal(t, []string{"etl", "orders"}, repo.Tags)
	assert.Equal(t, []string{"Python", "Shell"}, repo.Metadata["languages"])
	assert.Equal(t, []string{"data-eng"}, repo.Metadata["owners"], "only teams that write and do not hold every repository")
	assert.Equal(t, "2026-03-01T10:00:00Z", repo.Metadata["created_at"])

	_, archived := assets["mrn://asset/repository/gitea@z/analytics.legacy-reports"]
	_, private := assets["mrn://asset/repository/gitea@z/analytics.secrets"]
	assert.False(t, archived, "archived repositories are left out by default")
	assert.False(t, private, "private repositories are left out by default")

	// Active branches: main, the open pull request's head however stale, and the fresh one.
	for _, b := range []string{"main", "feature-dedupe", "fresh"} {
		assert.Contains(t, assets, "mrn://asset/branch/gitea@z/analytics.pipelines."+b)
	}
	assert.NotContains(t, assets, "mrn://asset/branch/gitea@z/analytics.pipelines.old-experiment")

	pr := assets["mrn://asset/pull-request/gitea@z/analytics.pipelines.1"]
	require.NotNil(t, pr.MRN)
	assert.Equal(t, "open", pr.Metadata["state"])
	assert.Equal(t, false, pr.Metadata["opened_by_marmot"])
	assert.Equal(t, []string{"data-quality"}, pr.Tags)

	is := assets["mrn://asset/issue/gitea@z/analytics.pipelines.2"]
	require.NotNil(t, is.MRN)
	assert.Equal(t, "Orders double counted", *is.Description)
	assert.NotContains(t, assets, "mrn://asset/issue/gitea@z/analytics.pipelines.1", "a pull request is not an issue")
	assert.NotContains(t, assets, "mrn://asset/issue/gitea@z/analytics.pipelines.3", "closed issues are left out")

	wf := assets[`mrn://asset/workflow/gitea@z/analytics.pipelines.".gitea-workflows-ci.yml"`]
	require.NotNil(t, wf.MRN, "workflow")
	assert.Equal(t, "CI", wf.Metadata["workflow"])
	for _, a := range res.Assets {
		if a.Type == workflowType {
			assert.Equal(t, "analytics/pipelines", a.Metadata["repository"], "warehouse-models has Actions off, so no workflows")
		}
	}

	edges := map[string]bool{}
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
		edges[e.Source+" -> "+e.Target] = true
	}
	assert.True(t, edges["mrn://asset/organization/gitea@z/analytics -> mrn://asset/repository/gitea@z/analytics.pipelines"])
	assert.True(t, edges["mrn://asset/repository/gitea@z/analytics.pipelines -> mrn://asset/issue/gitea@z/analytics.pipelines.2"])

	var docs []string
	for _, d := range res.Documentation {
		docs = append(docs, d.MRN)
	}
	assert.Contains(t, docs, "mrn://asset/repository/gitea@z/analytics.pipelines")
	assert.Contains(t, docs, "mrn://asset/issue/gitea@z/analytics.pipelines.2")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := seedFake(t)
	first := discover(t, f, nil)
	second := discover(t, f, nil)
	require.Len(t, second.Assets, len(first.Assets))
	for i := range first.Assets {
		assert.Equal(t, first.Assets[i].Metadata, second.Assets[i].Metadata)
	}
	assert.Equal(t, first.Lineage, second.Lineage)
}

func TestDiscoverHonoursIncludes(t *testing.T) {
	f := seedFake(t)
	res := discover(t, f, map[string]any{
		"include_private": true, "include_archived": true, "include_branches": false, "include_pull_requests": false,
		"include_issues": false, "include_workflows": false, "include_readme": false, "include_teams": false,
	})
	types := map[string]int{}
	for _, a := range res.Assets {
		types[a.Type]++
	}
	assert.Equal(t, map[string]int{"Organization": 1, "Repository": 4}, types)
	assert.Empty(t, res.Documentation)
	assert.NotContains(t, f.requests, "GET /api/v1/repos/analytics/pipelines/teams")

	all := discover(t, f, map[string]any{"branches": "all", "include_pull_requests": false})
	assert.Contains(t, byMRN(all), "mrn://asset/branch/gitea/analytics.pipelines.old-experiment", "branches: all keeps stale branches")
}

func TestDiscoverTopicsAndRepositories(t *testing.T) {
	f := seedFake(t)
	res := discover(t, f, map[string]any{"topics": []any{"etl"}, "include_branches": false})
	repos := 0
	for _, a := range res.Assets {
		if a.Type == repositoryType {
			repos++
			assert.Equal(t, "analytics/pipelines", *a.Name)
		}
	}
	assert.Equal(t, 1, repos)

	res = discover(t, f, map[string]any{"repositories": []any{"warehouse-models"}})
	assert.Contains(t, byMRN(res), "mrn://asset/repository/gitea/analytics.warehouse-models")
	assert.NotContains(t, byMRN(res), "mrn://asset/repository/gitea/analytics.pipelines")

	_, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"repositories": []any{"gone"}}))
	assert.ErrorContains(t, err, "not on the server", "R-PLUGIN-8: a configured repository that is not returned fails the run")
}

// R-PLUGIN-8: a read that fails for one repository fails the run rather than send it with fields empty.
func TestDiscoverFailsTheRunOnAPartialRead(t *testing.T) {
	for _, path := range []string{
		"/api/v1/repos/analytics/pipelines/teams",
		"/api/v1/repos/analytics/pipelines/languages",
		"/api/v1/repos/analytics/pipelines/branches",
		"/api/v1/repos/analytics/pipelines/issues",
		"/api/v1/repos/analytics/pipelines/actions/workflows",
		"/api/v1/repos/analytics/pipelines/contents",
	} {
		t.Run(path, func(t *testing.T) {
			f := seedFake(t)
			f.fail[path] = http.StatusForbidden
			_, err := (&Source{}).Discover(context.Background(), f.config(nil))
			assert.Error(t, err)
		})
	}
}

func TestDiscoverWorkflowsWithoutTheWorkflowsAPI(t *testing.T) {
	f := seedFake(t)
	f.repos["pipelines"].noWorkflowsAPI = true
	f.repos["pipelines"].files[".forgejo/workflows/nightly.yaml"] = "on: schedule\n"
	res := discover(t, f, nil)
	var paths []string
	for _, a := range res.Assets {
		if a.Type == workflowType {
			paths = append(paths, a.Metadata["path"].(string))
			assert.NotContains(t, a.Metadata, "state")
		}
	}
	slices.Sort(paths)
	assert.Equal(t, []string{".forgejo/workflows/nightly.yaml", ".gitea/workflows/ci.yml"}, paths)
}

func TestDiscoverPackages(t *testing.T) {
	f := seedFake(t)
	linked := f.repos["pipelines"].repo
	hidden := f.repos["secrets"].repo
	f.packages = []pkg{
		{Type: "generic", Name: "orders-export", Repository: &linked},
		{Type: "generic", Name: "orders-export", Repository: &linked},
		{Type: "container", Name: "base-image"},
		{Type: "npm", Name: "private-lib", Repository: &hidden},
	}
	res := discover(t, f, map[string]any{"include_packages": true, "zone": "z"})
	assets := byMRN(res)
	p := assets["mrn://asset/package/gitea@z/analytics.generic.orders-export"]
	require.NotNil(t, p.MRN)
	assert.Equal(t, "analytics/pipelines", p.Metadata["repository"])
	assert.Contains(t, assets, "mrn://asset/package/gitea@z/analytics.container.base-image")
	assert.NotContains(t, assets, "mrn://asset/package/gitea@z/analytics.npm.private-lib", "linked to a repository the settings leave out")
	edges := map[string]bool{}
	for _, e := range res.Lineage {
		edges[e.Source+" -> "+e.Target] = true
	}
	assert.True(t, edges["mrn://asset/repository/gitea@z/analytics.pipelines -> mrn://asset/package/gitea@z/analytics.generic.orders-export"])
	assert.True(t, edges["mrn://asset/organization/gitea@z/analytics -> mrn://asset/package/gitea@z/analytics.container.base-image"])
}

func TestDiscoverAUser(t *testing.T) {
	f := seedFake(t)
	f.isOrg = false
	res := discover(t, f, nil)
	for _, a := range res.Assets {
		assert.NotEqual(t, organizationType, a.Type)
		assert.NotContains(t, a.Metadata, "owners", "a user has no teams")
	}
}

func TestValidate(t *testing.T) {
	s := &Source{}
	ok := map[string]any{"url": "https://git.example.com", "owner": "analytics", "token": "x"}
	_, err := s.Validate(ok)
	require.NoError(t, err)

	for name, mutate := range map[string]func(map[string]any){
		"plain http off loopback": func(c map[string]any) { c["url"] = "http://git.example.com" },
		"credentials in url":      func(c map[string]any) { c["url"] = "https://u:p@git.example.com" },
		"no url":                  func(c map[string]any) { delete(c, "url") },
		"bad owner":               func(c map[string]any) { c["owner"] = "a/b" },
		"bad repository":          func(c map[string]any) { c["repositories"] = []any{"../x"} },
		"bad branches":            func(c map[string]any) { c["branches"] = "some" },
		"bad prefix":              func(c map[string]any) { c["tools"] = map[string]any{"branch_prefix": "Marmot"} },
		"writes wider than reads": func(c map[string]any) {
			c["repositories"] = []any{"pipelines"}
			c["tools"] = map[string]any{"repos": []any{"other"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := map[string]any{}
			for k, v := range ok {
				c[k] = v
			}
			mutate(c)
			_, err := s.Validate(c)
			assert.Error(t, err)
		})
	}

	// http on loopback is accepted, and a pasted API URL is trimmed to the server.
	u, err := parseServerURL("http://127.0.0.1:3000/api/v1/")
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:3000", u.String())

	// A connected pipeline may leave the URL to the connection.
	_, err = s.Validate(map[string]any{"owner": "analytics", "connection": "moa1.grant"})
	require.NoError(t, err)
}

// R-PLUGIN-2, R-PLUGIN-3: defaults are set in code, and a bool that defaults to true stays false when set so.
func TestDefaults(t *testing.T) {
	c, err := loadConfig(map[string]any{"url": "https://git.example.com", "owner": "analytics", "token": "x"})
	require.NoError(t, err)
	assert.True(t, c.IncludeReadme)
	assert.True(t, c.IncludeTeams)
	assert.True(t, c.IncludeBranches)
	assert.True(t, c.IncludePullRequests)
	assert.True(t, c.IncludeIssues)
	assert.True(t, c.IncludeWorkflows)
	assert.False(t, c.IncludePackages)
	assert.False(t, c.IncludePrivate)
	assert.Equal(t, branchesActive, c.Branches)
	assert.Equal(t, defaultBranchMaxAgeDays, c.BranchMaxAgeDays)

	c, err = loadConfig(map[string]any{"url": "https://git.example.com", "owner": "analytics", "token": "x", "include_issues": false, "include_readme": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeIssues)
	assert.False(t, c.IncludeReadme)
}

func TestConnectionWithoutTokenIsRefused(t *testing.T) {
	_, err := (&Source{}).Discover(context.Background(), map[string]any{"owner": "analytics", "connection": "moa1.grant", "url": "https://git.example.com"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	for _, f := range m.ConfigSpec {
		if f.Name == "token" || f.Name == "connection" {
			assert.True(t, f.Sensitive, f.Name)
		}
	}
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}
