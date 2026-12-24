package github

import (
	"context"
	"regexp"
	"slices"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func findAsset(result *pluginsdk.DiscoveryResult, name string) *pluginsdk.Asset {
	for i, a := range result.Assets {
		if a.Name != nil && *a.Name == name {
			return &result.Assets[i]
		}
	}
	return nil
}

// assetNames returns the names of the repositories discovered.
func assetNames(result *pluginsdk.DiscoveryResult) []string {
	return namesOf(result, assetType)
}

func namesOf(result *pluginsdk.DiscoveryResult, assetType string) []string {
	var names []string
	for _, a := range result.Assets {
		if a.Type == assetType {
			names = append(names, *a.Name)
		}
	}
	return names
}

// orgFixture is an organisation with one repository of each kind discovery
// must tell apart.
func orgFixture(t *testing.T) *fakeGitHub {
	f := newFake(t)
	f.addRepo("pipelines", map[string]any{
		"private": true, "visibility": "private", "description": "Nightly ETL", "language": "Python",
		"topics": []string{"data", "etl"}, "stargazers_count": 3, "license": map[string]any{"spdx_id": "Apache-2.0"},
		"pushed_at": "2026-11-20T10:00:00Z",
	}, map[string]string{
		"README.md":          "# Pipelines\n\nRuns the nightly loads.\n",
		".github/CODEOWNERS": "# owners\n* @acme/data @alice\n/docs/ @acme/writers\n",
		"dags/nightly.py":    "SCHEDULE = \"@daily\"\n",
	})
	f.addRepo("website", map[string]any{"topics": []string{"web"}}, map[string]string{"index.html": "<p>hi</p>"})
	f.addRepo("legacy", map[string]any{"archived": true, "topics": []string{"data"}}, map[string]string{"README.md": "old"})
	f.addRepo("internal-tools", map[string]any{"visibility": "internal", "topics": []string{"data"}}, map[string]string{"x": "y"})
	return f
}

func discover(t *testing.T, f *fakeGitHub, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{}
	raw, err := s.Validate(f.config(extra))
	require.NoError(t, err)
	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	return result
}

func TestDiscoverOrganisation(t *testing.T) {
	f := orgFixture(t)
	result := discover(t, f, map[string]any{"include_codeowners": true, "tags": []string{"github", "${language}"}})

	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/website", "acme/internal-tools"}, assetNames(result), "archived is left out by default")

	a := findAsset(result, "acme/pipelines")
	require.NotNil(t, a)
	assert.Equal(t, "Repository", a.Type)
	assert.Equal(t, []string{"GitHub"}, a.Providers)
	assert.Equal(t, "mrn://asset/repository/github/acme.pipelines", *a.MRN)
	assert.Equal(t, "Nightly ETL", *a.Description)
	assert.Equal(t, []string{"github", "Python", "data", "etl"}, a.Tags, "config tags, interpolated, then topics")
	assert.Equal(t, "main", a.Metadata["default_branch"])
	assert.Equal(t, "private", a.Metadata["visibility"])
	assert.Equal(t, "Apache-2.0", a.Metadata["license"])
	assert.Equal(t, "2026-11-20T10:00:00Z", a.Metadata["pushed_at"])
	assert.Equal(t, []string{"@acme/data", "@alice"}, a.Metadata["owners"], "the catch-all rule's owners only")
	require.Len(t, a.ExternalLinks, 1)
	assert.Equal(t, "https://github.com/acme/pipelines", a.ExternalLinks[0].URL)

	require.Len(t, result.Documentation, 1, "only pipelines has a README")
	assert.Equal(t, *a.MRN, result.Documentation[0].MRN)
	assert.Contains(t, result.Documentation[0].Content, "Runs the nightly loads.")
	for _, e := range result.Lineage {
		assert.Equal(t, "CONTAINS", e.Type, "only containment, never guessed data lineage")
	}
}

// childFixture is orgFixture with a feature branch, an open and a closed
// pull request, an issue and a repository with issues turned off.
func childFixture(t *testing.T) *fakeGitHub {
	f := orgFixture(t)
	f.commit("pipelines", "feat/backfill", map[string]string{"dags/backfill.py": "x"}, nil)
	f.repos["pipelines"].pulls[1] = &fakePR{number: 1, title: "Add backfill", body: "Backfills **2025**.", state: "open",
		head: "feat/backfill", base: "main", headRepo: "acme/pipelines", user: "alice", created: f.clock, updated: f.clock}
	f.repos["pipelines"].pulls[2] = &fakePR{number: 2, title: "Old", state: "closed", head: "old", base: "main", user: "bob", created: f.clock, updated: f.clock}
	f.repos["pipelines"].issues = []map[string]any{
		{"number": 3, "title": "Nightly load is slow", "body": "Takes 4h.", "html_url": "https://github.com/acme/pipelines/issues/3",
			"user": map[string]any{"login": "carol"}, "labels": []map[string]any{{"name": "bug"}}, "assignees": []map[string]any{{"login": "alice"}},
			"comments": 2, "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-02T00:00:00Z"},
		{"number": 1, "title": "Add backfill", "pull_request": map[string]any{}, "user": map[string]any{"login": "alice"},
			"created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-02T00:00:00Z"},
	}
	f.repos["website"].issues = nil
	return f
}

func TestDiscoverBranchesPullRequestsAndIssues(t *testing.T) {
	for _, path := range []string{"graphql", "rest"} {
		t.Run(path, func(t *testing.T) {
			f := childFixture(t)
			f.noGraphQL = path == "rest"
			checkChildren(t, f)
			if path == "graphql" {
				for _, p := range []string{"/branches", "/pulls", "/issues", "/readme"} {
					assert.False(t, f.requested("GET /repos/acme/pipelines"+p), "GraphQL answered %s", p)
				}
			}
		})
	}
}

func checkChildren(t *testing.T, f *fakeGitHub) {
	t.Helper()
	result := discover(t, f, map[string]any{"repositories": []string{"pipelines", "website"}})

	assert.ElementsMatch(t, []string{"acme/pipelines:feat/backfill", "acme/pipelines:main", "acme/website:main"}, namesOf(result, branchType))
	assert.Equal(t, []string{"acme/pipelines#1"}, namesOf(result, pullRequestType), "open pull requests only")
	assert.Equal(t, []string{"acme/pipelines#3"}, namesOf(result, issueType), "pull requests in the issues API are not issues; disabled issues are skipped")

	main := findAsset(result, "acme/pipelines:main")
	require.NotNil(t, main)
	assert.Equal(t, "mrn://asset/branch/github/acme.pipelines.main", *main.MRN)
	assert.Equal(t, true, main.Metadata["default"])
	assert.Equal(t, "https://github.com/acme/pipelines/tree/feat/backfill", findAsset(result, "acme/pipelines:feat/backfill").Metadata["url"])

	pr := findAsset(result, "acme/pipelines#1")
	require.NotNil(t, pr)
	assert.Equal(t, "Add backfill", *pr.Description)
	assert.Equal(t, "feat/backfill", pr.Metadata["head_branch"])
	assert.Equal(t, "alice", pr.Metadata["author"])

	is := findAsset(result, "acme/pipelines#3")
	require.NotNil(t, is)
	assert.Equal(t, "mrn://asset/issue/github/acme.pipelines.3", *is.MRN)
	assert.Equal(t, []string{"bug"}, is.Metadata["labels"])
	assert.Equal(t, []string{"alice"}, is.Metadata["assignees"])
	assert.Contains(t, is.Tags, "bug", "labels become tags")

	repo := findAsset(result, "acme/pipelines")
	for _, child := range []*pluginsdk.Asset{main, pr, is} {
		assert.Contains(t, result.Lineage, pluginsdk.LineageEdge{Source: *repo.MRN, Target: *child.MRN, Type: "CONTAINS"})
	}
	docs := map[string]string{}
	for _, d := range result.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, "Backfills **2025**.", docs[*pr.MRN])
	assert.Equal(t, "Takes 4h.", docs[*is.MRN])

	result = discover(t, f, map[string]any{"include_branches": false, "include_pull_requests": false, "include_issues": false})
	assert.Equal(t, len(assetNames(result)), len(result.Assets), "each kind can be turned off")
	assert.Empty(t, result.Lineage)
}

