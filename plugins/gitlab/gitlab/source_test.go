package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testToken = "glpat-test-token-never-logged"

// fakeGitLab serves the API discovery reads for one top-level group with
// a subgroup, a project in each and one archived project.
type fakeGitLab struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	requests []string
	// foreignNext makes list pages link to another host.
	foreignNext bool
	limited     int
}

func newFake(t *testing.T) *fakeGitLab {
	f := &fakeGitLab{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitLab) web(path string) string { return f.srv.URL + "/" + path }

func (f *fakeGitLab) groups() []map[string]any {
	return []map[string]any{
		{"id": 1, "name": "Acme", "path": "acme", "full_path": "acme", "description": "Acme Corp", "visibility": "private", "web_url": f.web("groups/acme")},
		{"id": 2, "name": "Data", "path": "data", "full_path": "acme/data", "parent_id": 1, "visibility": "private", "web_url": f.web("groups/acme/data")},
	}
}

func (f *fakeGitLab) projects() []map[string]any {
	p := func(id, ns int, nsPath, name string, extra map[string]any) map[string]any {
		m := map[string]any{
			"id": id, "name": name, "path_with_namespace": nsPath + "/" + name, "description": "About " + name,
			"default_branch": "main", "visibility": "private", "web_url": f.web(nsPath + "/" + name),
			"readme_url": f.web(nsPath + "/" + name + "/-/blob/main/docs/README.md"), "topics": []string{"etl", "etl"},
			"namespace": map[string]any{"id": ns, "kind": "group", "full_path": nsPath},
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	return []map[string]any{
		p(10, 1, "acme", "website", map[string]any{"readme_url": nil, "issues_enabled": false}),
		p(20, 2, "acme/data", "pipelines", nil),
		p(30, 2, "acme/data", "legacy", map[string]any{"archived": true}),
	}
}

func (f *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.URL.RequestURI())
	limited := f.limited > 0
	if limited {
		f.limited--
	}
	f.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
		return
	}
	if limited {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`Retry later`))
		return
	}
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	// paged serves one item per page, linking to the next.
	paged := func(items []map[string]any) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		if page < len(items) {
			q := r.URL.Query()
			q.Set("page", strconv.Itoa(page+1))
			host := "http://" + r.Host
			if f.foreignNext {
				host = "https://evil.example.com"
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, host, r.URL.Path, q.Encode()))
		}
		if page > len(items) {
			write([]any{})
			return
		}
		write(items[page-1 : page])
	}
	path := r.URL.EscapedPath()
	q := r.URL.Query()
	recent := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	old := time.Now().Add(-400 * 24 * time.Hour).UTC().Format(time.RFC3339)

	switch {
	case path == "/api/v4/groups":
		assert.Equal(f.t, "true", q.Get("top_level_only"))
		paged(f.groups()[:1])
	case path == "/api/v4/groups/acme" || path == "/api/v4/groups/acme%2Fdata":
		for _, g := range f.groups() {
			if "/api/v4/groups/"+strings.ReplaceAll(g["full_path"].(string), "/", "%2F") == path {
				write(g)
				return
			}
		}
	case path == "/api/v4/groups/1/descendant_groups":
		paged(f.groups()[1:])
	case path == "/api/v4/groups/1/projects" || path == "/api/v4/groups/2/projects":
		assert.Equal(f.t, "false", q.Get("with_shared"))
		var items []map[string]any
		for _, p := range f.projects() {
			ns := p["namespace"].(map[string]any)["id"].(int)
			if (path == "/api/v4/groups/2/projects" && ns != 2) || (q.Get("include_subgroups") != "true" && path == "/api/v4/groups/1/projects" && ns != 1) {
				continue
			}
			if q.Get("archived") == "false" && p["archived"] == true {
				continue
			}
			items = append(items, p)
		}
		paged(items)
	case path == "/api/v4/projects/acme%2Fdata%2Fpipelines":
		write(f.projects()[1])
	case path == "/api/v4/projects/20/repository/files/docs%2FREADME.md/raw":
		assert.Equal(f.t, "main", q.Get("ref"))
		_, _ = w.Write([]byte("# Pipelines\n\nNightly loads.\n"))
	case path == "/api/v4/projects/20/repository/files/CODEOWNERS/raw":
		_, _ = w.Write([]byte("# owners\n* @alice @acme/data\n/docs/ @writers\n[Docs]\n* @someone-else\n"))
	case strings.HasPrefix(path, "/api/v4/projects/") && strings.Contains(path, "/repository/files/"):
		http.NotFound(w, r)
	case path == "/api/v4/projects/20/repository/branches":
		paged([]map[string]any{
			{"name": "main", "default": true, "protected": true, "web_url": f.web("acme/data/pipelines/-/tree/main"), "commit": map[string]any{"id": "c1", "committed_date": old}},
			{"name": "feature/x", "commit": map[string]any{"id": "c2", "committed_date": recent}},
			{"name": "stale", "commit": map[string]any{"id": "c3", "committed_date": old}},
			{"name": "mr-head", "commit": map[string]any{"id": "c4", "committed_date": old}},
			{"name": "fork-head", "commit": map[string]any{"id": "c5", "committed_date": old}},
		})
	case path == "/api/v4/projects/20/merge_requests":
		assert.Equal(f.t, "opened", q.Get("state"))
		paged([]map[string]any{
			{"iid": 7, "title": "Add loads", "description": "Adds the nightly loads.", "state": "opened", "source_branch": "mr-head", "target_branch": "main",
				"source_project_id": 20, "author": map[string]any{"username": "alice"}, "assignees": []any{map[string]any{"username": "bob"}},
				"reviewers": []any{map[string]any{"username": "carol"}}, "labels": []string{"data"}, "web_url": f.web("acme/data/pipelines/-/merge_requests/7")},
			{"iid": 8, "title": "From a fork", "state": "opened", "source_branch": "fork-head", "target_branch": "main", "source_project_id": 99},
		})
	case path == "/api/v4/projects/20/issues":
		assert.Equal(f.t, "false", q.Get("confidential"))
		paged([]map[string]any{{"iid": 3, "confidential": false, "title": "Loads are slow", "description": "They take hours.", "state": "opened",
			"assignees": []any{map[string]any{"username": "dave"}}, "labels": []string{"perf"}, "milestone": map[string]any{"title": "Q1"},
			"web_url": f.web("acme/data/pipelines/-/issues/3")}})
	case strings.HasSuffix(path, "/issues"):
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
	case strings.HasSuffix(path, "/merge_requests") || strings.HasSuffix(path, "/repository/branches"):
		write([]any{})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitLab) discover(t *testing.T, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	raw := pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken}
	for k, v := range extra {
		raw[k] = v
	}
	s := &Source{}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	return result
}

