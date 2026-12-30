package intercom

import (
	"encoding/json"
	"net/http"
	"strconv"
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

// addArticles adds published articles that match "refund", of which the first ones are for a chosen audience.
func (f *fakeIntercom) addArticles(hidden, open int) {
	f.audience = map[string]any{"302": "restricted"}
	for i := range hidden + open {
		id := strconv.Itoa(4000 + i)
		f.articles[id] = map[string]any{"id": id, "type": "article", "title": "Refund case", "body": "", "state": "published"}
		if i < hidden {
			f.audience[id] = "restricted"
		}
	}
}

func TestSearchReadsOnToItsLimit(t *testing.T) {
	for name, c := range map[string]struct {
		hidden, open, want int
		early              bool
	}{
		"nothing":                 {0, 0, 0, false},
		"a few":                   {3, 8, 8, false},
		"past the first page":     {60, 12, 10, false},
		"fewer than the limit":    {60, 4, 4, false},
		"beyond the last page":    {250, 12, 0, true},
		"all hidden, and no more": {200, 0, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.addArticles(c.hidden, c.open)
			res, err := execute(t, f.source(), baseConfig(), toolSearchArticles, map[string]any{"query": "refund", "limit": 10}, "")
			require.NoError(t, err)
			assert.Equal(t, c.want, strings.Count(string(res.Output), "Refund case"))
			if !c.early {
				assert.Empty(t, res.Warnings)
				return
			}
			require.Len(t, res.Warnings, 1)
			assert.Contains(t, res.Warnings[0], "stopped early")
		})
	}
	f := newFake(t)
	res, err := execute(t, f.source(), baseConfig(), toolSearchArticles, map[string]any{"query": "nothing has these words"}, "")
	require.NoError(t, err, "Intercom sends an empty list where the matches would be")
	assert.JSONEq(t, `{"query": "nothing has these words", "articles": []}`, string(res.Output))
}

func TestOnlyTheTextsOfArticlesForEveryoneAreOpen(t *testing.T) {
	run := func(audience, extra map[string]any) (map[string]bool, map[string]bool) {
		f := newFake(t)
		f.audience = audience
		config := baseConfig()
		config["include_drafts"] = true
		for k, v := range extra {
			config[k] = v
		}
		res, err := f.source().Discover(t.Context(), config)
		require.NoError(t, err)
		open, closed := map[string]bool{}, map[string]bool{}
		for _, s := range res.Statistics {
			assert.Equal(t, "marmot.text.open", s.MetricName)
			open[s.AssetMRN[strings.LastIndex(s.AssetMRN, ".")+1:]] = true
		}
		for _, a := range res.Assets {
			if a.Metadata["text_closed_reason"] != nil {
				closed[a.Metadata["article_id"].(string)] = true
			}
		}
		return open, closed
	}
	is := func(ids ...string) map[string]bool {
		out := map[string]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
	open, closed := run(nil, nil)
	assert.Empty(t, open)
	assert.Equal(t, is("201", "202", "203", "204"), closed)
	open, closed = run(map[string]any{"201": "everyone", "202": "all_leads", "203": "everyone", "204": "everyone"}, nil)
	assert.Equal(t, is("201", "202", "204"), open)
	assert.Equal(t, is("203"), closed, "a draft is open to nobody but teammates")
	open, _ = run(map[string]any{"201": "some_new_audience"}, nil)
	assert.Empty(t, open, "an audience nobody here knows opens nothing")
	open, closed = run(map[string]any{"201": "restricted"}, nil)
	assert.Empty(t, open)
	assert.Equal(t, is("202", "203", "204"), closed, "the one for a chosen audience is left out")
	open, closed = run(map[string]any{"201": "restricted"}, map[string]any{"include_limited": true})
	assert.Equal(t, is("201", "202", "203", "204"), open)
	assert.Empty(t, closed)
}

func TestTheSmallestPlanWithTheRestTurnedOff(t *testing.T) {
	f := newFake(t)
	config := baseConfig()
	for _, part := range []string{"help_centers", "content", "owners", "tags", "conversation_attributes", "ticket_types"} {
		config["include_"+part] = false
	}
	for _, path := range []string{"/articles", "/help_center/help_centers", "/help_center/collections", "/admins", "/tags", "/data_attributes", "/ticket_types"} {
		f.fail[path] = http.StatusForbidden
	}
	res, err := f.source().Discover(t.Context(), config)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Assets)
	for _, a := range res.Assets {
		assert.Equal(t, teamType, a.Type)
	}
}