func TestDiscoverReadsOverflowingLists(t *testing.T) {
	f := childFixture(t)
	graphqlFirst = 1
	t.Cleanup(func() { graphqlFirst = 100 })
	checkChildren(t, f)
	assert.False(t, f.requested("GET /repos/acme/pipelines/branches"), "active branches page through GraphQL, which gives their dates")

	result := discover(t, f, map[string]any{"repositories": []string{"pipelines", "website"}, "branches": "all"})
	assert.ElementsMatch(t, []string{"acme/pipelines:feat/backfill", "acme/pipelines:main", "acme/website:main"}, namesOf(result, branchType))
	assert.True(t, f.requested("GET /repos/acme/pipelines/branches"), "two branches overflow a page of one")
	assert.False(t, f.requested("GET /repos/acme/website/branches"), "one branch fits")
}

func TestDiscoverFallsBackToRESTWhenGraphQLFails(t *testing.T) {
	f := childFixture(t)
	f.graphqlError = true
	checkChildren(t, f)
	assert.True(t, f.requested("GET /repos/acme/pipelines/readme"))
}

func TestDiscoverFilters(t *testing.T) {
	f := orgFixture(t)

	result := discover(t, f, map[string]any{"include_private": false})
	assert.Equal(t, []string{"acme/website"}, assetNames(result), "private and internal both need include_private")

	result = discover(t, f, map[string]any{"include_archived": true, "topics": []string{"data"}})
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/legacy", "acme/internal-tools"}, assetNames(result))

	result = discover(t, f, map[string]any{"repositories": []string{"website", "missing"}})
	assert.Equal(t, []string{"acme/website"}, assetNames(result), "a missing configured repository is skipped")

	result = discover(t, f, map[string]any{"filter": map[string]any{"exclude": []string{"^acme/web"}}})
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/internal-tools"}, assetNames(result))

	result = discover(t, f, map[string]any{"include_readme": false, "include_codeowners": false})
	assert.Empty(t, result.Documentation)
	assert.False(t, f.requested("GET /repos/acme/pipelines/contents"), "CODEOWNERS can be left out")
}

