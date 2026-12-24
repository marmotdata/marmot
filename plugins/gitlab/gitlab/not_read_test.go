package gitlab

import (
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refuse makes the fake answer 403 to the calls that match, as it does for a login without the right.
func (f *fakeGitLab) refuse(match func(*http.Request) bool) {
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
	on := map[string]any{"include_merge_requests": true, "include_branches": true, "include_issues": true}
	whole := f.discover(t, on)
	assert.Empty(t, whole.NotRead)
	parent := ""
	for _, a := range whole.Assets {
		if a.Type == projectType && strings.HasSuffix(*a.MRN, "pipelines") {
			parent = *a.MRN
		}
	}
	require.NotEmpty(t, parent)

	f.refuse(func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/merge_requests") || strings.HasSuffix(r.URL.Path, "/branches")
	})
	result := f.discover(t, on)
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: parent, Type: mergeRequestType, Reason: "The merge requests of some projects could not be listed. The login may lack the right to list them."})
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: parent, Type: branchType, Reason: "The branches of some projects could not be listed. The login may lack the right to list them."})
	assert.Len(t, reasons(result.NotRead), 2, "one reason per kind, so one warning")
}

func reasons(parts []pluginsdk.NotRead) map[string]bool {
	out := map[string]bool{}
	for _, p := range parts {
		out[p.Reason] = true
	}
	return out
}

func TestAGroupThatCannotBeReadIsNamed(t *testing.T) {
	f := newFake(t)
	chosen := map[string]any{"projects": []any{"acme/data/pipelines"}}
	assert.Empty(t, f.discover(t, chosen).NotRead)
	f.refuse(func(r *http.Request) bool { return r.URL.Path == "/api/v4/groups/acme/data" })
	parts := f.discover(t, chosen).NotRead
	require.Len(t, parts, 1)
	assert.Equal(t, groupType, parts[0].Type)
	assert.Contains(t, parts[0].Under, "acme")
}
