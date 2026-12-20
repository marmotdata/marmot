package gitea

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRepo is one repository of the fake server.
type fakeRepo struct {
	repo      repository
	branches  []branch
	files     map[string]string // path -> content on every branch
	teams     []team
	workflows []workflow
	languages map[string]int64
	labels    []label
	// items are issues and pull requests, sharing numbers as in Gitea.
	issues   []issue
	pulls    []pullRequest
	comments []issueComment
	// noWorkflowsAPI answers 404 on /actions/workflows, as Forgejo does.
	noWorkflowsAPI bool
	runs           []actionRun
}

// fakeGitea is an in-memory Gitea that answers the API calls the plugin makes. Every request is recorded, and a path in fail answers with that status.
type fakeGitea struct {
	t        *testing.T
	mu       sync.Mutex
	srv      *httptest.Server
	login    string
	isOrg    bool
	org      organization
	repos    map[string]*fakeRepo
	order    []string
	packages []pkg
	fail     map[string]int
	requests []string
	nextID   int64
}

var t0 = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func newFake(t *testing.T) *fakeGitea {
	f := &fakeGitea{t: t, login: "marmot-bot", isOrg: true, repos: map[string]*fakeRepo{}, fail: map[string]int{}, nextID: 100,
		org: organization{Username: "analytics", Name: "analytics", FullName: "Analytics", Description: "Data team", Website: "https://analytics.example.com", Visibility: "public"}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitea) addRepo(name string, mutate func(*fakeRepo)) *fakeRepo {
	created := t0
	r := &fakeRepo{
		repo: repository{
			Name: name, FullName: "analytics/" + name, Owner: account{Login: "analytics"}, DefaultBranch: "main",
			HTMLURL: f.srv.URL + "/analytics/" + name, CreatedAt: &created, HasIssues: true, HasPulls: true, HasActions: true,
		},
		files:     map[string]string{"README.md": "# " + name + "\n"},
		languages: map[string]int64{},
	}
	mainCommit := t0.Add(time.Hour)
	r.branches = []branch{{Name: "main"}}
	r.branches[0].Commit.ID = strings.Repeat("a", 40)
	r.branches[0].Commit.Timestamp = &mainCommit
	if mutate != nil {
		mutate(r)
	}
	f.repos[name] = r
	f.order = append(f.order, name)
	return r
}

func (f *fakeGitea) config(extra map[string]any) map[string]any {
	c := map[string]any{"url": f.srv.URL, "owner": "analytics", "token": "e2e-token-1234"}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fakeGitea) write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (f *fakeGitea) notFound(w http.ResponseWriter) {
	f.write(w, http.StatusNotFound, map[string]string{"message": "not found"})
}

// page answers one page of a list, as Gitea does with limit and page and an X-Total-Count header.
func page[T any](f *fakeGitea, w http.ResponseWriter, r *http.Request, items []T) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 30
	}
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p <= 0 {
		p = 1
	}
	start := min((p-1)*limit, len(items))
	end := min(start+limit, len(items))
	w.Header().Set("X-Total-Count", strconv.Itoa(len(items)))
	out := items[start:end]
	if out == nil {
		out = []T{}
	}
	f.write(w, http.StatusOK, out)
}