func TestOwnersAreReadUnlessSwitchedOffWithNoCallMore(t *testing.T) {
	read := func(extra map[string]any) (owners any, calls int) {
		f := orgFixture(t)
		for _, a := range discover(t, f, extra).Assets {
			if *a.Name == "acme/pipelines" {
				owners = a.Metadata["owners"]
			}
		}
		return owners, len(f.requests)
	}
	on, calls := read(nil)
	assert.Equal(t, []string{"@acme/data", "@alice"}, on)
	off, without := read(map[string]any{"include_codeowners": false})
	assert.Nil(t, off)
	assert.Equal(t, without, calls)
}

func TestDiscoverFollowsPagesOnTheAPIHostOnly(t *testing.T) {
	f := orgFixture(t)
	f.pageSize = 1
	result := discover(t, f, nil)
	assert.Len(t, assetNames(result), 3)

	f.foreignNext = true
	result = discover(t, f, nil)
	assert.Len(t, assetNames(result), 1, "a next link to another host is not followed")
}

func TestDiscoverUser(t *testing.T) {
	f := newFake(t)
	f.owner, f.ownerType, f.login = "alice", "User", "alice"
	f.addRepo("dotfiles", map[string]any{"private": true, "visibility": "private"}, nil)
	f.addRepo("blog", nil, nil)

	result := discover(t, f, nil)
	assert.ElementsMatch(t, []string{"alice/dotfiles", "alice/blog"}, assetNames(result))
	assert.True(t, f.requested("GET /user/repos"), "the token's own user lists private repositories")

	// An installation token has no user, so only public repositories show.
	f.login = ""
	result = discover(t, f, nil)
	assert.Equal(t, []string{"alice/blog"}, assetNames(result))
}

