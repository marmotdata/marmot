package freshdesk

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// folder serves one solution folder.
func (f *fakeFreshdesk) folder(id int, visibility, parent any) {
	f.override(route{Method: http.MethodGet, Path: "/api/v2/solutions/folders/" + map[int]string{21: "21", 22: "22", 23: "23"}[id], Body: obj{"id": id, "name": "Folder", "visibility": visibility, "parent_folder_id": parent}})
}

// Article 33 is in folder 22, which is in folder 21.
func TestToolsAnswerForAnArticleOnlySomeMaySeeAsForNone(t *testing.T) {
	for name, hide := range map[string]func(*fakeFreshdesk){
		"companies":      func(f *fakeFreshdesk) { f.folder(22, 4, 21) },
		"bots":           func(f *fakeFreshdesk) { f.folder(22, 5, 21) },
		"not known here": func(f *fakeFreshdesk) { f.folder(22, 9, 21) },
		"not sent":       func(f *fakeFreshdesk) { f.folder(22, nil, 21) },
		"the one above":  func(f *fakeFreshdesk) { f.folder(21, 6, nil) },
		"no folder": func(f *fakeFreshdesk) {
			f.override(route{Method: http.MethodGet, Path: "/api/v2/solutions/folders/22", Status: 404, Body: obj{}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.folder(21, 1, nil)
			f.folder(22, 2, 21)
			f.folder(23, 3, nil)
			hide(f)
			f.article(nil)
			f.override(route{Method: http.MethodGet, Path: "/api/v2/solutions/articles/999", Status: 404, Body: obj{}})
			f.override(route{Method: http.MethodGet, Path: "/api/v2/search/solutions", Body: []obj{
				articleBody(nil), articleBody(obj{"id": 36, "folder_id": 23, "title": "Restart the feed"}),
			}})
			res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "password", "limit": int64(1)}))
			require.NoError(t, err)
			assert.NotContains(t, string(res.Output), "Reset your password")
			assert.Contains(t, string(res.Output), "Restart the feed", "the place of the hidden article is filled")

			update := func(id string) error {
				_, err := f.source().PlanTool(t.Context(), toolConfig(f, map[string]any{"folders": []string{"23"}}), request(toolUpdateArticle, map[string]any{"article_id": id, "body": "<p>x</p>"}))
				return err
			}
			hidden, absent := update("33"), update("999")
			require.Error(t, hidden)
			assert.Equal(t, codes.NotFound, codeOf(hidden))
			assert.Equal(t, strings.ReplaceAll(absent.Error(), "999", "33"), hidden.Error())
			assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")

			res, err = f.source().ExecuteTool(t.Context(), toolConfig(f, nil), request(toolSearchArticles, map[string]any{"query": "password"}))
			require.NoError(t, err)
			assert.Contains(t, string(res.Output), "Reset your password", "tools.folders names its folder")
		})
	}
}

func TestSearchLeavesOutAFolderItMayNotRead(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/solutions/folders/22", Status: 403, Body: obj{}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/search/solutions", Body: []obj{articleBody(nil)}})
	res, err := f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "password"}))
	require.NoError(t, err)
	assert.NotContains(t, string(res.Output), "Reset")
	require.Len(t, res.Warnings, 1, "the answer says that something may be missing, and why")
	assert.Contains(t, res.Warnings[0], "may see the solution folders")

	f.override(route{Method: http.MethodGet, Path: "/api/v2/solutions/folders/22", Status: 500, Body: obj{}})
	_, err = f.source().ExecuteTool(t.Context(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "password"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "Reset")
}