func (f *fakeGitea) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "token e2e-token-1234" {
		f.write(w, http.StatusUnauthorized, map[string]string{"message": "token is required"})
		return
	}
	if s, ok := f.fail[r.URL.Path]; ok {
		f.write(w, s, map[string]string{"message": "refused"})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/user":
		f.write(w, http.StatusOK, account{Login: f.login})
	case len(parts) == 2 && parts[0] == "orgs":
		if !f.isOrg {
			f.notFound(w)
			return
		}
		f.write(w, http.StatusOK, f.org)
	case len(parts) == 2 && parts[0] == "users":
		f.write(w, http.StatusOK, account{Login: parts[1], HTMLURL: "https://git.example.com/" + parts[1]})
	case len(parts) == 3 && (parts[0] == "orgs" || parts[0] == "users") && parts[2] == "repos":
		var list []repository
		for _, name := range f.order {
			list = append(list, f.repos[name].repo)
		}
		page(f, w, r, list)
	case len(parts) == 3 && parts[0] == "orgs" && parts[2] == "labels":
		page(f, w, r, []label{{ID: 900, Name: "org-wide"}})
	case len(parts) == 2 && parts[0] == "packages":
		page(f, w, r, f.packages)
	case len(parts) >= 3 && parts[0] == "repos":
		repo, ok := f.repos[parts[2]]
		if !ok || parts[1] != "analytics" {
			f.notFound(w)
			return
		}
		f.serveRepo(w, r, repo, parts[3:])
	default:
		f.notFound(w)
	}
}

func (f *fakeGitea) issueByNumber(repo *fakeRepo, n int64) (*issue, *pullRequest) {
	for i := range repo.issues {
		if repo.issues[i].Number == n {
			var pr *pullRequest
			for j := range repo.pulls {
				if repo.pulls[j].Number == n {
					pr = &repo.pulls[j]
				}
			}
			return &repo.issues[i], pr
		}
	}
	return nil, nil
}