func TestTokenFromEnvironment(t *testing.T) {
	f := orgFixture(t)
	t.Setenv(tokenEnv, testToken)
	raw := f.config(nil)
	delete(raw, "token")
	result, err := (&Source{}).Discover(context.Background(), raw)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)

	t.Setenv(tokenEnv, "")
	_, err = (&Source{}).Discover(context.Background(), raw)
	require.ErrorContains(t, err, "no GitHub token")
}

// A Connect to GitHub connection only works in a Marmot that exchanges it
// for a token. Left in place it means this Marmot could not, so the plugin
// refuses before calling GitHub, never sends the connection anywhere and
// does not fall back to $GITHUB_TOKEN.
func TestConnectionWithoutToken(t *testing.T) {
	const grant = "mgg1.cGF5bG9hZA.bWFj"
	f := orgFixture(t)
	t.Setenv(tokenEnv, "ghp_from_environment")
	raw := f.config(map[string]any{"connection": grant})
	delete(raw, "token")

	// Saving the pipeline still validates: the exchange happens at run time.
	_, err := (&Source{}).Validate(raw)
	require.NoError(t, err)

	_, err = (&Source{}).Discover(context.Background(), raw)
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Contains(t, err.Error(), "cannot use")
	assert.NotContains(t, err.Error(), grant)

	_, err = (&Source{}).ExecuteTool(context.Background(), raw, request("list_repositories", nil))
	require.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Source{}).PlanTool(context.Background(), raw, request("open_pull_request", nil))
	require.ErrorIs(t, err, errConnectionNotExchanged)

	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Empty(t, f.requests, "nothing reaches GitHub")
}

// The token Marmot set from the connection is the one used.
func TestConnectionWithExchangedToken(t *testing.T) {
	f := orgFixture(t)
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"connection": "mgg1.cGF5bG9hZA.bWFj"}))
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
}

func TestTokenNeverInErrors(t *testing.T) {
	f := orgFixture(t)
	raw := f.config(map[string]any{"token": "ghp_wrong-secret-value"})
	_, err := (&Source{}).Discover(context.Background(), raw)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401 Bad credentials")
	assert.NotContains(t, err.Error(), "ghp_wrong-secret-value")
}

