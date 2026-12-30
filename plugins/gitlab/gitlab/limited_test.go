package gitlab

import (
	"encoding/json"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// change rewrites the group or project with one of the given paths wherever GitLab's answers carry it.
func (f *fakeGitLab) change(paths map[string]map[string]any) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v4/groups") && path.Dir(r.URL.EscapedPath()) != "/api/v4/projects" {
			next.ServeHTTP(w, r)
			return
		}
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		var items []map[string]any
		var one map[string]any
		if json.Unmarshal(rec.body, &one) == nil {
			p, _ := one["path_with_namespace"].(string)
			maps.Copy(one, paths[p])
			_ = json.NewEncoder(w).Encode(one)
			return
		}
		if json.Unmarshal(rec.body, &items) != nil {
			_, _ = w.Write(rec.body)
			return
		}
		for _, it := range items {
			for _, key := range []string{"full_path", "path_with_namespace"} {
				if p, ok := it[key].(string); ok {
					maps.Copy(it, paths[p])
				}
			}
		}
		_ = json.NewEncoder(w).Encode(items)
	})
}

type recorder struct {
	http.ResponseWriter
	body []byte
}

func (r *recorder) Write(b []byte) (int, error) { r.body = append(r.body, b...); return len(b), nil }

var (
	forMembers = map[string]any{"visibility": "private"}
	forAll     = map[string]any{"visibility": "internal", "repository_access_level": "enabled", "merge_requests_access_level": "enabled", "issues_access_level": "enabled", "builds_access_level": "enabled"}
)

func having(levels map[string]any, key string, value any) map[string]any {
	out := maps.Clone(levels)
	if out[key] = value; value == nil {
		delete(out, key)
	}
	return out
}

// kinds counts what a run found by type, leaving out the types it found none of, and the READMEs.
func kinds(t *testing.T, f *fakeGitLab, extra pluginsdk.RawConfig) map[string]int {
	t.Helper()
	raw := pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken}
	maps.Copy(raw, extra)
	r, err := (&Source{}).Discover(t.Context(), raw)
	require.NoError(t, err)
	out := map[string]int{}
	for _, a := range r.Assets {
		out[a.Type]++
	}
	out["README"] = 0
	for _, d := range r.Documentation {
		if strings.HasPrefix(d.MRN, "mrn://asset/repository/") {
			out["README"]++
		}
	}
	return out
}

func TestWhatOnlySomeMaySeeIsLeftOut(t *testing.T) {
	const pipelines = "acme/data/pipelines"
	whole := kinds(t, newFake(t), nil)
	require.Equal(t, 2, whole[groupType])
	require.Equal(t, 2, whole[projectType])
	less := func(change map[string]int) map[string]int {
		out := maps.Clone(whole)
		for k, n := range change {
			if out[k] -= n; out[k] == 0 && k != "README" {
				delete(out, k)
			}
		}
		return out
	}
	inPipelines := kinds(t, newFake(t), pluginsdk.RawConfig{"projects": []string{pipelines}})
	content := map[string]int{issueType: inPipelines[issueType], mergeRequestType: inPipelines[mergeRequestType], branchType: inPipelines[branchType], "README": inPipelines["README"]}
	for k, n := range content {
		require.NotZero(t, n, k)
	}
	project := maps.Clone(content)
	project[projectType] = 1
	group := maps.Clone(project)
	group[groupType] = 1

	for name, tc := range map[string]struct {
		change map[string]map[string]any
		config pluginsdk.RawConfig
		want   map[string]int
	}{
		"all private, as on GitLab.com":       {nil, nil, whole},
		"all open":                            {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: forAll}, nil, whole},
		"a private project in an open group":  {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll}, nil, less(project)},
		"a private subgroup of an open group": {map[string]map[string]any{"acme": forAll, "acme/website": forAll}, nil, less(group)},
		"one that does not say what it is":    {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: {"visibility": nil}}, nil, less(project)},
		"included by the setting":             {map[string]map[string]any{"acme": forAll, "acme/website": forAll}, pluginsdk.RawConfig{"include_limited": true}, whole},
		"a private subgroup that is named":    {map[string]map[string]any{"acme": forAll, "acme/website": forAll}, pluginsdk.RawConfig{"groups": []string{"acme", "acme/Data"}}, whole},
		"issues for members": {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: having(forAll, "issues_access_level", "private")}, nil,
			less(map[string]int{issueType: content[issueType]})},
		"issues that do not say": {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: having(forAll, "issues_access_level", nil)}, nil,
			less(map[string]int{issueType: content[issueType]})},
		"merge requests for members": {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: having(forAll, "merge_requests_access_level", "private")}, pluginsdk.RawConfig{"branches": "all"},
			nil},
		"code for members": {map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: having(forAll, "repository_access_level", "private")}, nil,
			less(map[string]int{branchType: content[branchType], mergeRequestType: content[mergeRequestType], "README": content["README"]})},
		"code for members of a named project": {map[string]map[string]any{pipelines: having(forAll, "repository_access_level", "private")}, pluginsdk.RawConfig{"projects": []string{pipelines}}, inPipelines},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.change(tc.change)
			want := tc.want
			if want == nil {
				want = kinds(t, newFake(t), tc.config)
				want[mergeRequestType] -= content[mergeRequestType]
				if want[mergeRequestType] == 0 {
					delete(want, mergeRequestType)
				}
			}
			assert.Equal(t, want, kinds(t, f, tc.config))
		})
	}
}

