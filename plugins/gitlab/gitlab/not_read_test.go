package gitlab

import (
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAKindThatFailsForNowIsNamedAsUnread(t *testing.T) {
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

	f.status(http.StatusBadGateway, func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/merge_requests") || strings.HasSuffix(r.URL.Path, "/branches")
	})
	result := f.discover(t, on)
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: parent, Type: mergeRequestType, Reason: "The merge requests of some projects could not be listed."})
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Under: parent, Type: branchType, Reason: "The branches of some projects could not be listed."})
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
	of := func(r *http.Request) bool { return r.URL.Path == "/api/v4/groups/acme/data" }
	f.status(http.StatusBadGateway, of)
	parts := f.discover(t, chosen).NotRead
	require.Len(t, parts, 1)
	assert.Equal(t, groupType, parts[0].Type)
	assert.Contains(t, parts[0].Under, "acme")
	f.status(http.StatusNotFound, of)
	assert.Empty(t, f.discover(t, chosen).NotRead, "a token of one project never sees the group")
}

// While the issues of one project were named as unread, Marmot kept those of a project gone out of sight. Of the two projects here one always has its issues.
func TestIssuesAProjectRefusesAreNotNamedAsUnread(t *testing.T) {
	issuesOf := func(id string) func(*http.Request) bool {
		return func(r *http.Request) bool { return r.URL.Path == "/api/v4/projects/"+id+"/issues" }
	}
	for code, unread := range map[int]int{http.StatusForbidden: 0, http.StatusNotFound: 0, http.StatusBadGateway: 1} {
		f := newFake(t)
		f.status(code, issuesOf("30"))
		result := f.discover(t, map[string]any{"include_archived": true})
		assert.NotEmpty(t, names(result, issueType))
		assert.Len(t, result.NotRead, unread, code)
	}
}

func TestAKindEveryProjectRefusesFailsTheRun(t *testing.T) {
	for _, kind := range []string{"issues", "merge_requests", "branches"} {
		f := newFake(t)
		f.status(http.StatusForbidden, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/"+kind) })
		_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken})
		require.Error(t, err, kind)
		assert.Contains(t, err.Error(), strings.ReplaceAll(kind, "_", " "))
	}
}

func TestWhatIsTurnedOffInAProjectIsNotAskedFor(t *testing.T) {
	f := newFake(t)
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.EscapedPath() == "/api/v4/projects/acme%2Fdata%2Fpipelines":
			_, _ = w.Write([]byte(`{"id":20,"path_with_namespace":"acme/data/pipelines","name":"pipelines","path":"pipelines","default_branch":"main","namespace":{"id":2,"kind":"group","full_path":"acme/data"},
				"issues_access_level":"disabled","merge_requests_access_level":"disabled","repository_access_level":"disabled"}`))
		case strings.HasSuffix(r.URL.Path, "/issues"), strings.HasSuffix(r.URL.Path, "/merge_requests"), strings.HasSuffix(r.URL.Path, "/branches"):
			t.Errorf("asked for %s", r.URL.Path)
		default:
			next.ServeHTTP(w, r)
		}
	})
	assert.NotEmpty(t, f.discover(t, map[string]any{"projects": []any{"acme/data/pipelines"}}).Assets)
}

// A guest may read neither branches nor merge requests of a private project, and one message says all there is to do.
func TestEveryRefusedKindIsInOneMessage(t *testing.T) {
	f := newFake(t)
	f.status(http.StatusForbidden, func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/merge_requests") || strings.HasSuffix(r.URL.Path, "/branches")
	})
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "branches and merge requests")
}

// Active branches are told by their merge requests, which are asked for even when they are not included.
func TestMergeRequestsThatOnlyTellActiveBranches(t *testing.T) {
	of := func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/merge_requests") }
	f := newFake(t)
	require.Contains(t, names(f.discover(t, nil), branchType), "acme/data/pipelines:mr-head")

	f.status(http.StatusForbidden, of)
	assert.NotEmpty(t, names(f.discover(t, map[string]any{"include_merge_requests": false}), branchType), "a refusal doesn't fail a run that leaves merge requests out")

	f.status(http.StatusBadGateway, of)
	var unread []string
	for _, n := range f.discover(t, nil).NotRead {
		unread = append(unread, n.Type)
	}
	assert.Contains(t, unread, branchType, "a branch that is active only through its merge request was not found")
}
