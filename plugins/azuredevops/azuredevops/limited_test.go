package azuredevops

import (
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestWhichRepositoriesAreLimited(t *testing.T) {
	token := "repoV2/" + retailID + "/" + ordersID
	for name, tc := range map[string]struct {
		lists []any
		want  bool
	}{
		"nothing of its own":                    {nil, false},
		"more rights for some":                  {[]any{acl(token, true, ace(contributorsGroup, 4, 0))}, false},
		"writing denied to some":                {[]any{acl(token, true, ace(readersGroup, 0, 4))}, false},
		"reading denied to some":                {[]any{acl(token, true, ace(readersGroup, 0, 6))}, true},
		"nothing inherited, for one group":      {[]any{acl(token, false, ace(contributorsGroup, 2, 0))}, true},
		"nothing inherited, for the same ones":  {[]any{acl(token, false, ace(contributorsGroup, 6, 0), ace(readersGroup, 2, 0))}, false},
		"nothing inherited and nobody named":    {[]any{acl(token, false)}, true},
		"a branch of it with rights of its own": {[]any{acl(token+"/refs/heads/6d00610069006e00/", true, ace(readersGroup, 0, 6))}, false},
		"another repository":                    {[]any{onlySome(retailID, dbtID)}, false},
		"written in another way":                {[]any{acl("repoV2/"+retailID+"/AAAAAAAA-0000-4000-8000-000000000001/", true, ace(readersGroup, 0, 2))}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.limit(retailID, tc.lists...)
			res, err := f.source().Discover(t.Context(), baseConfig())
			require.NoError(t, err)
			_, there := assetsByMRN(res)[mOrders]
			assert.Equal(t, tc.want, !there)
			assert.Contains(t, assetsByMRN(res), mTemplates)
		})
	}
}

func TestLimitedRepositoriesAndWikisAreLeftOut(t *testing.T) {
	f := newFake(t)
	f.limit(retailID, onlySome(retailID, ordersID), onlySome(retailID, wikiRepoID))
	res, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), baseConfig())
	require.NoError(t, err)
	got := assetsByMRN(res)
	for _, m := range []string{mPR, mPage2, mPage3, mPage4} {
		assert.NotContains(t, got, m)
	}
	for _, m := range []string{mOrders, mWiki} {
		require.Contains(t, got, m)
		assert.True(t, got[m].AttachOnly)
		assert.Nil(t, got[m].Name)
		assert.Empty(t, got[m].Metadata)
	}
	assert.Contains(t, got, mDbt)
	for m, opened := range texts(t, res) {
		assert.NotContains(t, []string{mOrders, mPage2, mPage4}, m)
		assert.True(t, opened, m)
	}
	for _, e := range edges(res) {
		assert.NotContains(t, e, mOrders)
		assert.NotContains(t, e, mWiki)
	}
	ci := got[mOrdersCI]
	for _, k := range []string{"repository", "default_branch", "resource_repositories"} {
		assert.NotContains(t, ci.Metadata, k)
	}
	assert.False(t, f.called("GET "+ordersR+"/items"), "nothing in a limited repository is read")

	// A Marmot that does not know attach-only assets gets none.
	res, err = f.source().Discover(t.Context(), baseConfig())
	require.NoError(t, err)
	assert.NotContains(t, assetsByMRN(res), mOrders)
}

func TestIncludeLimitedAsksNothing(t *testing.T) {
	f := newFake(t)
	f.limit(retailID, onlySome(retailID, ordersID))
	cfg := baseConfig()
	cfg["include_limited"] = true
	res, err := f.source().Discover(t.Context(), cfg)
	require.NoError(t, err)
	assert.Contains(t, assetsByMRN(res), mOrders)
	assert.False(t, f.called(aclRoute))
}

// texts tells of each text whether it is marked as open. One that isn't says why.
func texts(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, d := range res.Documentation {
		out[d.MRN] = false
	}
	for _, s := range res.Statistics {
		if s.MetricName == "marmot.text.open" {
			require.Contains(t, out, s.AssetMRN)
			out[s.AssetMRN] = true
		}
	}
	got := assetsByMRN(res)
	for m, opened := range out {
		_, reason := got[m].Metadata["text_closed_reason"]
		assert.Equal(t, opened, !reason, m)
	}
	return out
}