func TestConfigValidation(t *testing.T) {
	valid := pluginsdk.RawConfig{"owner": "acme"}
	_, err := (&Source{}).Validate(valid)
	require.NoError(t, err)

	cases := map[string]pluginsdk.RawConfig{
		"no owner":                 {},
		"bad owner":                {"owner": "acme/evil"},
		"plain http":               {"owner": "acme", "base_url": "http://github.example.com/api/v3"},
		"not https":                {"owner": "acme", "base_url": "ftp://github.example.com"},
		"credentials in base_url":  {"owner": "acme", "base_url": "https://user:pw@github.example.com/api/v3"},
		"bad repository":           {"owner": "acme", "repositories": []string{"../x"}},
		"bad topic":                {"owner": "acme", "topics": []string{"Data Sets"}},
		"bad filter":               {"owner": "acme", "filter": map[string]any{"include": []string{"("}}},
		"write outside repos":      {"owner": "acme", "repositories": []string{"a"}, "tools": map[string]any{"repos": []string{"b"}}},
		"bad tool repo":            {"owner": "acme", "tools": map[string]any{"repos": []string{".."}}},
		"prefix without slash":     {"owner": "acme", "tools": map[string]any{"branch_prefix": "marmot"}},
		"prefix with traversal":    {"owner": "acme", "tools": map[string]any{"branch_prefix": "../"}},
		"too many files":           {"owner": "acme", "tools": map[string]any{"max_files": 11}},
		"too many edits":           {"owner": "acme", "tools": map[string]any{"max_edits": 11}},
		"negative edit limit":      {"owner": "acme", "tools": map[string]any{"max_edits": -1}},
		"file size above ceiling":  {"owner": "acme", "tools": map[string]any{"max_file_bytes": 2 << 20}},
		"negative file size limit": {"owner": "acme", "tools": map[string]any{"max_file_bytes": -1}},
		"unknown branches mode":    {"owner": "acme", "branches": "recent"},
		"negative branch age":      {"owner": "acme", "branch_max_age_days": -1},
		"branch age too large":     {"owner": "acme", "branch_max_age_days": 100000},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(raw)
			require.Error(t, err)
		})
	}

	for _, ok := range []string{"https://github.example.com/api/v3", "http://127.0.0.1:8080", "http://localhost:9000/api/v3"} {
		_, err := (&Source{}).Validate(pluginsdk.RawConfig{"owner": "acme", "base_url": ok})
		require.NoError(t, err, ok)
	}
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "github", m.ID)
	require.Len(t, m.AssetSchemas, 4)
	for _, s := range m.AssetSchemas {
		assert.NotEmpty(t, s.Fields)
	}
	for _, f := range m.ConfigSpec {
		if f.Name == "token" {
			assert.True(t, f.Sensitive, "the token is never shown back")
		}
	}
	i := slices.IndexFunc(m.ConfigSpec, func(f pluginsdk.ConfigField) bool { return f.Name == "connection" })
	require.GreaterOrEqual(t, i, 0, "connection is in the spec, so Marmot encrypts and masks it")
	conn := m.ConfigSpec[i]
	assert.True(t, conn.Sensitive, "the connection is encrypted at rest and never shown back")
	assert.True(t, conn.Hidden, "Marmot sets the connection; nobody types it")
	assert.Equal(t, pluginsdk.FieldTypePassword, conn.Type)
}

func TestDefaultOwners(t *testing.T) {
	assert.Equal(t, []string{"@b"}, defaultOwners("* @a\n/src/ @x\n* @b # later wins\n"))
	assert.Nil(t, defaultOwners("/src/ @x\n"))
	assert.Equal(t, []string{"@team/x"}, defaultOwners("# c\n\n**   @team/x\n"))
}

// branchFixture is a repository whose branches are each active, or not,
// for one reason.
func branchFixture(t *testing.T) *fakeGitHub {
	f := newFake(t)
	// Pushed just now, so the repository is not skipped as quiet.
	f.addRepo("pipelines", map[string]any{"pushed_at": time.Now().UTC().Format(time.RFC3339)}, map[string]string{"README.md": "x"})
	for _, b := range []string{"feat/open", "fix/recent", "old/stale", "fork-name"} {
		f.commit("pipelines", b, map[string]string{b: "x"}, nil)
	}
	f.age("pipelines", "main", 400*24*time.Hour)
	f.age("pipelines", "feat/open", 90*24*time.Hour)
	f.age("pipelines", "old/stale", 90*24*time.Hour)
	f.age("pipelines", "fork-name", 90*24*time.Hour)
	r := f.repos["pipelines"]
	r.pulls[1] = &fakePR{number: 1, title: "Open", state: "open", head: "feat/open", base: "main", headRepo: "acme/pipelines", user: "alice", created: f.clock, updated: f.clock}
	// A fork's branch sharing a name with one here does not keep it.
	r.pulls[2] = &fakePR{number: 2, title: "Fork", state: "open", head: "fork-name", base: "main", headRepo: "mallory/pipelines", user: "mallory", created: f.clock, updated: f.clock}
	return f
}

