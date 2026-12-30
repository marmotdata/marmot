package gitlab

import (
	"crypto/sha1" //nolint:gosec // G505: git's own object id
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// repoFake is one project of a GitLab that keeps its repository and merge requests, written from GitLab's REST API reference (docs.gitlab.com/api: commits, repositories, branches, protected_branches, merge_requests and lint, master, read 2026-12-23). It is served under a sub-path, as a self-managed GitLab can be. Anything the pages do not describe is a 404 or 400.

type fakeFile struct{ text, mode string }

type fakeCommit struct {
	parents []string
	files   map[string]fakeFile
	message string
}

type fakeMR struct {
	IID             int            `json:"iid"`
	Title           string         `json:"title"`
	Description     string         `json:"description"`
	State           string         `json:"state"`
	SourceBranch    string         `json:"source_branch"`
	TargetBranch    string         `json:"target_branch"`
	SourceProjectID int            `json:"source_project_id"`
	TargetProjectID int            `json:"target_project_id"`
	SHA             string         `json:"sha"`
	MergeCommitSHA  *string        `json:"merge_commit_sha"`
	SquashCommitSHA *string        `json:"squash_commit_sha"`
	UpdatedAt       string         `json:"updated_at"`
	WebURL          string         `json:"web_url"`
	MergeStatus     string         `json:"detailed_merge_status"`
	DiffRefs        map[string]any `json:"diff_refs"`
	HeadPipeline    map[string]any `json:"head_pipeline"`
}

type repoFake struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	path      string
	forkedID  int
	commits   map[string]*fakeCommit
	order     int
	branches  map[string]string
	protected []string
	mrs       []*fakeMR
	ciConfig  string
	lint      map[string]any
	calls     []string
	// store changes what a commit keeps of the content it was sent.
	store func(path, content string) string
	// before runs ahead of a write, as someone else's change in between would.
	before   map[string]func()
	failOpen bool
	pageSize int
}

const fakeProject = "acme/ops/deploy"

func newRepoFake(t *testing.T) *repoFake {
	t.Helper()
	f := &repoFake{t: t, path: fakeProject, commits: map[string]*fakeCommit{}, branches: map[string]string{}, protected: []string{"main"}, before: map[string]func(){}, pageSize: 100,
		lint: map[string]any{"valid": true, "errors": []string{}, "merged_yaml": "---\nbuild:\n  script: make\n", "includes": []any{}}}
	f.branches["main"] = f.commit(nil, map[string]fakeFile{
		".gitlab-ci.yml":      {"build:\n  script: make\n", "100644"},
		"README.md":           {"# Deploy\n", "100644"},
		"k8s/api/deploy.yaml": {"kind: Deployment\nspec:\n  replicas: 2\n  image: api:1.4.1\n", "100644"},
		"k8s/web/deploy.yaml": {"kind: Deployment\nspec:\n  replicas: 1\n", "100644"},
		"run.sh":              {"#!/bin/sh\nexec app --env=prod\n", "100755"},
		"link.yaml":           {"k8s/api/deploy.yaml", "120000"},
		"linked":              {"k8s", "120000"},
		"module":              {"", "160000"},
		"logo.png":            {"\x89PNG\x00\x01", "100644"},
		"latin1.txt":          {"caf\xe9 one\n", "100644"},
	}, "Initial commit")
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func gitBlob(text string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(text), text)))) //nolint:gosec // G401: git's object id
}

func (f *repoFake) commit(parents []string, files map[string]fakeFile, message string) string {
	f.order++
	id := fmt.Sprintf("%x", sha1.Sum([]byte(strconv.Itoa(f.order)))) //nolint:gosec // G401: any id will do
	f.commits[id] = &fakeCommit{parents: parents, files: files, message: message}
	return id
}

// push commits on a branch as someone else would. An empty text removes the file.
func (f *repoFake) push(branch string, changes map[string]string) string {
	head := f.branches[branch]
	files := maps.Clone(f.commits[head].files)
	for p, text := range changes {
		if text == "" {
			delete(files, p)
			continue
		}
		mode := files[p].mode
		if mode == "" {
			mode = "100644"
		}
		files[p] = fakeFile{text, mode}
	}
	f.branches[branch] = f.commit([]string{head}, files, "Someone's change")
	return f.branches[branch]
}

func (f *repoFake) file(branch, p string) string { return f.commits[f.branches[branch]].files[p].text }