func TestOnlyProjectsOpenToTheOrganizationHaveOpenTexts(t *testing.T) {
	for visibility, open := range map[string]bool{"private": false, "": false, "public": true, "organization": true} {
		f := newFake(t)
		project := f.routes["GET /"+testOrg+"/_apis/projects/"+retailID].(map[string]any)
		project["visibility"] = visibility
		f.routes["GET /"+testOrg+"/_apis/projects"] = list(project)
		res, err := f.source().Discover(t.Context(), baseConfig())
		require.NoError(t, err)
		text := texts(t, res)
		require.Contains(t, text, mOrders)
		require.Contains(t, text, mPage2)
		for m, opened := range text {
			assert.Equal(t, open, opened, "%s in a project that is %q", m, visibility)
		}
		assert.Equal(t, open, assetsByMRN(res)[mPR].Description != nil)
		_, stored := text[mPR]
		assert.Equal(t, !open, stored, "an open pull request's body is its description")
	}
}

func TestWhereItIsNotToldTheTextsStayClosed(t *testing.T) {
	retail := aclRoute + "?token=repoV2/" + retailID
	for name, set := range map[string]func(f *fake){
		"not signed in for it":           func(f *fake) { f.status[retail] = http.StatusUnauthorized },
		"refused":                        func(f *fake) { f.status[retail] = http.StatusForbidden },
		"without the project's own list": func(f *fake) { f.routes[retail] = list() },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			set(f)
			res, err := f.source().Discover(t.Context(), baseConfig())
			require.NoError(t, err)
			got, text := assetsByMRN(res), texts(t, res)
			for _, m := range []string{mOrders, mWiki, mTemplates} {
				assert.Contains(t, got, m)
			}
			require.Contains(t, text, mOrders)
			require.Contains(t, text, mPage2)
			assert.False(t, text[mOrders])
			assert.False(t, text[mPage2])
			assert.Contains(t, got[mOrders].Metadata["text_closed_reason"], "include_limited")

			cfg := baseConfig()
			cfg["include_limited"] = true
			res, err = f.source().Discover(t.Context(), cfg)
			require.NoError(t, err)
			for m, opened := range texts(t, res) {
				assert.True(t, opened, m)
			}
		})
	}

	f := newFake(t)
	f.status[retail] = http.StatusBadRequest
	_, err := f.source().Discover(t.Context(), baseConfig())
	require.Error(t, err, "a failed read is no answer")
}

func TestReadToolsDoNotOpenLimitedRepositories(t *testing.T) {
	f := newFake(t)
	f.limit(retailID, onlySome(retailID, ordersID))
	f.routes["GET "+ordersR+"/pullRequests/12/threads"] = list()
	reads := []pluginsdk.ToolRequest{
		{Tool: toolReadFile, Origin: origin, Params: map[string]any{"project": "Retail", "repo": "orders-service", "path": "README.md"}},
		{Tool: toolReadPullRequest, Origin: origin, Params: map[string]any{"project": "Retail", "repo": "orders-service", "number": int64(12)}},
	}
	plain := pluginsdk.RawConfig{"organization": testOrg, "token": testPAT}
	for _, req := range reads {
		_, err := f.source().ExecuteTool(t.Context(), plain, req)
		require.Equal(t, codes.NotFound, status.Code(err), "%v", err)
	}
	assert.False(t, f.called("GET "+ordersR+"/items"))
	assert.False(t, f.called("GET "+ordersR+"/pullrequests"))

	for name, cfg := range map[string]pluginsdk.RawConfig{
		"named in tools.repos": toolConfig(),
		"include_limited":      {"organization": testOrg, "token": testPAT, "include_limited": true},
	} {
		_, err := f.source().ExecuteTool(t.Context(), cfg, reads[0])
		require.NoError(t, err, name)
	}

	f.limit(retailID)
	_, err := f.source().ExecuteTool(t.Context(), plain, reads[0])
	require.NoError(t, err, "a repository everyone may read opens")
	f.status[aclRoute+"?token=repoV2/"+retailID] = http.StatusForbidden
	_, err = f.source().ExecuteTool(t.Context(), plain, reads[0])
	require.NoError(t, err, "an account that is not told goes on reading as it did")
}

func TestTriggersPassLimitedRepositoriesOver(t *testing.T) {
	f := newFake(t)
	f.limit(retailID, onlySome(retailID, ordersID))
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	params := map[string]any{"tag": "data", "projects": []string{"Retail"}, "kinds": []string{kindPullRequestItem}}
	w := newTestWatch(t, f, triggerTagged, params, now)
	assert.Empty(t, collect(t, w, now))
	w.limited = true
	assert.Len(t, collect(t, w, now), 1)
}
