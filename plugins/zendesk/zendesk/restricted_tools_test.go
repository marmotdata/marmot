package zendesk

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// limited are the answers in which Zendesk does not say that everyone may read an article.
var limited = map[string]func(a map[string]any){
	"one segment":      func(a map[string]any) { a["user_segment_id"] = 7 },
	"several segments": func(a map[string]any) { a["user_segment_ids"] = []int{7, 8} },
	"not sent":         func(a map[string]any) { delete(a, "user_segment_id") },
}

func helpCenterArticle(id, section int, title string, draft bool) map[string]any {
	return map[string]any{"id": id, "section_id": section, "title": title, "body": "<p>x</p>", "locale": "en-us", "source_locale": "en-us", "draft": draft, "user_segment_id": nil, "updated_at": "2026-12-20T09:50:00Z", "snippet": "x"}
}

// checkHidden asks the draft tools for article 4001 as the fake has it and for one that is not there, and wants the same answer.
func checkHidden(t *testing.T, f *fakeZendesk) {
	t.Helper()
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/4999", Status: http.StatusNotFound, Body: map[string]any{"error": "RecordNotFound"}})
	for tool, params := range map[string]map[string]any{toolArchiveDraft: {}, toolUpdateDraft: {"title": "t", "body": "b"}} {
		plan := func(id string) error {
			params["article_id"] = id
			_, err := f.source().PlanTool(t.Context(), toolConfig(f, nil), request(tool, params))
			return err
		}
		hidden, absent := plan("4001"), plan("4999")
		require.Error(t, hidden, tool)
		assert.Equal(t, codes.NotFound, codeOf(hidden), tool)
		assert.Equal(t, strings.ReplaceAll(absent.Error(), "4999", "4001"), hidden.Error(), tool)
	}
}

func TestArticleToolsAnswerForALimitedArticleAsForNone(t *testing.T) {
	for name, limit := range limited {
		for section, where := range map[int]string{21: "listed section", 22: "other section"} {
			t.Run(name+" "+where, func(t *testing.T) {
				f := newFake(t)
				a := helpCenterArticle(4001, section, "Layoffs", true)
				limit(a)
				f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/4001", Body: map[string]any{"article": a}})
				f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/4001/translations/en-us", Body: map[string]any{"translation": map[string]any{"title": "Layoffs", "body": "b", "draft": true, "updated_at": "2026-12-20T09:50:00Z"}}})
				checkHidden(t, f)
			})
		}
	}
	t.Run("draft in another section", func(t *testing.T) {
		f := newFake(t)
		f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/4001", Body: map[string]any{"article": helpCenterArticle(4001, 22, "Layoffs", true)}})
		checkHidden(t, f)
	})
	t.Run("refused by Zendesk", func(t *testing.T) {
		f := newFake(t)
		f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/4001", Status: http.StatusForbidden, Body: map[string]any{"error": "Forbidden"}})
		checkHidden(t, f)
	})
}

func TestCreateDraftDoesNotTellOfALimitedArticle(t *testing.T) {
	for name, limit := range limited {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.section()
			a := helpCenterArticle(4001, 21, "Layoffs", false)
			limit(a)
			f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/sections/21/articles", Query: firstPage, Body: listPage("articles", "", a)})
			_, err := f.source().PlanTool(t.Context(), toolConfig(f, nil), request(toolCreateDraft, map[string]any{"section_id": "21", "title": "Layoffs", "body": "b"}))
			assert.NoError(t, err)
		})
	}
}

func TestSearchLeavesOutLimitedArticles(t *testing.T) {
	for name, limit := range limited {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			hidden := helpCenterArticle(1, 21, "Layoffs", false)
			limit(hidden)
			path := "/api/v2/help_center/articles/search"
			first := []any{helpCenterArticle(2, 21, "First", false)}
			for len(first) < searchPage {
				first = append(first, hidden)
			}
			f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/1", Body: map[string]any{"article": hidden}})
			f.override(route{Method: http.MethodGet, Path: path, Query: map[string]string{"per_page": "100", "page": ""}, Body: map[string]any{"results": first}})
			f.override(route{Method: http.MethodGet, Path: path, Query: map[string]string{"per_page": "100", "page": "2"}, Body: map[string]any{"results": []any{helpCenterArticle(3, 21, "Unfinished", true), helpCenterArticle(4, 21, "Second", false)}}})
			res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "x", "limit": 2}))
			require.NoError(t, err)
			assert.NotContains(t, string(res.Output), "Layoffs")
			assert.NotContains(t, string(res.Output), "Unfinished")
			assert.Contains(t, string(res.Output), "First")
			assert.Contains(t, string(res.Output), "Second", "the places of the hidden articles are filled")
		})
	}
}

