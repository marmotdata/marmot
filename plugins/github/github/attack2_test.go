package github

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// attackTree makes a commit from a whole tree.
func attackTree(f *fakeGitHub, tree map[string]fakeFile, message string, parents ...string) string {
	// The same files are the same tree, as in git; the fake gives every commit a tree of its own.
	id := ""
	for _, p := range parents {
		if maps.Equal(tree, f.trees[f.commits[p].tree]) {
			id = f.commits[p].tree
		}
	}
	if id == "" {
		id = f.storeTree(tree)
	}
	sha := gitSHA("attack2", id, message, strings.Join(parents, ","))
	f.commits[sha] = fakeCommit{tree: id, parents: parents, message: message}
	return sha
}

func (f *fakeGitHub) treeOf(sha string) map[string]fakeFile {
	return maps.Clone(f.trees[f.commits[sha].tree])
}

// attackApply puts what changed from a to b on tree.
func attackApply(f *fakeGitHub, tree map[string]fakeFile, a, b string) map[string]fakeFile {
	out, from, to := maps.Clone(tree), f.treeOf(a), f.treeOf(b)
	for p := range from {
		if _, ok := to[p]; !ok {
			delete(out, p)
		}
	}
	for p, file := range to {
		if from[p] != file {
			out[p] = file
		}
	}
	return out
}

// Random pull requests with empty commits, repeated messages and "Update branch" merges, merged the way git does it. The revert must give the base back, or be refused; how often it is refused is logged.
func TestAttack2EveryMergeIsTakenBackWhole(t *testing.T) {
	rnd := rand.New(rand.NewSource(2)) //nolint:gosec
	refused := map[string]int{}
	for i := range 400 {
		f := toolFixture(t)
		e := writeEngine(t, f, attackTools())
		r := f.repos["pipelines"]
		openOne(t, f, e)
		pr := r.pulls[1]
		start := f.commits[pr.headSHA].parents[0]
		main, head, mergeBase := start, pr.headSHA, start
		for range rnd.Intn(6) {
			msg := fmt.Sprint("change ", rnd.Intn(3))
			switch rnd.Intn(5) {
			case 0:
				head = attackTree(f, f.treeOf(head), msg, head)
			case 1: // someone's change to the base, then Update branch
				tree := f.treeOf(main)
				sha := blobSHA(fmt.Sprint("m", i, rnd.Intn(99)))
				f.blobs[sha] = "m"
				tree["theirs.txt"] = fakeFile{"100644", sha}
				next := attackTree(f, tree, msg, main)
				head = attackTree(f, attackApply(f, f.treeOf(head), main, next), "Merge branch 'main'", head, next)
				main, mergeBase = next, next
			default:
				tree := f.treeOf(head)
				p := []string{"a.txt", "b.txt", "config/settings.yaml"}[rnd.Intn(3)]
				sha := blobSHA(fmt.Sprint(rnd.Intn(4)))
				f.blobs[sha] = "x"
				tree[p] = fakeFile{"100644", sha}
				head = attackTree(f, tree, msg, head)
			}
		}
		for range rnd.Intn(3) { // more on the base before the merge, often in the same words
			tree := f.treeOf(main)
			sha := blobSHA(fmt.Sprint("n", rnd.Intn(99)))
			f.blobs[sha] = "n"
			tree["theirs.txt"] = fakeFile{"100644", sha}
			main = attackTree(f, tree, fmt.Sprint("change ", rnd.Intn(3)), main)
		}
		want := f.treeOf(main)
		method, merged := []string{"merge", "squash", "rebase"}[rnd.Intn(3)], main
		switch method {
		case "merge":
			merged = attackTree(f, attackApply(f, f.treeOf(main), mergeBase, head), "Merge pull request #1", main, head)
		case "squash":
			merged = attackTree(f, attackApply(f, f.treeOf(main), mergeBase, head), "Retry five times (#1)", main)
		case "rebase":
			var chain []string
			for c := head; c != start; c = f.commits[c].parents[0] {
				if ps := f.commits[c].parents; len(ps) == 1 && !f.sameTree(ps[0], c) {
					chain = append([]string{c}, chain...)
				}
			}
			for _, c := range chain {
				merged = attackTree(f, attackApply(f, f.treeOf(merged), f.commits[c].parents[0], c), f.commits[c].message, merged)
			}
		}
		r.branches["main"], pr.headSHA, r.branches[pr.head] = merged, head, head
		pr.start, pr.merged, pr.state, pr.mergeCommit = start, true, "closed", merged
		real := f.srv.Config.Handler
		f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasSuffix(req.URL.Path, "/pulls/1/files") {
				f.mu.Lock()
				defer f.mu.Unlock()
				files := f.diffFiles(mergeBase, head)
				if files == nil {
					files = []map[string]any{}
				}
				writeJSON(w, 200, files)
				return
			}
			real.ServeHTTP(w, req)
		})
		req := undoRequest(1)
		plan, err := e.Plan(context.Background(), req)
		if err != nil {
			refused[method+": "+err.Error()]++
			continue
		}
		req.Precondition = plan.Precondition
		_, err = e.Execute(context.Background(), req)
		require.NoError(t, err)
		require.Equal(t, want, f.treeOf(r.pulls[2].headSHA), "run %d by %s", i, method)
	}
	for why, n := range refused {
		t.Logf("refused %d: %s", n, why)
	}
}

