package intercom

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestDiscoverLeavesOutArticlesForAChosenAudience(t *testing.T) {
	for audience, stays := range map[string]bool{
		"everyone": true, "all_users": true, "all_visitors": true, "all_leads": true, "all_visitors_and_leads": true,
		"restricted": false, "some_companies": false,
	} {
		t.Run(audience, func(t *testing.T) {
			f := newFake(t)
			f.audience = map[string]any{"202": audience}
			res, err := f.source().Discover(t.Context(), baseConfig())
			require.NoError(t, err)
			raw, err := json.Marshal(res)
			require.NoError(t, err)
			assert.Equal(t, stays, strings.Contains(string(raw), "Three plans."))
			_, there := assetsByMRN(res)[mrnOf("article", "202")]
			assert.Equal(t, stays, there)
			assert.Contains(t, assetsByMRN(res), mrnOf("article", "201"), "an article with no audience set stays")
		})
	}
}

func TestDiscoverPlacesAnArticleInEveryCollectionThatHoldsIt(t *testing.T) {
	f := newFake(t)
	// 102 is in 101, which is in 100: of these only 102 holds the first article. The second is in 100 and nowhere below it.
	f.parents = map[string][]int{"201": {100, 101, 102}, "202": {100}}
	res, err := f.source().Discover(t.Context(), baseConfig())
	require.NoError(t, err)
	assert.Equal(t, "102", assetsByMRN(res)[mrnOf("article", "201")].Metadata["collection_id"])
	held := func(article string) int {
		n := 0
		for _, e := range res.Lineage {
			if e.Target == mrnOf("article", article) && e.Type == "CONTAINS" {
				n++
			}
		}
		return n
	}
	assert.Equal(t, 1, held("201"))
	assert.Equal(t, 1, held("202"))

	assert.Equal(t, []flexID{"3", "4"}, innermost([]flexID{"1", "3", "2", "4", "3"}, map[flexID]collection{"2": {ID: "2", ParentID: "1"}, "3": {ID: "3", ParentID: "2"}}))
	loop := map[flexID]collection{"1": {ID: "1", ParentID: "2"}, "2": {ID: "2", ParentID: "1"}}
	assert.NotPanics(t, func() { innermost([]flexID{"1", "2"}, loop) })
}

func TestSearchLeavesOutArticlesForAChosenAudience(t *testing.T) {
	for _, audience := range []string{"restricted", "some_companies"} {
		f := newFake(t)
		f.audience = map[string]any{"302": audience}
		res, err := execute(t, f.source(), baseConfig(), toolSearchArticles, map[string]any{"query": "refund"}, "")
		require.NoError(t, err)
		assert.NotContains(t, string(res.Output), "302")
		assert.NotContains(t, string(res.Output), "Refund policy")
	}
	f := newFake(t)
	f.fail["/articles/search"] = http.StatusForbidden
	_, err := execute(t, f.source(), baseConfig(), toolSearchArticles, map[string]any{"query": "refund"}, "")
	assert.Equal(t, codes.NotFound, codeOf(err))
	assert.ErrorContains(t, err, "the connection may lack a permission")
}

func TestDraftToolsAnswerForAChosenAudienceAsForNone(t *testing.T) {
	const absent = "999"
	f := newFake(t)
	f.audience = map[string]any{"303": "restricted"}
	cfg := toolConfig(map[string]any{"collections": []string{"101"}})
	for tool, params := range map[string]map[string]any{toolDeleteDraft: {}, toolUpdateDraft: {"title": "x", "body": "<p>x</p>"}} {
		run := func(id string) error {
			params["article_id"] = id
			_, err := plan(t, f.source(), cfg, tool, params)
			return err
		}
		none, hidden := run(absent), run("303")
		assert.Equal(t, codes.NotFound, codeOf(hidden))
		assert.EqualError(t, hidden, strings.ReplaceAll(none.Error(), absent, "303"))
		assert.ErrorContains(t, hidden, "the connection may lack a permission")
		assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
	}
	f.audience = nil
	_, err := plan(t, f.source(), cfg, toolDeleteDraft, map[string]any{"article_id": "303"})
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "an article for everyone is still told to be outside the scope")
}

func TestSearchSaysThatThereAreMorePages(t *testing.T) {
	f := newFake(t)
	f.audience = map[string]any{"302": "restricted"}
	search := func(limit int) (string, []string) {
		res, err := execute(t, f.source(), baseConfig(), toolSearchArticles, map[string]any{"query": "refund", "limit": limit}, "")
		require.NoError(t, err)
		return string(res.Output), res.Warnings
	}
	_, warnings := search(10)
	assert.Empty(t, warnings)
	f.searchPages = 2
	_, warnings = search(10)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "stopped early")
}
