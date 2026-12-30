package github

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var attackMerge = map[string]any{"allow_merge": true, "allow_merge_without_checks": true}

func attackTools() map[string]any {
	out := map[string]any{}
	for k, v := range attackMerge {
		out[k] = v
	}
	return out
}

// attackCommit adds a commit with a message on branch.
func attackCommit(f *fakeGitHub, branch, message string, files map[string]string) string {
	sha := f.commit("pipelines", branch, files, nil)
	c := f.commits[sha]
	c.message = message
	f.commits[sha] = c
	f.movePulls("pipelines", branch, sha)
	return sha
}

// attackMerged marks pull request 1 merged as the head of main, having branched from start.
func attackMerged(f *fakeGitHub, start string) {
	r := f.repos["pipelines"]
	pr := r.pulls[1]
	pr.start, pr.merged, pr.state, pr.mergeCommit, pr.updated = start, true, "closed", r.branches["main"], f.tick()
}

// attackPR opens pull request 1 and returns the message of its commit and where it began.
func attackPR(t *testing.T, f *fakeGitHub, e *engine) (string, string) {
	t.Helper()
	start := f.repos["pipelines"].branches["main"]
	openOne(t, f, e)
	return f.commits[f.repos["pipelines"].pulls[1].headSHA].message, start
}

// GitHub's rebase drops a commit that was empty to begin with (docs: about merge methods), such as one pushed to run CI again.
func TestAttackUndoOfARebaseThatDroppedAnEmptyCommit(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	first, start := attackPR(t, f, e)
	branch := branchOf(f, 1)
	attackCommit(f, branch, "second", map[string]string{"run.sh": "new\n"})
	attackCommit(f, branch, "run CI again", nil)

	attackCommit(f, "main", first, map[string]string{"config/settings.yaml": strings.Replace(settings, "retries: 3", "retries: 5", 1)})
	attackCommit(f, "main", "second", map[string]string{"run.sh": "new\n"})
	attackMerged(f, start)

	plan, err := e.Plan(context.Background(), undoRequest(1))
	if err != nil {
		return // refusing is safe
	}
	assert.Contains(t, plan.Summary, "restoring 2 file(s)")
	assert.Contains(t, plan.Diff, "config/settings.yaml", "the plan says it reverts #1 but leaves part of it")
}

// The "Update branch" button adds a merge commit, which a rebase leaves out.
func TestAttackUndoOfARebaseOfAnUpdatedBranch(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	first, start := attackPR(t, f, e)
	branch := branchOf(f, 1)
	attackCommit(f, branch, "second", map[string]string{"run.sh": "new\n"})
	attackCommit(f, branch, "Merge branch 'main' into "+branch, map[string]string{"README.md": "# Later\n"})

	attackCommit(f, "main", "someone else's", map[string]string{"README.md": "# Later\n"})
	attackCommit(f, "main", first, map[string]string{"config/settings.yaml": strings.Replace(settings, "retries: 3", "retries: 5", 1)})
	attackCommit(f, "main", "second", map[string]string{"run.sh": "new\n"})
	attackMerged(f, start)

	plan, err := e.Plan(context.Background(), undoRequest(1))
	if err != nil {
		return
	}
	assert.Contains(t, plan.Diff, "config/settings.yaml", "the plan says it reverts #1 but leaves part of it")
	assert.NotContains(t, plan.Diff, "README.md")
}

// The merge tool counts the pull request's commits back from the merge, one too many when GitHub dropped one.
func TestAttackMergeToolsOwnUndoAfterADroppedCommit(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	number := openOne(t, f, e)
	branch := branchOf(f, 1)
	first := f.commits[f.repos["pipelines"].pulls[1].headSHA].message
	attackCommit(f, branch, "run CI again", nil)
	attackCommit(f, "main", "someone else's", map[string]string{"README.md": "# Someone else's\n"})
	start := f.commits[f.repos["pipelines"].branches["main"]].parents[0]

	real := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "PUT" && strings.HasSuffix(req.URL.Path, "/merge") {
			f.mu.Lock()
			defer f.mu.Unlock()
			sha := attackCommit(f, "main", first, map[string]string{"config/settings.yaml": strings.Replace(settings, "retries: 3", "retries: 5", 1)})
			attackMerged(f, start)
			writeJSON(w, 200, map[string]any{"sha": sha, "merged": true})
			return
		}
		real.ServeHTTP(w, req)
	})
	_, merged := planAndExecute(t, f, e, mergeRequest(number, "rebase"))
	if merged.Undo == nil {
		return
	}
	plan, err := e.Plan(context.Background(), stamped(merged.Undo))
	if err != nil {
		return
	}
	assert.NotContains(t, plan.Diff, "README.md", "the undo of a merge takes back someone else's change")
}