func (f *fakeGitea) serveRepo(w http.ResponseWriter, r *http.Request, repo *fakeRepo, rest []string) {
	q := r.URL.Query()
	method := r.Method
	switch {
	case len(rest) == 0:
		f.write(w, http.StatusOK, repo.repo)
	case rest[0] == "languages":
		f.write(w, http.StatusOK, repo.languages)
	case rest[0] == "teams":
		page(f, w, r, repo.teams)
	case rest[0] == "labels":
		page(f, w, r, repo.labels)
	case rest[0] == "branches" && len(rest) == 1 && method == http.MethodGet:
		page(f, w, r, repo.branches)
	case rest[0] == "branches" && method == http.MethodGet:
		name := strings.Join(rest[1:], "/")
		for _, b := range repo.branches {
			if b.Name == name {
				f.write(w, http.StatusOK, b)
				return
			}
		}
		f.notFound(w)
	case rest[0] == "branches" && method == http.MethodDelete:
		name := strings.Join(rest[1:], "/")
		repo.branches = slices.DeleteFunc(repo.branches, func(b branch) bool { return b.Name == name })
		f.write(w, http.StatusNoContent, nil)
	case rest[0] == "contents" && method == http.MethodPost:
		var body struct {
			Branch    string `json:"branch"`
			NewBranch string `json:"new_branch"`
			Files     []struct {
				Path, SHA, Content, Operation string
			} `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, b := range repo.branches {
			if b.Name == body.NewBranch {
				f.write(w, http.StatusUnprocessableEntity, map[string]string{"message": "branch already exists"})
				return
			}
		}
		for _, fl := range body.Files {
			if blob(repo.files[fl.Path]) != fl.SHA {
				f.write(w, http.StatusConflict, map[string]string{"message": "sha does not match"})
				return
			}
		}
		nb := branch{Name: body.NewBranch}
		nb.Commit.ID = strings.Repeat("c", 40)
		repo.branches = append(repo.branches, nb)
		f.write(w, http.StatusCreated, map[string]any{})
	case rest[0] == "contents" && len(rest) == 1:
		var list []contentEntry
		for p := range repo.files {
			if !strings.Contains(p, "/") {
				list = append(list, contentEntry{Name: p, Path: p, Type: "file"})
			}
		}
		f.write(w, http.StatusOK, list)
	case rest[0] == "contents":
		p := strings.Join(rest[1:], "/")
		if content, ok := repo.files[p]; ok {
			f.write(w, http.StatusOK, contentEntry{Name: p[strings.LastIndex(p, "/")+1:], Path: p, Type: "file", SHA: blob(content), Size: int64(len(content)),
				Encoding: "base64", Content: base64.StdEncoding.EncodeToString([]byte(content)), HTMLURL: repo.repo.HTMLURL + "/src/branch/main/" + p})
			return
		}
		var dir []contentEntry
		for fp := range repo.files {
			if strings.HasPrefix(fp, p+"/") {
				dir = append(dir, contentEntry{Name: fp[len(p)+1:], Path: fp, Type: "file", HTMLURL: repo.repo.HTMLURL + "/src/branch/main/" + fp})
			}
		}
		if dir == nil {
			f.notFound(w)
			return
		}
		f.write(w, http.StatusOK, dir)
	case rest[0] == "actions" && len(rest) == 2 && rest[1] == "workflows":
		if repo.noWorkflowsAPI {
			f.notFound(w)
			return
		}
		f.write(w, http.StatusOK, map[string]any{"workflows": repo.workflows, "total_count": len(repo.workflows)})
	case rest[0] == "actions" && len(rest) == 2 && rest[1] == "runs":
		f.write(w, http.StatusOK, map[string]any{"workflow_runs": repo.runs, "total_count": len(repo.runs)})
	case rest[0] == "pulls" && len(rest) == 1 && method == http.MethodGet:
		var list []pullRequest
		for _, pr := range repo.pulls {
			if st := q.Get("state"); st == "all" || pr.State == st {
				list = append(list, pr)
			}
		}
		page(f, w, r, list)
	case rest[0] == "pulls" && len(rest) == 1 && method == http.MethodPost:
		var body struct{ Title, Head, Base, Body string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := int64(len(repo.issues) + 1)
		head := repo.repo
		pr := pullRequest{Number: n, Title: body.Title, Body: body.Body, State: "open", HTMLURL: repo.repo.HTMLURL + "/pulls/" + strconv.FormatInt(n, 10),
			User: account{Login: f.login}, Head: prBranch{Ref: body.Head, SHA: strings.Repeat("c", 40), Repo: &head}, Base: prBranch{Ref: body.Base}, CreatedAt: t0, UpdatedAt: t0}
		repo.pulls = append(repo.pulls, pr)
		repo.issues = append(repo.issues, issue{Number: n, Title: body.Title, Body: body.Body, State: "open", User: account{Login: f.login}, PullRequest: &struct{}{}, UpdatedAt: t0})
		f.write(w, http.StatusCreated, pr)
	case rest[0] == "pulls" && len(rest) == 2:
		n, _ := strconv.ParseInt(rest[1], 10, 64)
		_, pr := f.issueByNumber(repo, n)
		if pr == nil {
			f.notFound(w)
			return
		}
		if method == http.MethodPatch {
			var body struct{ State string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			pr.State = body.State
			pr.UpdatedAt = pr.UpdatedAt.Add(time.Minute)
			is, _ := f.issueByNumber(repo, n)
			is.State = body.State
		}
		f.write(w, http.StatusOK, pr)
	case rest[0] == "pulls" && len(rest) == 3 && rest[2] == "files":
		page(f, w, r, []changedFile{{Filename: "orders.py", Status: "modified", Additions: 1, Deletions: 1}})
	case rest[0] == "issues" && len(rest) == 1 && method == http.MethodGet:
		var list []issue
		for _, is := range repo.issues {
			if st := q.Get("state"); st != "all" && is.State != st {
				continue
			}
			if typ := q.Get("type"); (typ == "issues" && is.PullRequest != nil) || (typ == "pulls" && is.PullRequest == nil) {
				continue
			}
			if by := q.Get("created_by"); by != "" && is.User.Login != by {
				continue
			}
			list = append(list, is)
		}
		page(f, w, r, list)
	case rest[0] == "issues" && len(rest) == 1 && method == http.MethodPost:
		var body struct{ Title, Body string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := int64(len(repo.issues) + 1)
		is := issue{Number: n, Title: body.Title, Body: body.Body, State: "open", User: account{Login: f.login}, HTMLURL: repo.repo.HTMLURL + "/issues/" + strconv.FormatInt(n, 10), CreatedAt: t0, UpdatedAt: t0}
		repo.issues = append(repo.issues, is)
		f.write(w, http.StatusCreated, is)
	case rest[0] == "issues" && len(rest) == 3 && rest[1] == "comments":
		id, _ := strconv.ParseInt(rest[2], 10, 64)
		i := slices.IndexFunc(repo.comments, func(c issueComment) bool { return c.ID == id })
		if i < 0 {
			f.notFound(w)
			return
		}
		if method == http.MethodDelete {
			repo.comments = slices.Delete(repo.comments, i, i+1)
			f.write(w, http.StatusNoContent, nil)
			return
		}
		f.write(w, http.StatusOK, repo.comments[i])
	case rest[0] == "issues" && len(rest) == 2:
		n, _ := strconv.ParseInt(rest[1], 10, 64)
		is, _ := f.issueByNumber(repo, n)
		if is == nil {
			f.notFound(w)
			return
		}
		if method == http.MethodPatch {
			var body struct{ State string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			is.State = body.State
			is.UpdatedAt = is.UpdatedAt.Add(time.Minute)
		}
		f.write(w, http.StatusOK, is)
	case rest[0] == "issues" && len(rest) == 3 && rest[2] == "comments":
		n, _ := strconv.ParseInt(rest[1], 10, 64)
		is, _ := f.issueByNumber(repo, n)
		if is == nil {
			f.notFound(w)
			return
		}
		link := repo.repo.HTMLURL + "/issues/" + rest[1]
		kind := "issue_url"
		if is.PullRequest != nil {
			link, kind = repo.repo.HTMLURL+"/pulls/"+rest[1], "pull_request_url"
		}
		if method == http.MethodPost {
			var body struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.nextID++
			c := issueComment{ID: f.nextID, Body: body.Body, User: account{Login: f.login}, CreatedAt: t0, UpdatedAt: t0, HTMLURL: link + "#issuecomment-" + strconv.FormatInt(f.nextID, 10)}
			if kind == "issue_url" {
				c.IssueURL = link
			} else {
				c.PullRequestURL = link
			}
			repo.comments = append(repo.comments, c)
			is.UpdatedAt = is.UpdatedAt.Add(time.Minute)
			f.write(w, http.StatusCreated, c)
			return
		}
		var list []issueComment
		for _, c := range repo.comments {
			if c.IssueURL == link || c.PullRequestURL == link {
				list = append(list, c)
			}
		}
		page(f, w, r, list)
	case rest[0] == "issues" && len(rest) >= 3 && rest[2] == "labels":
		n, _ := strconv.ParseInt(rest[1], 10, 64)
		is, _ := f.issueByNumber(repo, n)
		if is == nil {
			f.notFound(w)
			return
		}
		all := append(slices.Clone(repo.labels), label{ID: 900, Name: "org-wide"})
		switch method {
		case http.MethodPost:
			var body struct{ Labels []int64 }
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, id := range body.Labels {
				if i := slices.IndexFunc(all, func(l label) bool { return l.ID == id }); i >= 0 {
					is.Labels = append(is.Labels, all[i])
				}
			}
		case http.MethodDelete:
			id, _ := strconv.ParseInt(rest[3], 10, 64)
			is.Labels = slices.DeleteFunc(is.Labels, func(l label) bool { return l.ID == id })
		}
		is.UpdatedAt = is.UpdatedAt.Add(time.Minute)
		f.write(w, http.StatusOK, is.Labels)
	default:
		f.notFound(w)
	}
}

// blob is the fake's file sha: anything that changes with the content.
func blob(content string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(content))
}

// wrote reports the writes the fake received.
func (f *fakeGitea) wrote() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		if !strings.HasPrefix(r, "GET ") {
			out = append(out, r)
		}
	}
	return out
}
