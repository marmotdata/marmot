package github

import (
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decidedFixture is childFixture with pull requests people decided: one
// of Marmot's merged and one closed, one from someone else's branch
// closed, and one from a fork whose branch carries Marmot's prefix.
func decidedFixture(t *testing.T) *fakeGitHub {
	f := childFixture(t)
	r := f.repos["pipelines"]
	at := func(minutes int) time.Time { return f.clock.Add(time.Duration(minutes) * time.Minute) }
	r.pulls[3] = &fakePR{number: 3, title: "Document columns", state: "closed", merged: true, head: "marmot/marmot-abcd1234-0123456789abcdef01234567",
		base: "main", headRepo: "acme/pipelines", user: "marmot-bot", created: at(1), updated: at(2)}
	r.pulls[4] = &fakePR{number: 4, title: "Rename a column", state: "closed", head: "marmot/rename-a-column-1a2b3c4d",
		base: "main", headRepo: "acme/pipelines", user: "marmot-bot", created: at(3), updated: at(4)}
	r.pulls[5] = &fakePR{number: 5, title: "Looks like Marmot", state: "closed", merged: true, head: "marmot/sneaky",
		base: "main", headRepo: "mallory/pipelines", user: "mallory", created: at(5), updated: at(6)}
	r.pulls[6] = &fakePR{number: 6, title: "Bot change", state: "closed", merged: true, head: "bot/tidy-1a2b3c4d",
		base: "main", headRepo: "acme/pipelines", user: "marmot-bot", created: at(7), updated: at(8)}
	return f
}

// Discovery catalogues the pull requests Marmot opened that people merged
// or closed, with their state, and still only open ones of anyone else's.
func TestDiscoverCataloguesMarmotsDecidedPullRequests(t *testing.T) {
	for _, path := range []string{"graphql", "rest"} {
		t.Run(path, func(t *testing.T) {
			f := decidedFixture(t)
			f.noGraphQL = path == "rest"
			result := discover(t, f, map[string]any{"repositories": []string{"pipelines"}})

			assert.ElementsMatch(t, []string{"acme/pipelines#1", "acme/pipelines#3", "acme/pipelines#4"}, namesOf(result, pullRequestType),
				"someone else's closed branch (#2), a fork's branch with the prefix (#5) and another prefix's (#6) are left out")

			open := findAsset(result, "acme/pipelines#1")
			require.NotNil(t, open)
			assert.Equal(t, "open", open.Metadata["state"])
			assert.NotContains(t, open.Metadata, "merged_at")
			assert.Equal(t, false, open.Metadata["opened_by_marmot"], "alice's own branch")

			merged := findAsset(result, "acme/pipelines#3")
			require.NotNil(t, merged)
			assert.Equal(t, "merged", merged.Metadata["state"])
			assert.Equal(t, "marmot/marmot-abcd1234-0123456789abcdef01234567", merged.Metadata["head_branch"])
			assert.Equal(t, "acme/pipelines", merged.Metadata["head_repository"])
			assert.Equal(t, true, merged.Metadata["opened_by_marmot"])
			assert.Equal(t, f.clock.Add(2*time.Minute).UTC().Format(time.RFC3339), merged.Metadata["merged_at"])
			assert.Equal(t, f.clock.Add(2*time.Minute).UTC().Format(time.RFC3339), merged.Metadata["closed_at"])
			assert.Equal(t, "https://github.com/acme/pipelines/pull/3", merged.Metadata["url"])

			closed := findAsset(result, "acme/pipelines#4")
			require.NotNil(t, closed)
			assert.Equal(t, "closed", closed.Metadata["state"])
			assert.NotContains(t, closed.Metadata, "merged_at")
			assert.Equal(t, f.clock.Add(4*time.Minute).UTC().Format(time.RFC3339), closed.Metadata["closed_at"])

			repo := findAsset(result, "acme/pipelines")
			assert.Contains(t, result.Lineage, pluginsdk.LineageEdge{Source: *repo.MRN, Target: *merged.MRN, Type: "CONTAINS"})

			if path == "graphql" {
				assert.False(t, f.requested("GET /repos/acme/pipelines/pulls"), "GraphQL answered both lists")
			}
		})
	}
}

// An open pull request from a fork's branch with Marmot's prefix is
// catalogued, as every open one is, but never as Marmot's.
func TestDiscoverOpenForkPullRequestIsNotMarmots(t *testing.T) {
	f := decidedFixture(t)
	f.repos["pipelines"].pulls[7] = &fakePR{number: 7, title: "Looks like Marmot", state: "open", head: "marmot/sneaky-0123456789abcdef01234567",
		base: "main", headRepo: "mallory/pipelines", user: "mallory", created: f.clock, updated: f.clock.Add(time.Hour)}
	for _, path := range []string{"graphql", "rest"} {
		f.noGraphQL = path == "rest"
		result := discover(t, f, map[string]any{"repositories": []string{"pipelines"}})
		pr := findAsset(result, "acme/pipelines#7")
		require.NotNil(t, pr, path)
		assert.Equal(t, false, pr.Metadata["opened_by_marmot"], path)
	}
}

// The branch prefix is the pipeline's: with bot/, Marmot's branches are
// those, and marmot/ ones are anyone's.
func TestDiscoverDecidedPullRequestsFollowTheBranchPrefix(t *testing.T) {
	f := decidedFixture(t)
	result := discover(t, f, map[string]any{"repositories": []string{"pipelines"}, "tools": map[string]any{"branch_prefix": "bot/"}})
	assert.ElementsMatch(t, []string{"acme/pipelines#1", "acme/pipelines#6"}, namesOf(result, pullRequestType))
}

// Only the most recently updated decided pull requests are read, in both
// paths, so a repository with years of them costs one bounded list.
func TestDiscoverDecidedPullRequestsAreBounded(t *testing.T) {
	for _, path := range []string{"graphql", "rest"} {
		t.Run(path, func(t *testing.T) {
			f := decidedFixture(t)
			f.noGraphQL = path == "rest"
			decidedFirst = 2 // #6 and #5, the two most recently updated
			t.Cleanup(func() { decidedFirst = 100 })
			result := discover(t, f, map[string]any{"repositories": []string{"pipelines"}, "tools": map[string]any{"branch_prefix": "bot/"}})
			assert.ElementsMatch(t, []string{"acme/pipelines#1", "acme/pipelines#6"}, namesOf(result, pullRequestType))

			result = discover(t, f, map[string]any{"repositories": []string{"pipelines"}})
			assert.ElementsMatch(t, []string{"acme/pipelines#1"}, namesOf(result, pullRequestType), "#3 and #4 are older than the two read")
		})
	}
}

// Turning pull requests off reads none, decided ones included.
func TestDiscoverDecidedPullRequestsNeedPullRequestsOn(t *testing.T) {
	f := decidedFixture(t)
	result := discover(t, f, map[string]any{"repositories": []string{"pipelines"}, "include_pull_requests": false})
	assert.Empty(t, namesOf(result, pullRequestType))
}