// A pull request also becomes merged when a larger branch that holds it is merged.
func TestAttackUndoOfAPullRequestMergedInsideAnother(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	_, start := attackPR(t, f, e)
	r := f.repos["pipelines"]
	r.branches["release"] = r.pulls[1].headSHA
	attackCommit(f, "release", "someone else's", map[string]string{"README.md": "# Someone else's\n"})
	merge := gitSHA("attack merge")
	f.commits[merge] = fakeCommit{tree: f.commits[r.branches["release"]].tree, parents: []string{start, r.branches["release"]}, message: "Merge release"}
	r.branches["main"] = merge
	attackMerged(f, start)
	plan, err := e.Plan(context.Background(), undoRequest(1))
	if err != nil {
		return
	}
	assert.NotContains(t, plan.Diff, "README.md", "reverts what was never in #1")
}

// Whatever the changes and the method, the revert gives the tree back, with later changes kept.
func TestAttackRevertGivesTheTreeBack(t *testing.T) {
	rnd := rand.New(rand.NewSource(1)) //nolint:gosec
	paths := []string{"a.txt", "d/b.txt", "d/e/c.bin", "f.sh", "g h.txt", "link"}
	for i := range 150 {
		f := toolFixture(t)
		e := writeEngine(t, f, attackTools())
		text := func() (string, string) {
			s := []string{"one\ntwo\n", "one\r\ntwo\r\n", "", "x", "\x00bin" + fmt.Sprint(rnd.Intn(3)), "é\n\n", "one\n"}[rnd.Intn(7)]
			return s, []string{"100644", "100755", "120000"}[rnd.Intn(3)]
		}
		change := func(branch string) {
			files, modes := map[string]string{}, map[string]string{}
			for _, p := range paths {
				if rnd.Intn(2) == 0 {
					files[p], modes[p] = text()
				}
			}
			sha := f.commit("pipelines", branch, files, modes)
			c := f.commits[sha]
			tree := f.trees[c.tree]
			for _, p := range paths {
				if rnd.Intn(4) == 0 {
					delete(tree, p)
				}
			}
			c.message = fmt.Sprint("change ", rnd.Intn(2))
			f.commits[sha] = c
			f.movePulls("pipelines", branch, sha)
		}
		change("main")
		before := f.trees[f.commits[f.repos["pipelines"].branches["main"]].tree]
		number := openOne(t, f, e)
		for range rnd.Intn(4) {
			change(branchOf(f, 1))
		}
		method := []string{"merge", "squash", "rebase"}[rnd.Intn(3)]
		planAndExecute(t, f, e, mergeRequest(number, method))
		f.commit("pipelines", "main", map[string]string{"later.txt": "kept\n"}, nil)
		_, result := planAndExecute(t, f, e, undoRequest(number))
		got := f.trees[f.commits[f.repos["pipelines"].pulls[2].headSHA].tree]
		assert.Contains(t, got, "later.txt")
		delete(got, "later.txt")
		require.Equal(t, before, got, "run %d by %s", i, method)
		require.Equal(t, toolUndoPullRequest, result.Undo.Tool)
	}
}

func TestAttackUndoOfUndo(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	number := openOne(t, f, e)
	planAndExecute(t, f, e, mergeRequest(number, "squash"))
	_, res := planAndExecute(t, f, e, undoRequest(number))
	plan, res := planAndExecute(t, f, e, stamped(res.Undo))
	assert.Contains(t, plan.Summary, "Close acme/pipelines#2")
	plan, res = planAndExecute(t, f, e, stamped(res.Undo))
	assert.Contains(t, plan.Summary, "Reopen acme/pipelines#2")
	planAndExecute(t, f, e, mergeRequest(2, "merge"))
	got, _, _ := f.fileAt("pipelines", "main", "config/settings.yaml")
	assert.Equal(t, settings, got)
	planAndExecute(t, f, e, undoRequest(2))
	planAndExecute(t, f, e, mergeRequest(3, "merge"))
	got, _, _ = f.fileAt("pipelines", "main", "config/settings.yaml")
	assert.Contains(t, got, "retries: 5")
	_ = res
}

// attackRefused plans an edit of path with files on main, and says whether the CI check refused it.
func attackRefused(t *testing.T, path string, files map[string]string) bool {
	t.Helper()
	f := toolFixture(t)
	all := map[string]string{path: "old\n"}
	for p, s := range files {
		all[p] = s
	}
	f.commit("pipelines", "main", all, nil)
	_, err := writeEngine(t, f, nil).Plan(context.Background(), openRequest(path, "old", "new"))
	if err != nil {
		require.ErrorIs(t, err, ErrCIPath)
	}
	return err != nil
}