// merge merges a merge request the way the project's merge method does: "merge", "squash" (fast-forward) or "ff".
func (f *repoFake) merge(iid int, method string) {
	mr := f.mrs[iid-1]
	target, source := f.branches[mr.TargetBranch], f.branches[mr.SourceBranch]
	files := maps.Clone(f.commits[target].files)
	base := f.commits[mr.DiffRefs["base_sha"].(string)].files
	for p, file := range f.commits[source].files {
		if base[p] != file {
			files[p] = file
		}
	}
	for p := range base {
		if _, ok := f.commits[source].files[p]; !ok {
			delete(files, p)
		}
	}
	mr.State, mr.UpdatedAt = "merged", "2026-12-23T12:00:00.000Z"
	switch method {
	case "merge":
		id := f.commit([]string{target, source}, files, "Merge branch")
		mr.MergeCommitSHA, f.branches[mr.TargetBranch] = &id, id
	case "squash":
		id := f.commit([]string{target}, files, mr.Title)
		mr.SquashCommitSHA, f.branches[mr.TargetBranch] = &id, id
	case "ff":
		require.Equal(f.t, mr.DiffRefs["base_sha"], target)
		f.branches[mr.TargetBranch] = source
	}
}

func (f *repoFake) ancestors(id string) []string {
	seen := []string{id}
	for i := 0; i < len(seen); i++ {
		for _, p := range f.commits[seen[i]].parents {
			if !slices.Contains(seen, p) {
				seen = append(seen, p)
			}
		}
	}
	return seen
}

func (f *repoFake) resolve(ref string) string {
	if id, ok := f.branches[ref]; ok {
		return id
	}
	if _, ok := f.commits[ref]; ok {
		return ref
	}
	return ""
}

func (f *repoFake) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func (f *repoFake) config(tools map[string]any) pluginsdk.RawConfig {
	all := map[string]any{"projects": []any{fakeProject}}
	maps.Copy(all, tools)
	return pluginsdk.RawConfig{"instance_url": f.srv.URL + "/git/lab", "token": testToken, "tools": all}
}

func (f *repoFake) engine(t *testing.T, tools map[string]any) *engine {
	t.Helper()
	e, err := newEngine(f.config(tools), "task_run:42")
	require.NoError(t, err)
	return e
}