func names(result *pluginsdk.DiscoveryResult, assetType string) []string {
	var out []string
	for _, a := range result.Assets {
		if a.Type == assetType {
			out = append(out, *a.Name)
		}
	}
	return out
}

func find(result *pluginsdk.DiscoveryResult, name string) *pluginsdk.Asset {
	for i, a := range result.Assets {
		if *a.Name == name {
			return &result.Assets[i]
		}
	}
	return nil
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -> "+e.Target)
	}
	return out
}

func TestDiscoverGroups(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"include_codeowners": true, "tags": []string{"gitlab"}})

	assert.ElementsMatch(t, []string{"acme", "acme/data"}, names(result, "Group"))
	assert.ElementsMatch(t, []string{"acme/website", "acme/data/pipelines"}, names(result, "Repository"), "archived projects are left out")
	assert.ElementsMatch(t, []string{"acme/data/pipelines:main", "acme/data/pipelines:feature/x", "acme/data/pipelines:mr-head"},
		names(result, "Branch"), "active: default, recent and open merge request heads from the project itself")
	assert.ElementsMatch(t, []string{"acme/data/pipelines!7", "acme/data/pipelines!8"}, names(result, "Merge Request"))
	assert.ElementsMatch(t, []string{"acme/data/pipelines#3"}, names(result, "Issue"), "a project with issues off is skipped quietly")

	p := find(result, "acme/data/pipelines")
	require.NotNil(t, p)
	assert.Equal(t, []string{"GitLab"}, p.Providers)
	assert.Contains(t, *p.MRN, "mrn://asset/repository/gitlab/")
	assert.Equal(t, "@alice", p.Metadata["owner"])
	assert.Equal(t, []string{"@alice", "@acme/data"}, p.Metadata["owners"], "the catch-all rule outside sections")
	assert.Equal(t, []string{"gitlab", "etl"}, p.Tags)
	assert.Equal(t, "About pipelines", *p.Description)
	assert.Equal(t, f.web("acme/data/pipelines"), p.ExternalLinks[0].URL)

	mr := find(result, "acme/data/pipelines!7")
	assert.Equal(t, "bob", mr.Metadata["owner"])
	assert.Equal(t, []string{"carol"}, mr.Metadata["reviewers"])
	assert.Equal(t, false, mr.Metadata["from_fork"])
	assert.Equal(t, true, find(result, "acme/data/pipelines!8").Metadata["from_fork"])
	is := find(result, "acme/data/pipelines#3")
	assert.Equal(t, "dave", is.Metadata["owner"])
	assert.Equal(t, "Q1", is.Metadata["milestone"])

	mrn := func(name string) string { return *find(result, name).MRN }
	e := edges(result)
	for _, want := range [][2]string{
		{"acme", "acme/data"},
		{"acme", "acme/website"},
		{"acme/data", "acme/data/pipelines"},
		{"acme/data/pipelines", "acme/data/pipelines:main"},
		{"acme/data/pipelines", "acme/data/pipelines!7"},
		{"acme/data/pipelines", "acme/data/pipelines#3"},
	} {
		assert.Contains(t, e, mrn(want[0])+" -> "+mrn(want[1]))
	}

	docs := map[string]string{}
	for _, d := range result.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, "# Pipelines\n\nNightly loads.\n", docs[mrn("acme/data/pipelines")])
	assert.Equal(t, "Adds the nightly loads.", docs[mrn("acme/data/pipelines!7")])
	assert.Equal(t, "They take hours.", docs[mrn("acme/data/pipelines#3")])
	assert.NotContains(t, docs, mrn("acme/website"), "no README")
}

