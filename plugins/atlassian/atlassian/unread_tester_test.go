package atlassian

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// answer makes the fake answer the calls that match with v.
func (f *fakeAtlassian) answer(match func(*http.Request) bool, v any) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if match(r) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// failsOrNames runs discovery and reports whether it failed or named something, which is what "Unread Parts" promises.
func (f *fakeAtlassian) failsOrNames(t *testing.T, extra map[string]any) (bool, int) {
	t.Helper()
	result, err := (&Source{gatewayURL: f.srv.URL}).Discover(t.Context(), f.tokenConfig(extra))
	if err != nil {
		return true, 0
	}
	return len(result.NotRead) > 0, len(result.Assets)
}

// A page of results that is empty but has a next link: Confluence filters what the login may not see after it cut the page.
func TestTester_AnEmptyPageWithANextLinkIsNotTheEnd(t *testing.T) {
	for name, path := range map[string]string{"pages": "/wiki/api/v2/spaces/s1/pages", "spaces": "/wiki/api/v2/spaces"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.answer(func(r *http.Request) bool { return r.URL.Path == path && r.URL.Query().Get("cursor") == "" },
				map[string]any{"results": []any{}, "_links": map[string]any{"next": path + "?cursor=c2"}})
			told, _ := f.failsOrNames(t, map[string]any{"include_jira": false})
			read := 0
			for _, r := range f.requests {
				if strings.HasPrefix(r, "GET "+path+"?") && strings.Contains(r, "cursor=c2") {
					read++
				}
			}
			assert.True(t, told || read > 0, "the listing stopped at an empty page and nobody was told")
		})
	}
}

func TestTester_AnEmptyJiraPageWithATokenIsNotTheEnd(t *testing.T) {
	f := newFake(t)
	f.answer(func(r *http.Request) bool {
		return r.URL.Path == "/rest/api/3/search/jql" && r.URL.Query().Get("nextPageToken") == "" && strings.Contains(r.URL.Query().Get("jql"), `"ENG"`)
	}, map[string]any{"issues": []any{}, "nextPageToken": "tok-2"})
	told, _ := f.failsOrNames(t, map[string]any{"include_confluence": false})
	read := false
	for _, r := range f.requests {
		read = read || strings.Contains(r, "nextPageToken=tok-2")
	}
	assert.True(t, told || read, "the listing stopped at an empty page and nobody was told")
}

// Jira and Confluence answer 200 with an empty list to a login that may view nothing. In core a run without any asset keeps everything, so none may be sent.
func TestTester_ALoginThatMayViewNothingSendsNothing(t *testing.T) {
	f := newFake(t)
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": []any{}})
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/spaces" }, map[string]any{"results": []any{}, "_links": map[string]any{}})
	told, assets := f.failsOrNames(t, nil)
	assert.True(t, told || assets == 0)
}

// A login that lost Jira and still reads Confluence, or the other way round, finds something, so core believes that every project is gone.
func TestTester_ALoginThatLostOneOfTheTwoProducts(t *testing.T) {
	for path, v := range map[string]any{"/rest/api/3/project/search": map[string]any{"isLast": true, "values": []any{}}, "/wiki/api/v2/spaces": map[string]any{"results": []any{}, "_links": map[string]any{}}} {
		f := newFake(t)
		f.answer(func(r *http.Request) bool { return r.URL.Path == path }, v)
		told, assets := f.failsOrNames(t, nil)
		assert.True(t, told, "%s is empty: %d assets of the other product, no error and nothing named", path, assets)
	}
}

// A page within max_pages_per_space whose child pages fall past it looks like one whose children were deleted.
func TestTester_APageWhoseChildrenFallPastTheLimitLooksEmpty(t *testing.T) {
	f := newFake(t)
	whole := f.discover(t, f.tokenConfig(map[string]any{"include_jira": false}))
	cut := f.discover(t, f.tokenConfig(map[string]any{"include_jira": false, "max_pages_per_space": 1}))
	holds := func(edges []string) (n int) {
		for _, e := range edges {
			if strings.Contains(e, "p-home -> ") {
				n++
			}
		}
		return n
	}
	assert.Positive(t, holds(edges(whole)), "the page holds another")
	assert.Zero(t, holds(edges(cut)), "cut short it holds none")
	assert.NotEmpty(t, cut.NotRead, "the page is sent empty, its child still exists, and nothing says so")
}