func TestNamingWhatIsForMembersDoesNotOpenItsTexts(t *testing.T) {
	const pipelines = "acme/data/pipelines"
	named := pluginsdk.RawConfig{"projects": []string{pipelines}}
	for name, tc := range map[string]struct {
		levels map[string]any
		config pluginsdk.RawConfig
		// closed are the types of the assets whose texts stay closed.
		closed []string
	}{
		"open to everyone":       {forAll, nil, nil},
		"private":                {forMembers, named, []string{issueType, mergeRequestType, projectType}},
		"private in a group":     {forMembers, pluginsdk.RawConfig{"groups": []string{"acme/data"}}, []string{issueType, mergeRequestType, projectType}},
		"issues for members":     {having(forAll, "issues_access_level", "private"), named, []string{issueType}},
		"code for members":       {having(forAll, "repository_access_level", "private"), named, []string{mergeRequestType, projectType}},
		"private, and all taken": {forMembers, pluginsdk.RawConfig{"include_limited": true}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.change(map[string]map[string]any{pipelines: tc.levels})
			raw := pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken}
			maps.Copy(raw, tc.config)
			r, err := (&Source{}).Discover(t.Context(), raw)
			require.NoError(t, err)
			assets, open := map[string]pluginsdk.Asset{}, map[string]bool{}
			for _, a := range r.Assets {
				assets[*a.MRN] = a
			}
			for _, s := range r.Statistics {
				open[s.AssetMRN] = open[s.AssetMRN] || s.MetricName == openMark
			}
			seen := false
			for _, d := range r.Documentation {
				a := assets[d.MRN]
				if !strings.Contains(d.MRN, "pipelines") {
					continue
				}
				seen = true
				closed := slices.Contains(tc.closed, a.Type)
				assert.Equal(t, !closed, open[d.MRN], d.MRN)
				reason, _ := a.Metadata["text_closed_reason"].(string)
				assert.Equal(t, closed, strings.Contains(reason, "include_limited"), d.MRN)
			}
			assert.True(t, seen)
		})
	}
}

func TestWhatIsLeftOutIsNamedWhereNothingOfItsKindIsSent(t *testing.T) {
	const pipelines = "acme/data/pipelines"
	allOpen := map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, pipelines: forAll}
	with := func(path string, to map[string]any) map[string]map[string]any {
		out := maps.Clone(allOpen)
		out[path] = to
		return out
	}
	both := with(pipelines, forMembers)
	both["acme/website"] = forMembers
	for name, tc := range map[string]struct {
		change map[string]map[string]any
		want   []string
	}{
		"nothing left out":         {allOpen, nil},
		"one project of two":       {with(pipelines, forMembers), nil},
		"every project":            {both, []string{projectType, projectType}},
		"issues for members":       {with(pipelines, having(forAll, "issues_access_level", "private")), []string{issueType + " #3"}},
		"merge requests, not told": {with(pipelines, having(forAll, "merge_requests_access_level", nil)), []string{mergeRequestType + " !7", mergeRequestType + " !8"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.change(tc.change)
			raw := pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken, "include_branches": false}
			result, err := (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), raw)
			require.NoError(t, err)
			var named []string
			for _, a := range result.Assets {
				if !a.AttachOnly {
					continue
				}
				assert.Equal(t, pluginsdk.Asset{MRN: a.MRN, Type: a.Type, Providers: []string{provider}, AttachOnly: true}, a, "the name alone")
				line := a.Type
				for _, mark := range []string{"#", "!"} {
					if _, key, ok := strings.Cut(*a.MRN, mark); ok {
						line += " " + mark + strings.Trim(key, `"`)
					}
				}
				named = append(named, line)
			}
			assert.ElementsMatch(t, tc.want, named)

			result, err = (&Source{}).Discover(t.Context(), raw)
			require.NoError(t, err)
			for _, a := range result.Assets {
				assert.False(t, a.AttachOnly, "a Marmot that can't let go is sent no names")
			}
		})
	}
}

