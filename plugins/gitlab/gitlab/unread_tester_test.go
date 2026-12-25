package gitlab

import (
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (f *fakeGitLab) status(code int, match func(*http.Request) bool) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if match(r) {
			http.Error(w, `{"message":"no"}`, code)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// The token may not read issues any more, while merge requests and branches are still read.
func TestTester_IssuesRefusedEverywhereFailTheRun(t *testing.T) {
	on := map[string]any{"include_merge_requests": true, "include_branches": true, "include_issues": true}
	require.NotEmpty(t, names(newFake(t).discover(t, on), issueType))
	f := newFake(t)
	f.status(http.StatusForbidden, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/issues") })
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken, "include_issues": true})
	require.Error(t, err, "the issues are gone and nothing says so")
}

// A named project that answers an error is left out as if it were deleted.
func TestTester_ANamedProjectThatFailsIsNamed(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		f := newFake(t)
		on := map[string]any{"projects": []string{"acme/data/pipelines"}}
		require.NotEmpty(t, f.discover(t, on).Assets)
		f.status(code, func(r *http.Request) bool {
			return strings.HasSuffix(r.URL.EscapedPath(), "/projects/acme%2Fdata%2Fpipelines")
		})
		result := f.discover(t, on)
		assert.NotEmpty(t, result.NotRead, "%d: %d assets, no error, nothing named", code, len(result.Assets))
	}
}
