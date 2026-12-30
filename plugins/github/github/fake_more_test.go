package github

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// fakeReview is a pull request review as the fake keeps it.
type fakeReview struct {
	id       int64
	pr       int
	user     string
	body     string
	state    string
	commitID string
	comments []map[string]any
}

var reviewStates = map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}

// push commits files to branch and moves every open pull request from it,
// as a push to GitHub would.
func (f *fakeGitHub) push(repo, branch string, files map[string]string) string {
	sha := f.commit(repo, branch, files, nil)
	f.movePulls(repo, branch, sha)
	return sha
}

func (f *fakeGitHub) movePulls(repo, branch, sha string) {
	for _, pr := range f.repos[repo].pulls {
		if pr.head == branch && pr.state == "open" {
			pr.headSHA = sha
			pr.updated = f.tick()
		}
	}
}

// resolve turns a branch name or commit id into a commit id.
func (f *fakeGitHub) resolve(r *fakeRepo, ref string) (string, bool) {
	if sha, ok := r.branches[ref]; ok {
		return sha, true
	}
	_, ok := f.commits[ref]
	return ref, ok
}

func parentsJSON(shas []string) []map[string]any {
	out := []map[string]any{}
	for _, sha := range shas {
		out = append(out, map[string]any{"sha": sha})
	}
	return out
}

func (f *fakeGitHub) sameTree(a, b string) bool {
	return maps.Equal(f.trees[f.commits[a].tree], f.trees[f.commits[b].tree])
}

// ancestors is sha and every commit before it.
func (f *fakeGitHub) ancestors(sha string) map[string]bool {
	seen := map[string]bool{}
	queue := []string{sha}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if seen[c] {
			continue
		}
		seen[c] = true
		queue = append(queue, f.commits[c].parents...)
	}
	return seen
}

// prCommits counts the commits on a pull request's head that its base
// does not have.
func (f *fakeGitHub) prCommits(repo string, pr *fakePR) int {
	n := 0
	if pr.start != "" {
		for c := pr.headSHA; c != pr.start; c = f.commits[c].parents[0] {
			n++
		}
		return n
	}
	base := f.ancestors(f.repos[repo].branches[pr.base])
	for c := range f.ancestors(pr.headSHA) {
		if !base[c] {
			n++
		}
	}
	return n
}