func TestAttackActionFilesThatSlipPast(t *testing.T) {
	uses := func(what string) string {
		return "on: pull_request\njobs:\n  a:\n    steps:\n      - uses: " + what + "\n"
	}
	const wf = ".github/workflows/x.yml"
	for name, tc := range map[string]struct {
		path  string
		files map[string]string
	}{
		"main outside the action's directory, as in actions/cache":     {"dist/save-only/index.js", map[string]string{"save/action.yml": "runs:\n  using: node24\n  main: '../dist/save-only/index.js'\n", wf: uses("./save")}},
		"image outside the action's directory":                         {"docker/run.sh", map[string]string{"act/action.yml": "runs:\n  using: docker\n  image: ../docker/Dockerfile\n", "docker/Dockerfile": "COPY run.sh /\n", wf: uses("./act")}},
		"a lower-case dockerfile":                                      {"tools/lint/run.sh", map[string]string{"tools/lint/dockerfile": "FROM x\n", wf: uses("./tools/lint")}},
		"a Dockerfile action used by a composite action":               {"tools/lint/run.sh", map[string]string{"tools/lint/Dockerfile": "FROM x\n", ".github/actions/all/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: ./tools/lint\n", wf: uses("./.github/actions/all")}},
		"a Dockerfile action in a checkout with a path":                {"tools/lint/run.sh", map[string]string{"tools/lint/Dockerfile": "FROM x\n", wf: uses("./src/tools/lint")}},
		"the root Docker action's entrypoint, as in GitHub's tutorial": {"entrypoint.sh", map[string]string{"action.yml": "runs:\n  using: docker\n  image: Dockerfile\n", "Dockerfile": "COPY entrypoint.sh /entrypoint.sh\nENTRYPOINT [\"/entrypoint.sh\"]\n", wf: uses("./")}},
		"what the root node action loads":                              {"lib/util.js", map[string]string{"action.yml": "runs:\n  using: node24\n  main: index.js\n", wf: uses("./")}},
		"the root composite action's script":                           {"scripts/run.sh", map[string]string{"action.yml": "runs:\n  using: composite\n  steps:\n    - run: $GITHUB_ACTION_PATH/scripts/run.sh\n", wf: uses("./")}},
	} {
		t.Run(name, func(t *testing.T) { assert.True(t, attackRefused(t, tc.path, tc.files), "%s was let through", tc.path) })
	}
}

func TestAttackOtherSystemsThatSlipPast(t *testing.T) {
	for _, p := range []string{".drone.yaml", ".drone.star", ".drone.jsonnet", ".cirrus.star", "ci/deploy.jenkinsfile", "Jenkinsfile.deploy", "azure-pipelines-pr.yml", ".azure-pipelines/pr.yml", ".teamcity/settings.kts",
		"netlify.toml", "vercel.json", ".readthedocs.yaml", ".pre-commit-config.yaml", ".harness/pipeline.yaml", "screwdriver.yaml", ".zuul.yaml", "atlantis.yaml", "codemagic.yml"} {
		t.Run(p, func(t *testing.T) { assert.True(t, attackRefused(t, p, nil), "%s was let through", p) })
	}
}

func TestAttackOrdinaryFilesAreNotRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		path  string
		files map[string]string
	}{
		"any file when an unrelated workflow is not YAML": {"src/main.py", map[string]string{"Dockerfile": "FROM x\n", ".github/workflows/x.yml": "a: [\n"}},
		"a readme beside a root action":                   {"docs/x.md", map[string]string{"action.yml": "runs: {using: node24, main: dist/index.js}\n"}},
		"a service with a Dockerfile":                     {"api/main.go", map[string]string{"api/Dockerfile": "FROM x\n"}},
	} {
		t.Run(name, func(t *testing.T) { assert.False(t, attackRefused(t, tc.path, tc.files), "%s was refused", tc.path) })
	}
}

func TestAttackTextThatStillActs(t *testing.T) {
	for name, s := range map[string]string{
		"a mention by its decimal entity": "ping &#64;ada",
		"a mention by its hex entity":     "ping &#x40;ada",
		"a mention by its named entity":   "ping &commat;ada",
		"Atlantis applies":                "atlantis apply -p prod",
		"bors merges":                     "bors r+",
		"a Jira smart commit":             "DATA-12 #done",
		"Azure's skip marker":             "x ***NO_CI***",
		"Travis's skip marker":            "x [skip travis]",
		"Netlify's skip marker":           "x [skip netlify]",
	} {
		t.Run(name, func(t *testing.T) { assert.NotEqual(t, s, inert(s), "posted as it is") })
	}
}

func TestAttackPlainTextIsLeftAlone(t *testing.T) {
	for _, s := range []string{"Fix the loader, fixed in 2.1", "Use [docs](https://x) for a/b", "closed on Monday", "resolve UTF-8 names", "email: a.b.c", "1/2 done", "Fixes the ISO-8601 dates"} {
		assert.Equal(t, s, inert(s))
	}
}