// Pushed to the base together with someone else's later commit to the same file: the head is on the base as it is, so it was neither squashed nor rebased.
func TestAttack2UndoAfterAPushOfTheBranchWithAnotherCommit(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	_, start := attackPR(t, f, e)
	r := f.repos["pipelines"]
	r.branches["main"] = r.pulls[1].headSHA
	attackCommit(f, "main", "someone else's", map[string]string{"config/settings.yaml": "retries: 99\n"})
	attackMerged(f, start)
	plan, err := e.Plan(context.Background(), undoRequest(1))
	if err != nil {
		return
	}
	assert.Contains(t, plan.Diff, "retries: 3", "takes back someone else's commit and leaves #1 in place")
}

func TestAttack2OrdinaryFilesAreNotRefused(t *testing.T) {
	const wf = ".github/workflows/x.yml"
	uses := func(what string) string { return "jobs:\n  a:\n    steps:\n      - uses: " + what + "\n" }
	for name, tc := range map[string]struct {
		path  string
		files map[string]string
	}{
		"a service named like an action":         {"deploy/main.py", map[string]string{"deploy/Dockerfile": "FROM x\n", ".github/actions/deploy/action.yml": "runs: {using: composite}\n", wf: uses("./.github/actions/deploy")}},
		"a root action no workflow here runs":    {"src/app.py", map[string]string{"action.yml": "runs:\n  using: composite\n  steps:\n    - run: pip install x\n", wf: uses("actions/checkout@v5")}},
		"a licence in an action's repository":    {"LICENSE", map[string]string{"action.yml": "runs: {using: node24, main: index.js}\n", wf: uses("./")}},
		"beside an action whose main is in dist": {"src/index.ts", map[string]string{"action.yml": "runs: {using: node24, main: dist/index.js}\n", wf: uses("./")}},
	} {
		t.Run(name, func(t *testing.T) { assert.False(t, attackRefused(t, tc.path, tc.files), "%s was refused", tc.path) })
	}
}

func TestAttack2ALinkedManifestDoesNotStopEverything(t *testing.T) {
	for _, link := range []string{"actions/b/action.yml", ".github/workflows/b.yml"} {
		t.Run(link, func(t *testing.T) {
			f := toolFixture(t)
			f.commit("pipelines", "main", map[string]string{"src/a.txt": "old\n", link: "../a/action.yml"}, map[string]string{link: symlinkMode})
			_, err := writeEngine(t, f, nil).Plan(context.Background(), openRequest("src/a.txt", "old", "new"))
			assert.NoError(t, err)
		})
	}
}

func TestAttack2ActionFilesThatSlipPast(t *testing.T) {
	for name, tc := range map[string]struct {
		path  string
		files map[string]string
	}{
		"a nested action built from the root":       {"lib/run.sh", map[string]string{"act/action.yml": "runs: {using: docker, image: ../Dockerfile}\n", "Dockerfile": "COPY . /\n"}},
		"a nested action whose main is in the root": {"lib/util.js", map[string]string{"act/action.yml": "runs: {using: node24, main: ../index.js}\n"}},
		"an anchor": {"dist/a/x.js", map[string]string{"act/action.yml": "x: &m ../dist/a/x.js\nruns: {using: node24, main: *m}\n"}},
	} {
		t.Run(name, func(t *testing.T) { assert.True(t, attackRefused(t, tc.path, tc.files), "%s was let through", tc.path) })
	}
}