// diffFiles is the files that differ between two commits, as GitHub lists
// them, with a patch for text.
func (f *fakeGitHub) diffFiles(from, to string) []map[string]any {
	a, b := f.trees[f.commits[from].tree], f.trees[f.commits[to].tree]
	var paths []string
	for p := range a {
		paths = append(paths, p)
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	var out []map[string]any
	for _, p := range paths {
		fa, inA := a[p]
		fb, inB := b[p]
		if inA && inB && fa == fb {
			continue
		}
		status := "modified"
		switch {
		case !inA:
			status = "added"
		case !inB:
			status = "removed"
		}
		file := map[string]any{"filename": p, "status": status, "sha": fb.sha}
		oldText, newText := f.blobs[fa.sha], f.blobs[fb.sha]
		if !strings.Contains(oldText+newText, "\x00") {
			diff := unifiedDiff(p, oldText, newText)
			file["patch"] = strings.SplitN(diff, "\n", 3)[2]
		}
		out = append(out, file)
	}
	return out
}

func (f *fakeGitHub) issueByNumber(r *fakeRepo, n int) map[string]any {
	for _, is := range r.issues {
		if fmt.Sprint(is["number"]) == strconv.Itoa(n) {
			return is
		}
	}
	return nil
}

func (f *fakeGitHub) writer() string {
	if f.login == "" {
		return "marmot-app[bot]"
	}
	return f.login
}

func (f *fakeGitHub) reviewJSON(name string, rv *fakeReview) map[string]any {
	return map[string]any{"id": rv.id, "user": map[string]any{"login": rv.user}, "body": rv.body, "state": rv.state, "commit_id": rv.commitID,
		"html_url": fmt.Sprintf("https://github.com/%s/%s/pull/%d#pullrequestreview-%d", f.owner, name, rv.pr, rv.id)}
}

// serveMore answers the endpoints the newer tools call, and reports
// whether it did.
func (f *fakeGitHub) serveMore(w http.ResponseWriter, req *http.Request, name string, r *fakeRepo, rest []string, body map[string]any) bool {
	m := req.Method
	switch {
	case m == "GET" && len(rest) == 3 && rest[0] == "commits" && rest[2] == "check-runs":
		runs := f.checkRuns[rest[1]]
		if runs == nil {
			runs = []map[string]any{}
		}
		writeJSON(w, 200, map[string]any{"total_count": len(runs), "check_runs": runs})
	case m == "GET" && len(rest) == 3 && rest[0] == "commits" && rest[2] == "status":
		statuses := f.statuses[rest[1]]
		state := "pending"
		if len(statuses) > 0 {
			state = "success"
		}
		for _, s := range statuses {
			if s["state"] != "success" {
				state = s["state"].(string)
			}
		}
		if statuses == nil {
			statuses = []map[string]any{}
		}
		writeJSON(w, 200, map[string]any{"state": state, "total_count": len(statuses), "statuses": statuses})
	case m == "GET" && len(rest) == 2 && rest[0] == "compare":
		ends := strings.SplitN(rest[1], "...", 2)
		a, okA := f.resolve(r, ends[0])
		b, okB := f.resolve(r, ends[1])
		if len(ends) != 2 || !okA || !okB {
			fail(w, 404, "Not Found")
			return true
		}
		status := "diverged"
		switch {
		case a == b:
			status = "identical"
		case f.ancestors(b)[a]:
			status = "ahead"
		case f.ancestors(a)[b]:
			status = "behind"
		}
		files := f.diffFiles(a, b)
		if files == nil {
			files = []map[string]any{}
		}
		writeJSON(w, 200, map[string]any{"status": status, "files": files})
	case m == "PATCH" && len(rest) >= 4 && rest[0] == "git" && rest[1] == "refs" && rest[2] == "heads":
		branch := strings.Join(rest[3:], "/")
		cur, ok := r.branches[branch]
		if !ok {
			fail(w, 422, "Reference does not exist")
			return true
		}
		sha := body["sha"].(string)
		if force, _ := body["force"].(bool); !force && !f.ancestors(sha)[cur] {
			fail(w, 422, "Update is not a fast forward")
			return true
		}
		r.branches[branch] = sha
		f.movePulls(name, branch, sha)
		writeJSON(w, 200, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"sha": sha}})
	case len(rest) >= 3 && rest[0] == "pulls":
		return f.servePullExtras(w, req, name, r, rest, body)
	case m == "POST" && len(rest) == 1 && rest[0] == "issues":
		now := f.tick()
		n := 500 + len(r.issues)
		is := map[string]any{"number": n, "title": body["title"], "body": body["body"], "state": "open", "locked": false,
			"user": map[string]any{"login": f.writer()}, "html_url": fmt.Sprintf("https://github.com/%s/%s/issues/%d", f.owner, name, n),
			"created_at": now, "updated_at": now}
		r.issues = append(r.issues, is)
		writeJSON(w, 201, is)
	case (m == "GET" || m == "PATCH") && len(rest) == 2 && rest[0] == "issues" && rest[1] != "comments":
		n, _ := strconv.Atoi(rest[1])
		if pr, ok := r.pulls[n]; ok && m == "GET" {
			writeJSON(w, 200, map[string]any{"number": n, "title": pr.title, "body": pr.body, "state": pr.state, "user": map[string]any{"login": pr.user},
				"updated_at": pr.updated, "pull_request": map[string]any{"url": "x"}})
			return true
		}
		is := f.issueByNumber(r, n)
		if is == nil {
			fail(w, 404, "Not Found")
			return true
		}
		if m == "PATCH" {
			is["state"] = body["state"]
			is["state_reason"] = body["state_reason"]
			is["updated_at"] = f.tick()
		}
		writeJSON(w, 200, is)
	case m == "POST" && len(rest) == 3 && rest[0] == "issues" && rest[2] == "comments":
		// Commenting changes the issue, as on GitHub; the comment itself is
		// made by the general handler.
		n, _ := strconv.Atoi(rest[1])
		if is := f.issueByNumber(r, n); is != nil {
			is["updated_at"] = f.tick()
		}
		return false
	default:
		return false
	}
	return true
}

