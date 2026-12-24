package atlassian

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// refuse makes the fake answer 403 to the calls that match, as it does for a login without the right.
func (f *fakeAtlassian) refuse(match func(*http.Request) bool) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if match(r) {
			http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	f := newFake(t)
	whole := f.discover(t, f.tokenConfig(nil))
	assert.Empty(t, whole.NotRead)

	f.refuse(func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/pages") || strings.HasSuffix(r.URL.Path, "/search/jql")
	})
	result := f.discover(t, f.tokenConfig(nil))
	holders := map[string]string{}
	for _, a := range whole.Assets {
		holders[*a.MRN] = a.Type
	}
	kinds := map[string]bool{}
	for _, n := range result.NotRead {
		kinds[n.Type] = true
		assert.Contains(t, []string{"Space", "Project"}, holders[n.Under], "named under the space or project that holds them")
	}
	assert.Equal(t, map[string]bool{pageType: true, issueType: true}, kinds)
	assert.Contains(t, result.NotRead[0].Reason, "could not be listed")
}

func TestAConfiguredSpaceOrProjectNobodyShowsIsUnread(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, f.tokenConfig(map[string]any{"spaces": []string{"GONE"}, "projects": []string{"NOPE"}}))
	kinds := map[string]string{}
	for _, n := range result.NotRead {
		kinds[n.Type] = n.Under
	}
	assert.Contains(t, kinds[spaceType], ".gone")
	assert.Contains(t, kinds[projectType], ".nope")
}