// How many requests one plan makes with n workflows and n actions, for a change and for a revert.
func TestAttack2Requests(t *testing.T) {
	for _, n := range []int{10, 100} {
		f := toolFixture(t)
		files := map[string]string{}
		for i := range n {
			files[fmt.Sprintf(".github/workflows/w%d.yml", i)] = fmt.Sprintf("jobs: {a: {steps: [{uses: ./.github/actions/a%d}]}}\n", i)
			files[fmt.Sprintf(".github/actions/a%d/action.yml", i)] = fmt.Sprintf("runs: {using: composite} # %d\n", i)
		}
		f.commit("pipelines", "main", files, nil)
		e := writeEngine(t, f, attackTools())
		count := func() int { return len(f.requests) }
		at := count()
		number := openOne(t, f, e)
		t.Logf("%d workflows and actions: %d requests to plan and open", n, count()-at)
		planAndExecute(t, f, e, mergeRequest(number, "squash"))
		at = count()
		planAndExecute(t, f, e, undoRequest(number))
		t.Logf("%d workflows and actions: %d requests to plan and open the revert", n, count()-at)
		assert.Less(t, count()-at, 8*n+60)
	}
}

// GitHub lists up to 100,000 entries, or 7 MB, at once.
func TestAttack2TheLargestTreeCanBeRead(t *testing.T) {
	var entries []map[string]any
	for i := range 40000 {
		entries = append(entries, map[string]any{"path": fmt.Sprintf("some/fairly/long/directory/name/of/a/monorepo/file-%06d.txt", i), "mode": "100644", "type": "blob",
			"sha": strings.Repeat("a", 40), "size": 100, "url": "https://api.github.com/repos/acme/pipelines/git/blobs/" + strings.Repeat("a", 40)})
	}
	body, err := json.Marshal(map[string]any{"sha": "x", "tree": entries, "truncated": false})
	require.NoError(t, err)
	t.Logf("%d MB", len(body)>>20)
	f := toolFixture(t)
	real := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("recursive") == "1" {
			_, _ = w.Write(body)
			return
		}
		real.ServeHTTP(w, req)
	})
	_, err = writeEngine(t, f, nil).Plan(context.Background(), openRequest("config/settings.yaml", "retries: 3", "retries: 5"))
	require.NoError(t, err)
}

func TestAttack2AnotherFindingWithTheSameEnding(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	planAndExecute(t, f, e, fingerprintRequest("task_run:1"))
	r := f.repos["pipelines"]
	r.pulls[1].head, r.pulls[1].state = "marmot/retry-stale-orders-null-ids", "closed"
	delete(r.branches, "marmot/finding-"+fingerprint)
	req := fingerprintRequest("task_run:2")
	req.Params["fingerprint"] = "orders-null-ids" // the old one was stale-orders-null-ids
	_, err := e.Plan(context.Background(), req)
	assert.NoError(t, err)
}

func TestAttack2Text(t *testing.T) {
	for _, s := range []string{"&#64;ada", "&#x40;ada", "&COMMAT;ada &commat;ada", "atlantis apply", "> atlantis apply", "Bors r+", "DATA-12 #done", "DATA-12 #comment x #time 2h", "[skip netlify]", "[netlify skip]", "[skip-ci]", "skip-checks: true", "Fixes DATA-1", "Fixes ISO-8 and closes #4"} {
		once := inert(s)
		assert.NotEqual(t, s, once, s)
		assert.Equal(t, once, inert(once), s)
		assert.Equal(t, s, asWritten(once))
	}
	for _, s := range []string{"Q&A for a&b", "a &amp; b &lt;c&gt;", "DATA-12 has 3 rows", "Fix UTF-8 and CVE-2024-1 and ISO-8601", "The atlantis project", "# Heading", "## DATA-1", "[docs](https://x)"} {
		assert.Equal(t, s, inert(s))
	}
}