func (f *fakeGitHub) servePullExtras(w http.ResponseWriter, req *http.Request, name string, r *fakeRepo, rest []string, body map[string]any) bool {
	n, _ := strconv.Atoi(rest[1])
	pr, ok := r.pulls[n]
	if !ok {
		fail(w, 404, "Not Found")
		return true
	}
	m := req.Method
	switch {
	case m == "GET" && len(rest) == 3 && rest[2] == "commits":
		// Oldest first, as on GitHub.
		start, out := pr.start, []map[string]any{}
		for c := pr.headSHA; c != start; c = f.commits[c].parents[0] {
			out = append([]map[string]any{{"sha": c, "parents": parentsJSON(f.commits[c].parents), "commit": map[string]any{"message": f.commits[c].message, "tree": map[string]any{"sha": f.commits[c].tree}}}}, out...)
		}
		writeJSON(w, 200, out)
	case m == "GET" && len(rest) == 3 && rest[2] == "files":
		// A pull request's files are what it changed since it branched, also once it is merged.
		from := r.branches[pr.base]
		if pr.start != "" {
			from = pr.start
		}
		files := f.diffFiles(from, pr.headSHA)
		if files == nil {
			files = []map[string]any{}
		}
		writeJSON(w, 200, files)
	case m == "PUT" && len(rest) == 3 && rest[2] == "merge":
		if body["sha"] != pr.headSHA {
			fail(w, 409, "Head branch was modified. Review and try the merge again.")
			return true
		}
		if pr.state != "open" || (pr.mergeableState != "" && pr.mergeableState != "clean") {
			fail(w, 405, "Pull Request is not mergeable")
			return true
		}
		base := r.branches[pr.base]
		pr.start = pr.headSHA
		for set := f.ancestors(base); !set[pr.start]; {
			pr.start = f.commits[pr.start].parents[0]
		}
		message, _ := body["commit_message"].(string)
		var sha string
		switch body["merge_method"] {
		case "squash", "merge":
			parents := []string{base}
			if body["merge_method"] == "merge" {
				parents = append(parents, pr.headSHA)
			}
			sha = gitSHA("merge", base, pr.headSHA, fmt.Sprint(body["merge_method"]))
			f.commits[sha] = fakeCommit{tree: f.commits[pr.headSHA].tree, parents: parents, message: message}
		case "rebase":
			// Replays each commit the base lacks, oldest first.
			baseSet := f.ancestors(base)
			var chain []string
			for c := pr.headSHA; !baseSet[c]; c = f.commits[c].parents[0] {
				// GitHub drops merge commits and those that were empty to begin with.
				if ps := f.commits[c].parents; len(ps) > 1 || f.sameTree(ps[0], c) {
					continue
				}
				chain = append([]string{c}, chain...)
			}
			sha = base
			for _, c := range chain {
				next := gitSHA("rebase", c, sha)
				f.commits[next] = fakeCommit{tree: f.commits[c].tree, parents: []string{sha}, message: f.commits[c].message}
				sha = next
			}
		}
		r.branches[pr.base] = sha
		pr.state, pr.merged, pr.mergeCommit, pr.updated = "closed", true, sha, f.tick()
		writeJSON(w, 200, map[string]any{"sha": sha, "merged": true})
	case m == "POST" && len(rest) == 3 && rest[2] == "reviews":
		event := body["event"].(string)
		if event == "APPROVE" && pr.user == f.writer() {
			fail(w, 422, "Can not approve your own pull request")
			return true
		}
		f.nextID++
		rv := &fakeReview{id: int64(9000 + f.nextID), pr: n, user: f.writer(), body: body["body"].(string), state: reviewStates[event], commitID: body["commit_id"].(string)}
		for i, c := range body["comments"].([]any) {
			comment := c.(map[string]any)
			comment["id"] = rv.id*100 + int64(i)
			rv.comments = append(rv.comments, comment)
		}
		f.reviews[rv.id] = rv
		pr.updated = f.tick()
		writeJSON(w, 200, f.reviewJSON(name, rv))
	case len(rest) >= 4 && rest[2] == "reviews":
		id, _ := strconv.ParseInt(rest[3], 10, 64)
		rv, ok := f.reviews[id]
		if !ok || rv.pr != n {
			fail(w, 404, "Not Found")
			return true
		}
		switch {
		case m == "GET" && len(rest) == 4:
			writeJSON(w, 200, f.reviewJSON(name, rv))
		case m == "GET" && len(rest) == 5 && rest[4] == "comments":
			out := []map[string]any{}
			out = append(out, rv.comments...)
			writeJSON(w, 200, out)
		case m == "PUT" && len(rest) == 5 && rest[4] == "dismissals":
			if rv.state == "COMMENTED" {
				fail(w, 422, "Can not dismiss a commented pull request review")
				return true
			}
			if f.dismissFails {
				fail(w, 403, "You are not authorized to dismiss this review")
				return true
			}
			rv.state = "DISMISSED"
			writeJSON(w, 200, f.reviewJSON(name, rv))
		default:
			return false
		}
	default:
		return false
	}
	return true
}

// addCheck records a check run on a commit.
func (f *fakeGitHub) addCheck(sha, name, status, conclusion string) {
	f.checkRuns[sha] = append(f.checkRuns[sha], map[string]any{"name": name, "status": status, "conclusion": conclusion,
		"html_url": "https://github.com/acme/pipelines/runs/" + name})
}