func TestATicketZendeskRefusesIsAnsweredForAsForNone(t *testing.T) {
	f := newFake(t)
	note := func(status int) error {
		f.override(route{Method: http.MethodGet, Path: "/api/v2/tickets/77", Status: status, Body: map[string]any{"error": "Forbidden"}})
		_, err := f.source().PlanTool(t.Context(), toolConfig(f, nil), request(toolAddNote, map[string]any{"ticket_id": "77", "note": "x"}))
		return err
	}
	refused, absent := note(http.StatusForbidden), note(http.StatusNotFound)
	assert.Equal(t, codes.NotFound, codeOf(refused))
	assert.ErrorContains(t, refused, "Marmot also leaves out what only some people may see")
	assert.Equal(t, absent.Error(), refused.Error())
}

func TestSearchLimitsAgreeWithHiddenHitsFirst(t *testing.T) {
	f := newFake(t)
	all := []any{}
	for i := range 5 {
		a := helpCenterArticle(100+i, 21, "Layoffs", false)
		a["user_segment_id"] = 7
		all = append(all, a)
	}
	all = append(all, helpCenterArticle(2, 21, "Open one", false))
	for _, size := range []int{1, 10, 100} {
		for page := 6; page >= 1; page-- {
			q := map[string]string{"per_page": strconv.Itoa(size), "page": strconv.Itoa(page)}
			if page == 1 {
				q["page"] = ""
			}
			from := min((page-1)*size, len(all))
			f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Query: q, Body: map[string]any{"results": all[from:min(from+size, len(all))]}})
		}
	}
	search := func(limit int) string {
		res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "x", "limit": limit}))
		require.NoError(t, err)
		return string(res.Output)
	}
	assert.Equal(t, search(10), search(1))
	assert.Contains(t, search(1), "Open one")
}

func TestSearchLooksUpArticlesSentWithoutTheirReaders(t *testing.T) {
	f := newFake(t)
	bare := func(id int, title string) map[string]any {
		a := helpCenterArticle(id, 21, title, false)
		delete(a, "user_segment_id")
		return a
	}
	limited := bare(2, "Layoffs")
	limited["user_segment_id"] = 7
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Body: map[string]any{"results": []any{bare(1, "Open one"), bare(2, "Layoffs"), bare(3, "Gone")}}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/1", Body: map[string]any{"article": helpCenterArticle(1, 21, "Open one", false)}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/2", Body: map[string]any{"article": limited}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/3", Status: http.StatusNotFound, Body: map[string]any{"error": "RecordNotFound"}})
	search := func() *pluginsdk.ToolResult {
		res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "x"}))
		require.NoError(t, err)
		return res
	}
	res := search()
	assert.Contains(t, string(res.Output), "Open one")
	assert.NotContains(t, string(res.Output), "Layoffs")
	assert.NotContains(t, string(res.Output), "Gone")
	assert.Empty(t, res.Warnings)
	assert.Len(t, f.calls(http.MethodGet, "/api/v2/help_center/articles/1"), 1)

	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/1", Body: map[string]any{"article": bare(1, "Open one")}})
	untold := search()
	assert.Contains(t, string(untold.Output), `"articles":[]`)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Body: map[string]any{"results": []any{}}})
	assert.Equal(t, search(), untold, "a match that cannot be checked is answered as no match")
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/1", Body: map[string]any{"article": bare(1, "Untold")}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/4", Body: map[string]any{"article": helpCenterArticle(4, 21, "Told", false)}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Body: map[string]any{"results": []any{bare(1, "Untold"), bare(4, "Told")}}})
	assert.Contains(t, string(search().Output), "Told", "the others are still looked up")
	assert.NotContains(t, string(search().Output), "Untold")

	many := []any{}
	for range maxLookups + 1 {
		many = append(many, bare(1, "Untold"))
	}
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Body: map[string]any{"results": many}})
	assert.Equal(t, []string{stoppedEarly}, search().Warnings)
}

func TestSearchSaysThatItStoppedEarly(t *testing.T) {
	f := newFake(t)
	full := []any{}
	for i := range searchPage {
		a := helpCenterArticle(100+i, 21, "Layoffs", false)
		a["user_segment_id"] = 7
		full = append(full, a)
	}
	f.override(route{Method: http.MethodGet, Path: "/api/v2/help_center/articles/search", Body: map[string]any{"results": full}})
	res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "x"}))
	require.NoError(t, err)
	assert.Equal(t, []string{stoppedEarly}, res.Warnings)
	assert.Len(t, f.calls(http.MethodGet, "/api/v2/help_center/articles/search"), maxSearchPages)
}