func TestDiscoverActiveBranches(t *testing.T) {
	for _, path := range []string{"graphql", "rest"} {
		t.Run(path, func(t *testing.T) {
			f := branchFixture(t)
			f.noGraphQL = path == "rest"

			result := discover(t, f, nil)
			assert.ElementsMatch(t, []string{"acme/pipelines:main", "acme/pipelines:feat/open", "acme/pipelines:fix/recent"}, namesOf(result, branchType),
				"the default branch, an open pull request's head and a recent branch; never a stale one or a fork's name")

			result = discover(t, f, map[string]any{"include_pull_requests": false})
			assert.ElementsMatch(t, []string{"acme/pipelines:main", "acme/pipelines:feat/open", "acme/pipelines:fix/recent"}, namesOf(result, branchType),
				"pull request heads count without cataloguing pull requests")
			assert.Empty(t, namesOf(result, pullRequestType))

			result = discover(t, f, map[string]any{"branch_max_age_days": 120})
			assert.Len(t, namesOf(result, branchType), 5, "every branch is within 120 days but main, the default")

			result = discover(t, f, map[string]any{"branches": "all"})
			assert.Len(t, namesOf(result, branchType), 5)

			// A branch that goes stale is no longer reported, which is what
			// lets Marmot withdraw its asset after the run.
			f.age("pipelines", "fix/recent", 31*24*time.Hour)
			result = discover(t, f, nil)
			assert.NotContains(t, namesOf(result, branchType), "acme/pipelines:fix/recent")
		})
	}
}

// A repository with no push since the cutoff has no active branch beyond
// the default and pull request heads, so no commit dates are looked up.
func TestDiscoverActiveBranchesSkipsQuietRepositories(t *testing.T) {
	f := branchFixture(t)
	f.noGraphQL = true
	f.repos["pipelines"].meta["pushed_at"] = "2020-01-01T00:00:00Z"
	result := discover(t, f, nil)
	assert.ElementsMatch(t, []string{"acme/pipelines:main", "acme/pipelines:feat/open"}, namesOf(result, branchType))
	assert.False(t, f.requested("GET /repos/acme/pipelines/git/commits"))
}

// installationFixture is orgFixture with a GitHub App installed on some
// of its repositories, and the token the plugin gets from it.
func installationFixture(t *testing.T) *fakeGitHub {
	f := orgFixture(t)
	f.installed = []string{"pipelines", "internal-tools", "legacy"}
	return f
}

// handedOver is a connected pipeline's config as the plugin gets it: before every run Marmot swaps the connection for a fresh installation token, deletes the connection and names the App (internal/integrations/githubconnect/inject.go).
func handedOver(config map[string]any) map[string]any {
	config["token"] = testInstallationToken
	config["app_slug"] = "marmot-data"
	return config
}

// A connected pipeline catalogues the repositories the installation was
// granted, private ones included, and never the owner's other public ones.
func TestDiscoverConnectedListsTheInstallation(t *testing.T) {
	f := installationFixture(t)
	connected := handedOver(map[string]any{"include_private": false})

	result := discover(t, f, connected)
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/internal-tools"}, assetNames(result),
		"private and internal repositories in the installation need no include_private; archived still needs include_archived; website is not installed")
	assert.False(t, f.requested("GET /orgs/acme/repos"))
	assert.False(t, f.requested("GET /repos/acme/website"))

	f.pageSize = 1
	result = discover(t, f, connected)
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/internal-tools"}, assetNames(result), "every page of the installation is read")
	f.pageSize = 100

	connected["repositories"] = []string{"pipelines", "website"}
	result = discover(t, f, connected)
	assert.Equal(t, []string{"acme/pipelines"}, assetNames(result), "repositories narrows the installation, never widens it")

	delete(connected, "repositories")
	connected["include_archived"] = true
	connected["topics"] = []string{"data"}
	result = discover(t, f, connected)
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/legacy", "acme/internal-tools"}, assetNames(result))

	f.noInstallation = true
	_, err := (&Source{}).Discover(context.Background(), f.config(connected))
	require.ErrorContains(t, err, "GitHub App installation", "a connected token that cannot list its installation fails the run")
}

