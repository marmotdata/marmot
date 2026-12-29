package zendesk

import (
	"net/http"
	"strings"
	"testing"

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
			f.override(route{Method: http.MethodGet, Path: path, Query: map[string]string{"per_page": "2", "page": ""}, Body: map[string]any{"results": []any{hidden, helpCenterArticle(2, 21, "First", false)}}})
			f.override(route{Method: http.MethodGet, Path: path, Query: map[string]string{"per_page": "2", "page": "2"}, Body: map[string]any{"results": []any{helpCenterArticle(3, 21, "Unfinished", true), helpCenterArticle(4, 21, "Second", false)}}})
			res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "x", "limit": 2}))
			require.NoError(t, err)
			assert.NotContains(t, string(res.Output), "Layoffs")
			assert.NotContains(t, string(res.Output), "Unfinished")
			assert.Contains(t, string(res.Output), "First")
			assert.Contains(t, string(res.Output), "Second", "the places of the hidden articles are filled")
		})
	}
}