func TestDiscoverAllBranchesAndArchived(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"branches": "all", "include_archived": true, "include_merge_requests": false, "include_issues": false})
	assert.Len(t, names(result, "Branch"), 5)
	assert.Contains(t, names(result, "Repository"), "acme/data/legacy")
	assert.Empty(t, names(result, "Merge Request"))
}

func TestDiscoverNamedGroupWithoutSubgroups(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"groups": []string{"acme"}, "include_subgroups": false, "include_branches": false})
	assert.ElementsMatch(t, []string{"acme"}, names(result, "Group"))
	assert.ElementsMatch(t, []string{"acme/website"}, names(result, "Repository"))
}

func TestDiscoverNamedProject(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"projects": []string{"acme/data/pipelines"}, "include_branches": false, "include_readme": false})
	assert.ElementsMatch(t, []string{"acme/data"}, names(result, "Group"), "the project's own group")
	assert.ElementsMatch(t, []string{"acme/data/pipelines"}, names(result, "Repository"))
	for _, r := range f.requests {
		assert.NotContains(t, r, "/api/v4/groups?", "no group listing for named projects")
	}
}

func TestForeignNextLinkIsNotFollowed(t *testing.T) {
	f := newFake(t)
	f.foreignNext = true
	result := f.discover(t, map[string]any{"include_branches": false, "include_merge_requests": false, "include_issues": false})
	assert.Len(t, names(result, "Repository"), 1, "only the first page; the token is never sent to another host")
}

func TestRateLimitIsRetried(t *testing.T) {
	f := newFake(t)
	f.limited = 1
	result := f.discover(t, map[string]any{"groups": []string{"acme"}, "include_subgroups": false, "include_branches": false, "include_merge_requests": false, "include_issues": false})
	assert.Len(t, names(result, "Repository"), 1)
}

func TestValidateAndCredentials(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"instance_url": "http://gitlab.example.com"})
	assert.ErrorContains(t, err, "must use https")
	_, err = s.Validate(pluginsdk.RawConfig{"groups": []string{"../admin"}})
	assert.ErrorContains(t, err, "not a GitLab group or project path")
	_, err = s.Validate(pluginsdk.RawConfig{"branches": "some"})
	assert.Error(t, err)

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_1"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)

	f := newFake(t)
	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": "glpat-wrong-secret"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestConnectedUsesInstanceURLFromMarmot(t *testing.T) {
	f := newFake(t)
	// Connected, Marmot sets token and instance_url; the plugin uses them
	// as it would a pasted token.
	result := f.discover(t, map[string]any{"connection": "conn_1", "groups": []string{"acme"}, "include_subgroups": false, "include_branches": false})
	assert.Len(t, names(result, "Repository"), 1)
}

func TestConfigSpec(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		fields[f.Name] = f
	}
	assert.True(t, fields["connection"].Hidden)
	for _, name := range []string{"token", "instance_url"} {
		require.NotNil(t, fields[name].ShowWhen, name)
		assert.Equal(t, pluginsdk.ShowWhenUnset, fields[name].ShowWhen.Operator)
	}
	assert.Equal(t, "What to include", fields["include_branches"].Group)
	assert.Equal(t, "branches", fields["branch_max_age_days"].ShowWhen.Field)
}

func TestDefaultOwners(t *testing.T) {
	assert.Equal(t, []string{"@b"}, defaultOwners("* @a\n/x @c\n* @b # later wins\n^[Optional]\n* @d\n"))
	assert.Nil(t, defaultOwners("/docs @a\n"))
}

func TestReadmePath(t *testing.T) {
	assert.Equal(t, "docs/READ ME.md", readmePath(&project{DefaultBranch: "main", ReadmeURL: "https://gitlab.com/a/b/-/blob/main/docs/READ%20ME.md"}))
	assert.Equal(t, "", readmePath(&project{DefaultBranch: "main"}))
}