// A token with the installation prefix lists the installation too, but
// leaves private repositories to include_private, and falls back to the
// owner's listing if GitHub says it is not an installation's after all.
func TestDiscoverInstallationToken(t *testing.T) {
	f := installationFixture(t)
	opts := map[string]any{"token": testInstallationToken, "include_private": false}

	result := discover(t, f, opts)
	assert.Empty(t, assetNames(result), "only private, internal and archived repositories are installed")

	opts["include_private"] = true
	result = discover(t, f, opts)
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/internal-tools"}, assetNames(result))

	f.noInstallation = true
	result = discover(t, f, opts)
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/website", "acme/internal-tools"}, assetNames(result))
}

// A tool reaches only the installation's repositories, although the token
// can read any public repository.
func TestReadsStayInTheInstallation(t *testing.T) {
	f := installationFixture(t)
	connected := handedOver(map[string]any{"include_private": false})
	e := testEngine(t, f, connected)

	_, err := e.Execute(context.Background(), request(toolReadFile, map[string]any{"repo": "website", "path": "index.html"}))
	require.ErrorIs(t, err, ErrOutOfScope)

	_, err = e.Execute(context.Background(), request(toolReadFile, map[string]any{"repo": "pipelines", "path": "README.md"}))
	require.NoError(t, err, "a private repository in the installation is readable without include_private")
}

func TestConfigSpecForm(t *testing.T) {
	spec := Meta().ConfigSpec
	require.NoError(t, pluginsdk.ValidateConfigSpec(spec))
	field := func(name string) pluginsdk.ConfigField {
		i := slices.IndexFunc(spec, func(f pluginsdk.ConfigField) bool { return f.Name == name })
		require.GreaterOrEqual(t, i, 0, name)
		return spec[i]
	}
	tokenMode := &pluginsdk.ShowWhen{Field: "connection", Operator: pluginsdk.ShowWhenUnset}
	for _, name := range []string{"token", "topics", "include_archived"} {
		assert.Equal(t, tokenMode, field(name).ShowWhen, name)
	}
	// Connect to GitHub fills these in, so hiding them would drop its values.
	for _, name := range []string{"owner", "repositories", "include_private"} {
		assert.Nil(t, field(name).ShowWhen, name)
	}
	assert.Equal(t, &pluginsdk.ShowWhen{Field: "include_branches", Value: "true"}, field("branches").ShowWhen)
	assert.Equal(t, &pluginsdk.ShowWhen{Field: "branches", Value: "active"}, field("branch_max_age_days").ShowWhen)
	for _, name := range []string{"include_readme", "include_codeowners", "include_branches", "include_pull_requests", "include_issues"} {
		assert.Equal(t, "What to include", field(name).Group, name)
	}
	for _, name := range []string{"zone", "base_url", "tags", "filter", "external_links"} {
		assert.Equal(t, "Advanced", field(name).Group, name)
	}
	assert.False(t, field("tools").Hidden, "the pipeline form sets what tools may change")
	// A GitHub App's private key lives where the pipeline runs, so the App
	// fields are for runners and the CLI; in the form, Connect to GitHub is
	// how the App signs in.
	for _, name := range []string{"app_id", "app_private_key_file", "installation_id", "limit_permissions"} {
		assert.True(t, field(name).Hidden, name)
	}
	assert.Equal(t, "Owners from CODEOWNERS", field("include_codeowners").Label)
	configKey := regexp.MustCompile(`\b[a-z]+_[a-z_]+\b`)
	for _, f := range spec {
		if !f.Hidden {
			assert.NotRegexp(t, configKey, f.Description, "%s: people see labels, not config keys", f.Name)
		}
	}
}