func (f *repoFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw := r.URL.EscapedPath()
	f.calls = append(f.calls, r.Method+" "+raw)
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(status int, message string) { answer(status, map[string]string{"message": message}) }
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		fail(401, "401 Unauthorized")
		return
	}
	rest, ok := strings.CutPrefix(raw, "/git/lab/api/v4/projects/")
	if !ok {
		fail(404, "404 Not Found")
		return
	}
	id, rest, _ := strings.Cut(rest, "/")
	if id != "7" && id != url.PathEscape(fakeProject) {
		fail(404, "404 Project Not Found")
		return
	}
	q := r.URL.Query()
	var body map[string]any
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		if err := json.Unmarshal(data, &body); err != nil {
			fail(400, "400 Bad request")
			return
		}
	}
	route := r.Method + " " + rest
	for prefix, hook := range f.before {
		if strings.HasPrefix(route, prefix) {
			delete(f.before, prefix)
			hook()
		}
	}
	name := func(prefix string) string {
		s, _ := url.PathUnescape(strings.TrimPrefix(rest, prefix))
		return s
	}
	paged := func(items []any) {
		per, _ := strconv.Atoi(q.Get("per_page"))
		per = min(max(per, 1), f.pageSize)
		page := max(1, func() int { n, _ := strconv.Atoi(q.Get("page")); return n }())
		start := min((page-1)*per, len(items))
		end := min(start+per, len(items))
		if end < len(items) {
			q.Set("page", strconv.Itoa(page+1))
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, f.srv.URL, raw, q.Encode()))
		}
		answer(200, append([]any{}, items[start:end]...))
	}
	commitJSON := func(id string) map[string]any {
		return map[string]any{"id": id, "short_id": id[:8], "parent_ids": append([]string{}, f.commits[id].parents...), "message": f.commits[id].message}
	}
	mrRoute := regexp.MustCompile(`^merge_requests/([0-9]+)(/[a-z]+)?$`).FindStringSubmatch(rest)

	switch {
	case route == "GET ":
		answer(200, map[string]any{"id": 7, "path_with_namespace": f.path, "default_branch": "main", "archived": false, "visibility": "internal", "repository_access_level": "enabled", "merge_requests_access_level": "enabled", "issues_access_level": "enabled", "builds_access_level": "enabled", "ci_config_path": f.ciConfig})
	case route == "GET repository/tree":
		commit := f.resolve(q.Get("ref"))
		if commit == "" {
			fail(404, "404 Tree Not Found")
			return
		}
		entries := treeOf(f.commits[commit].files, q.Get("path"), q.Get("recursive") == "true")
		if len(entries) == 0 {
			fail(404, "404 invalid revision or path Not Found")
			return
		}
		paged(entries)
	case strings.HasPrefix(route, "GET repository/blobs/"):
		for _, c := range f.commits {
			for _, file := range c.files {
				if gitBlob(file.text) == name("repository/blobs/") {
					content := file.text
					// Text that is not UTF-8 is converted before it is encoded.
					if content == "caf\xe9 one\n" {
						content = "café one\n"
					}
					answer(200, map[string]any{"size": len(file.text), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content)), "sha": gitBlob(file.text)})
					return
				}
			}
		}
		fail(404, "404 Blob Not Found")
	case strings.HasPrefix(route, "GET repository/branches/"):
		head, ok := f.branches[name("repository/branches/")]
		if !ok {
			fail(404, "404 Branch Not Found")
			return
		}
		answer(200, map[string]any{"name": name("repository/branches/"), "commit": commitJSON(head)})
	case strings.HasPrefix(route, "DELETE repository/branches/"):
		delete(f.branches, name("repository/branches/"))
		w.WriteHeader(204)
	case route == "GET protected_branches":
		var rules []any
		for _, p := range f.protected {
			rules = append(rules, map[string]any{"name": p})
		}
		paged(rules)
	case strings.HasPrefix(route, "GET repository/commits/"):
		commit := f.resolve(name("repository/commits/"))
		if commit == "" {
			fail(404, "404 Commit Not Found")
			return
		}
		answer(200, commitJSON(commit))
	case route == "POST repository/commits":
		f.postCommit(body, answer, fail, commitJSON)
	case route == "GET repository/merge_base":
		refs := q["refs[]"]
		a, b := f.ancestors(f.resolve(refs[0])), f.ancestors(f.resolve(refs[1]))
		for _, id := range a {
			if slices.Contains(b, id) {
				answer(200, commitJSON(id))
				return
			}
		}
		fail(404, "404 Merge Base Not Found")
	case route == "GET repository/compare":
		if q.Get("straight") != "true" {
			fail(400, "the fake compares directly only")
			return
		}
		from, to := f.commits[f.resolve(q.Get("from"))].files, f.commits[f.resolve(q.Get("to"))].files
		diffs := []any{}
		for p, file := range to {
			if from[p] != file {
				diffs = append(diffs, map[string]any{"old_path": p, "new_path": p})
			}
		}
		for p := range from {
			if _, ok := to[p]; !ok {
				diffs = append(diffs, map[string]any{"old_path": p, "new_path": p, "deleted_file": true})
			}
		}
		answer(200, map[string]any{"diffs": diffs, "compare_timeout": false})
	case route == "GET ci/lint":
		answer(200, f.lint)
	case route == "GET merge_requests":
		var out []any
		for _, mr := range slices.Backward(f.mrs) {
			if q.Get("source_branch") == "" || mr.SourceBranch == q.Get("source_branch") {
				out = append(out, mr)
			}
		}
		paged(out)
	case route == "POST merge_requests":
		if f.failOpen {
			fail(422, "nothing doing")
			return
		}
		f.postMR(body, answer, fail)
	case mrRoute != nil:
		iid, _ := strconv.Atoi(mrRoute[1])
		if iid > len(f.mrs) {
			fail(404, "404 Not found")
			return
		}
		mr := f.mrs[iid-1]
		switch r.Method + mrRoute[2] {
		case "GET":
			answer(200, mr)
		case "PUT":
			want := map[any]string{"close": "closed", "reopen": "opened"}[body["state_event"]]
			if mr.State != "merged" && want != "" {
				mr.State = want
			}
			answer(200, mr)
		case "GET/diffs":
			paged([]any{map[string]any{"old_path": "k8s/api/deploy.yaml", "new_path": "k8s/api/deploy.yaml", "diff": "@@ -1 +1 @@\n-replicas: 2\n+replicas: 3\n"}})
		case "GET/pipelines":
			paged([]any{map[string]any{"id": 77, "sha": mr.SHA, "ref": mr.SourceBranch, "status": "failed"}})
		default:
			fail(404, "404 Not Found")
		}
	default:
		fail(404, "404 Not Found")
	}
}