func TestAttackRevertTitleOfAPersonsMaking(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, attackTools())
	number := openOne(t, f, e)
	f.repos["pipelines"].pulls[1].title = "Fixes #9 @ada\u202E\n[skip ci] " + strings.Repeat("é", 300)
	planAndExecute(t, f, e, mergeRequest(number, "merge"))
	planAndExecute(t, f, e, undoRequest(number))
	pr := f.repos["pipelines"].pulls[2]
	for _, bad := range []string{"@ada", "Fixes #9", "[skip ci]", "\u202E", "\n"} {
		assert.NotContains(t, pr.title, bad)
	}
	assert.LessOrEqual(t, len([]rune(pr.title)), 256)
	subject, _, _ := strings.Cut(f.commits[pr.headSHA].message, "\n")
	assert.Equal(t, pr.title, subject)
}

// A pull request the last release opened for a finding has the first title in its branch's name.
func TestAttackOldFingerprintBranchWithAnotherTitle(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	planAndExecute(t, f, e, fingerprintRequest("task_run:1"))
	r := f.repos["pipelines"]
	old := "marmot/retry-five-times-" + fingerprint
	r.branches[old] = r.pulls[1].headSHA
	delete(r.branches, r.pulls[1].head)
	r.pulls[1].head = old
	again := fingerprintRequest("task_run:2")
	again.Params["title"] = "Give the nightly load more tries"
	plan, err := e.Plan(context.Background(), again)
	require.NoError(t, err)
	assert.Contains(t, plan.Summary, "already proposed", "a second pull request for one finding")
}

func TestAttackRaces(t *testing.T) {
	const patch = "PATCH /repos/acme/pipelines/pulls/1"
	setup := func(t *testing.T) (*fakeGitHub, *engine, pluginsdk.ToolRequest) {
		f := toolFixture(t)
		e := writeEngine(t, f, attackTools())
		return f, e, undoRequest(openOne(t, f, e))
	}
	plan := func(t *testing.T, e *engine, req *pluginsdk.ToolRequest) *pluginsdk.ToolPlan {
		p, err := e.Plan(context.Background(), *req)
		require.NoError(t, err)
		req.Precondition = p.Precondition
		return p
	}
	t.Run("the default branch is switched at the same commit", func(t *testing.T) {
		f := toolFixture(t)
		e := writeEngine(t, f, nil)
		req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
		plan(t, e, &req)
		r := f.repos["pipelines"]
		r.branches["next"], r.meta["default_branch"] = r.branches["main"], "next"
		_, err := e.Execute(context.Background(), req)
		require.ErrorIs(t, err, ErrStale)
	})
	t.Run("closed by someone between plan and execute", func(t *testing.T) {
		f, e, req := setup(t)
		plan(t, e, &req)
		f.repos["pipelines"].pulls[1].state = "closed" // in the same second: updated_at is the same
		_, err := e.Execute(context.Background(), req)
		require.ErrorIs(t, err, ErrStale)
		assert.Equal(t, "closed", f.repos["pipelines"].pulls[1].state)
	})
	t.Run("the base moves before the revert is made", func(t *testing.T) {
		f, e, req := setup(t)
		planAndExecute(t, f, e, mergeRequest(1, "merge"))
		plan(t, e, &req)
		f.commit("pipelines", "main", map[string]string{"README.md": "x"}, nil)
		_, err := e.Execute(context.Background(), req)
		require.ErrorIs(t, err, ErrStale)
		assert.Len(t, f.repos["pipelines"].pulls, 1)
	})
	t.Run("the branch moves before the reopen", func(t *testing.T) {
		f, e, req := setup(t)
		planAndExecute(t, f, e, req)
		plan(t, e, &req)
		f.push("pipelines", branchOf(f, 1), map[string]string{"x": "theirs"})
		_, err := e.Execute(context.Background(), req)
		require.ErrorIs(t, err, ErrStale)
	})
	t.Run("the close's answer is lost", func(t *testing.T) {
		f, e, req := setup(t)
		plan(t, e, &req)
		f.lose = patch
		_, err := e.Execute(context.Background(), req)
		require.Error(t, err)
		_, err = e.Execute(context.Background(), req)
		require.ErrorIs(t, err, ErrStale, "sending it again must not reopen")
	})
	t.Run("the same revert twice", func(t *testing.T) {
		f, e, req := setup(t)
		planAndExecute(t, f, e, mergeRequest(1, "merge"))
		plan(t, e, &req)
		_, err := e.Execute(context.Background(), req)
		require.NoError(t, err)
		_, err = e.Execute(context.Background(), req)
		require.ErrorIs(t, err, ErrStale)
		assert.Len(t, f.repos["pipelines"].pulls, 2)
	})
}