func TestReadsAnswerForALimitedProjectAsForNone(t *testing.T) {
	const path = "acme/data/pipelines"
	project := func(levels map[string]any) string {
		p := map[string]any{"id": 7, "path_with_namespace": path, "default_branch": "main", "namespace": map[string]any{"id": 2, "kind": "group", "full_path": "acme/data"}}
		maps.Copy(p, levels)
		raw, _ := json.Marshal(p)
		return string(raw)
	}
	read := func(s *stubGitLab, extra pluginsdk.RawConfig) map[string]error {
		raw := pluginsdk.RawConfig{"instance_url": s.srv.URL, "token": testToken}
		maps.Copy(raw, extra)
		out := map[string]error{}
		for tool, params := range map[string]map[string]any{toolGetPipeline: {"pipeline_id": int64(5)}, toolReadFile: {"path": "a.txt"}, toolListFiles: {"limit": int64(5)}, toolReadMR: {"iid": int64(3)}} {
			params["project"] = path
			_, out[tool] = (&Source{}).ExecuteTool(t.Context(), raw, pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: "task_run:t", Identity: "me"})
			require.Error(t, out[tool], "the stub holds nothing in the project")
		}
		return out
	}
	const inside = "/api/v4/projects/7/"
	asked := func(s *stubGitLab) (n int) {
		for _, c := range s.calls {
			if strings.Contains(c, inside) {
				n++
			}
		}
		return n
	}
	absent := newStub(t)
	absent.raw("GET /api/v4/projects/acme%2Fdata%2Fpipelines", 404, `{"message":"404 Project Not Found"}`)
	none := read(absent, nil)

	for name, tc := range map[string]struct {
		project map[string]any
		group   string
		config  pluginsdk.RawConfig
		// hidden lists the tools that answer as for a project that is not there.
		hidden []string
	}{
		"private in an open group":        {forMembers, `{"full_path":"acme","visibility":"public"}`, nil, []string{toolGetPipeline, toolReadFile, toolListFiles, toolReadMR}},
		"private in a private group":      {forMembers, `{"full_path":"acme","visibility":"private"}`, nil, nil},
		"private, named for changes":      {forMembers, "", pluginsdk.RawConfig{"tools": map[string]any{"projects": []string{path}}}, nil},
		"private, included":               {forMembers, "", pluginsdk.RawConfig{"include_limited": true}, nil},
		"open":                            {forAll, "", nil, nil},
		"open with members-only code":     {having(forAll, "repository_access_level", "private"), "", nil, []string{toolGetPipeline, toolReadFile, toolListFiles, toolReadMR}},
		"open with members-only requests": {having(forAll, "merge_requests_access_level", "private"), "", nil, []string{toolReadMR}},
		"open with members-only builds":   {having(forAll, "builds_access_level", "private"), "", nil, []string{toolGetPipeline}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStub(t)
			s.raw("GET /api/v4/projects/acme%2Fdata%2Fpipelines", 200, project(tc.project))
			if tc.group != "" {
				s.raw("GET /api/v4/groups/acme", 200, tc.group)
			}
			got := read(s, tc.config)
			for tool, err := range got {
				if slices.Contains(tc.hidden, tool) {
					assert.Equal(t, codes.NotFound, status.Code(err), tool)
					assert.Equal(t, none[tool].Error(), err.Error(), tool)
				} else {
					assert.NotEqual(t, none[tool].Error(), err.Error(), tool)
				}
			}
			if len(tc.hidden) == 4 {
				assert.Zero(t, asked(s), "nothing in the project is asked for")
			}
		})
	}
}