func treeOf(files map[string]fakeFile, dir string, recursive bool) []any {
	types := map[string]string{"160000": "commit"}
	entries := map[string]map[string]any{}
	for p, file := range files {
		rel := p
		if dir != "" {
			var ok bool
			if rel, ok = strings.CutPrefix(p, dir+"/"); !ok {
				continue
			}
		}
		parts := strings.Split(rel, "/")
		for i := range parts {
			if i > 0 && !recursive {
				break
			}
			full := path.Join(dir, strings.Join(parts[:i+1], "/"))
			if i < len(parts)-1 {
				entries[full] = map[string]any{"id": gitBlob(full), "name": parts[i], "type": "tree", "path": full, "mode": "040000"}
				continue
			}
			kind := types[file.mode]
			if kind == "" {
				kind = "blob"
			}
			entries[full] = map[string]any{"id": gitBlob(file.text), "name": parts[i], "type": kind, "path": full, "mode": file.mode}
		}
	}
	var out []any
	for _, k := range slices.Sorted(maps.Keys(entries)) {
		out = append(out, entries[k])
	}
	return out
}

func (f *repoFake) postCommit(body map[string]any, answer func(int, any), fail func(int, string), commitJSON func(string) map[string]any) {
	branch, _ := body["branch"].(string)
	start, _ := body["start_sha"].(string)
	head, exists := f.branches[branch]
	switch {
	case body["force"] == true:
		f.t.Errorf("a forced commit was asked for")
	case start != "" && exists:
		fail(400, "A branch called '"+branch+"' already exists. Switch to that branch in order to make changes")
		return
	case start == "" && !exists:
		fail(400, "You can only create or edit files when you are on a branch")
		return
	case start != "":
		head = start
	}
	files := maps.Clone(f.commits[head].files)
	actions, _ := body["actions"].([]any)
	for _, a := range actions {
		act := a.(map[string]any)
		p := act["file_path"].(string)
		content, _ := act["content"].(string)
		if act["encoding"] == "base64" {
			data, err := base64.StdEncoding.DecodeString(content)
			if err != nil {
				fail(400, "bad base64")
				return
			}
			content = string(data)
		}
		if f.store != nil {
			content = f.store(p, content)
		}
		old, had := files[p]
		mode := map[bool]string{true: "100755", false: "100644"}[act["execute_filemode"] == true]
		switch act["action"] {
		case "update":
			files[p] = fakeFile{content, old.mode}
		case "create":
			if had {
				fail(400, "A file with this name already exists")
				return
			}
			files[p] = fakeFile{content, mode}
		case "delete":
			delete(files, p)
		case "chmod":
			files[p] = fakeFile{old.text, mode}
		}
	}
	id := f.commit([]string{head}, files, body["commit_message"].(string))
	f.branches[branch] = id
	answer(201, commitJSON(id))
}

func (f *repoFake) postMR(body map[string]any, answer func(int, any), fail func(int, string)) {
	str := func(k string) string { s, _ := body[k].(string); return s }
	target := f.forkedID
	if n, ok := body["target_project_id"].(float64); ok {
		target = int(n)
	}
	if target == 0 {
		target = 7
	}
	mr := &fakeMR{IID: len(f.mrs) + 1, Title: str("title"), Description: str("description"), State: "opened", SourceBranch: str("source_branch"), TargetBranch: str("target_branch"),
		SourceProjectID: 7, TargetProjectID: target, SHA: f.branches[str("source_branch")], UpdatedAt: "2026-12-23T10:00:00.000Z", WebURL: "https://gitlab.example.com/x/-/merge_requests/1", MergeStatus: "mergeable"}
	if mr.SHA == "" || f.branches[mr.TargetBranch] == "" {
		fail(400, "branch does not exist")
		return
	}
	for _, id := range f.ancestors(mr.SHA) {
		if slices.Contains(f.ancestors(f.branches[mr.TargetBranch]), id) {
			mr.DiffRefs = map[string]any{"base_sha": id}
			break
		}
	}
	mr.HeadPipeline = map[string]any{"id": 77, "status": "failed"}
	f.mrs = append(f.mrs, mr)
	answer(201, mr)
}
