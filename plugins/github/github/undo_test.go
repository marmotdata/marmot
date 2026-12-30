package github

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func undoRequest(number int64) pluginsdk.ToolRequest {
	return request(toolUndoPullRequest, map[string]any{"repo": "pipelines", "number": number})
}

func TestFingerprintFindsThePullRequestOfAnotherTitle(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	planAndExecute(t, f, e, fingerprintRequest("task_run:1"))
	again := fingerprintRequest("task_run:2")
	again.Params["title"] = "Give the nightly load more tries"
	plan, _ := planAndExecute(t, f, e, again)
	assert.Contains(t, plan.Summary, "already proposed as #1")
	assert.Len(t, f.repos["pipelines"].pulls, 1)
	f.repos["pipelines"].pulls[1].state = "closed"
	_, err := e.Plan(context.Background(), again)
	require.ErrorContains(t, err, "already proposed and closed")

	// A pull request an earlier release opened has the title in its branch's name.
	f.repos["pipelines"].pulls[1].state, f.repos["pipelines"].pulls[1].head = "open", "marmot/retry-five-times-"+fingerprint
	plan, err = e.Plan(context.Background(), fingerprintRequest("task_run:3"))
	require.NoError(t, err)
	assert.Contains(t, plan.Summary, "already proposed as #1")
}

func TestUndoClosesAnOpenPullRequestAndReopens(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)
	plan, closed := planAndExecute(t, f, e, undoRequest(number))
	assert.Equal(t, "Close acme/pipelines#1, which is not merged, and keep its branch "+branchOf(f, 1), plan.Summary)
	assert.Equal(t, "closed", f.repos["pipelines"].pulls[1].state)
	assert.Contains(t, f.repos["pipelines"].branches, branchOf(f, 1))

	f.push("pipelines", branchOf(f, 1), map[string]string{"x": "someone else's\n"})
	plan, _ = planAndExecute(t, f, e, stamped(closed.Undo))
	assert.Contains(t, plan.Summary, "Reopen acme/pipelines#1, which was closed without merging")
	require.Len(t, plan.Warnings, 1)
	assert.Contains(t, plan.Warnings[0], "changed since")
	assert.Equal(t, "open", f.repos["pipelines"].pulls[1].state)
}

func TestUndoRevertsAMergedPullRequest(t *testing.T) {
	for _, method := range []string{"merge", "squash", "rebase"} {
		t.Run(method, func(t *testing.T) {
			f := toolFixture(t)
			e := writeEngine(t, f, map[string]any{"allow_merge": true, "allow_merge_without_checks": true})
			number := openOne(t, f, e)
			planAndExecute(t, f, e, pushRequest(number, "run.sh", "--env=prod", "--env=dev"))
			planAndExecute(t, f, e, mergeRequest(number, method))
			f.commit("pipelines", "main", map[string]string{"README.md": "# Later\n"}, nil)
			main := f.repos["pipelines"].branches["main"]

			plan, result := planAndExecute(t, f, e, undoRequest(number))
			assert.Contains(t, plan.Summary, "acme/pipelines#1 is already merged, so open a pull request from marmot/revert-1-")
			assert.Contains(t, plan.Summary, "restoring 2 file(s); nothing changes until a person merges it")
			assert.Equal(t, main, f.repos["pipelines"].branches["main"], "a person merges the revert")
			head := f.repos["pipelines"].pulls[2].head
			got, _, _ := f.fileAt("pipelines", head, "config/settings.yaml")
			assert.Equal(t, settings, got)
			got, _, _ = f.fileAt("pipelines", head, "run.sh")
			assert.Contains(t, got, "--env=prod")
			got, _, _ = f.fileAt("pipelines", head, "README.md")
			assert.Equal(t, "# Later\n", got, "later changes stay")
			assert.Equal(t, toolUndoPullRequest, result.Undo.Tool)
			assert.Equal(t, int64(2), result.Undo.Params["number"])

			plan, _ = planAndExecute(t, f, e, undoRequest(number))
			assert.Contains(t, plan.Summary, "already proposed as #2")
		})
	}
}

// A rebase leaves out a commit that was empty, such as one pushed to run CI again, and the revert is still whole.
func TestUndoAfterARebaseThatDroppedAnEmptyCommit(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, map[string]any{"allow_merge": true, "allow_merge_without_checks": true})
	number := openOne(t, f, e)
	planAndExecute(t, f, e, pushRequest(number, "run.sh", "--env=prod", "--env=dev"))
	f.push("pipelines", branchOf(f, 1), nil)
	_, merged := planAndExecute(t, f, e, mergeRequest(number, "rebase"))
	require.NotNil(t, merged.Undo)
	for _, req := range []pluginsdk.ToolRequest{undoRequest(number), stamped(merged.Undo)} {
		plan, err := e.Plan(context.Background(), req)
		require.NoError(t, err)
		assert.Contains(t, plan.Summary, "restoring 2 file(s)")
	}
}

func TestUndoRefusals(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, map[string]any{"allow_merge": true, "allow_merge_without_checks": true})
	number := openOne(t, f, e)
	pr := f.repos["pipelines"].pulls[1]
	branch := pr.head
	for name, set := range map[string]func(){
		"someone's branch":     func() { pr.head = "feature" },
		"a fork's branch":      func() { pr.headRepo = "mallory/pipelines" },
		"the default branch":   func() { pr.head = "main" },
		"a prefix lookalike":   func() { pr.head = "marmotx/a" },
		"someone's and merged": func() { pr.head, pr.merged, pr.state = "feature", true, "closed" },
	} {
		set()
		_, err := e.Plan(context.Background(), undoRequest(number))
		require.ErrorIs(t, err, ErrNotOurs, name)
		assert.Equal(t, codes.PermissionDenied, status.Code(wireError(err)))
		pr.head, pr.headRepo, pr.merged, pr.state = branch, "acme/pipelines", false, "open"
	}

	// Merged between the plan and the close: nothing is done until it is planned again.
	req := undoRequest(number)
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	planAndExecute(t, f, e, mergeRequest(number, "squash"))
	writes := f.writes()
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Equal(t, writes, f.writes())

	f.commit("pipelines", "main", map[string]string{"config/settings.yaml": "retries: 8\n"}, nil)
	_, err = e.Plan(context.Background(), undoRequest(number))
	require.ErrorContains(t, err, "changed again")
}

// revertOf merges a pull request that changes a file from before to after, and plans its undo.
func revertOf(t *testing.T, path, before, after, mode string) (*pluginsdk.ToolPlan, error) {
	t.Helper()
	f := toolFixture(t)
	f.commit("pipelines", "main", map[string]string{path: before}, map[string]string{path: mode})
	e := writeEngine(t, f, map[string]any{"allow_merge": true, "allow_merge_without_checks": true})
	number := openOne(t, f, e)
	f.push("pipelines", branchOf(f, 1), map[string]string{path: after})
	planAndExecute(t, f, e, mergeRequest(number, "squash"))
	return e.Plan(context.Background(), undoRequest(number))
}

func TestARevertShowsAllItDoes(t *testing.T) {
	for name, tc := range map[string]struct{ path, before, after, want string }{
		"a lone carriage return":  {"a.yaml", "a: 1\n# note\r enabled: true\n", "a: 1\n", "line breaks"},
		"a hidden character":      {"a.yaml", "a: 1\u2800\n", "a: 1\n", "U+2800"},
		"a hidden one that moves": {"a.yaml", "image: api\u200B:1\n# note\n", "image: api:1\n# no\u200Bte\n", "U+200B"},
		"a path that reorders":    {"a\u202Etxt.sh", "x\n", "y\n", "may not show"},
		"too long to show":        {"a.txt", strings.Repeat("x", 70<<10) + "\n", "y\n", "over 64 KiB"},
	} {
		_, err := revertOf(t, tc.path, tc.before, tc.after, "100644")
		require.ErrorContains(t, err, tc.want, name)
	}
	plan, err := revertOf(t, "run.bat", "one\r\ntwo\r\n", "one\ntwo\n", "100755")
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "run.bat: mode 100644 -> 100755\n")
	assert.Contains(t, plan.Diff, "-one\n+one^M\n")
	plan, err = revertOf(t, "a.txt", "one", "one\n", "100644")
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "-one\n+one\n\\ No newline at end of file\n")
	plan, err = revertOf(t, "b.bin", "\x00a", "\x00b", "100644")
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "b.bin: not shown as text; ")
}

func TestFilesThatDefineCIAreRefused(t *testing.T) {
	const dockerfile = "FROM scratch\n"
	for name, tc := range map[string]struct {
		path  string
		files map[string]string
	}{
		"dependabot":                    {".github/dependabot.yml", nil},
		"a script beside the workflows": {".github/scripts/x.sh", nil},
		"another CI system":             {".circleci/config.yml", nil},
		"a Jenkinsfile":                 {"deploy/Jenkinsfile", nil},
		"a codespace":                   {".devcontainer/devcontainer.json", nil},
		"an action's manifest":          {"actions/lint/action.yml", nil},
		"an action's code":              {"actions/lint/dist/index.js", map[string]string{"actions/lint/action.yaml": "runs: {using: node24, main: dist/index.js}\n"}},
		"an action with a Dockerfile":   {"tools/lint/run.sh", map[string]string{"tools/lint/Dockerfile": dockerfile, ".github/workflows/x.yml": "jobs:\n  a:\n    steps:\n      - uses: \"./tools/lint/\"\n"}},
		"the root action's code":        {"dist/lib/util.js", map[string]string{"action.yml": "runs:\n  using: node24\n  main: dist/index.js\n"}},
		"the root action's image":       {"Dockerfile", map[string]string{"action.yml": "runs:\n  using: docker\n  image: Dockerfile\n"}},
		"an unreadable root action":     {"src/a.txt", map[string]string{"action.yml": "runs: [\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := toolFixture(t)
			files := map[string]string{tc.path: "old\n"}
			for p, text := range tc.files {
				if p != tc.path || text == "" {
					files[p] = text
				}
			}
			if tc.files[tc.path] != "" {
				files[tc.path] = tc.files[tc.path]
			}
			f.commit("pipelines", "main", files, nil)
			_, err := writeEngine(t, f, nil).Plan(context.Background(), openRequest(tc.path, "old", "new"))
			require.ErrorIs(t, err, ErrCIPath)
			assert.Equal(t, codes.PermissionDenied, status.Code(wireError(err)))
			assert.Contains(t, err.Error(), "tools.allow_ci_changes")
		})
	}

	// A service with a Dockerfile, and a file beside the root action, are ordinary files.
	f := toolFixture(t)
	f.commit("pipelines", "main", map[string]string{"api/Dockerfile": dockerfile, "api/main.go": "old\n", "docs/a.md": "old\n", "action.yml": "runs: {using: node24, main: dist/index.js}\n"}, nil)
	_, err := writeEngine(t, f, nil).Plan(context.Background(), openRequest("api/main.go", "old", "new", "docs/a.md", "old", "new"))
	require.NoError(t, err)
}

// GitHub cuts the list of a very large repository short, and the actions in use are still found.
func TestActionsInAVeryLargeRepository(t *testing.T) {
	f := toolFixture(t)
	f.truncate = true
	f.commit("pipelines", "main", map[string]string{
		".github/workflows/x.yml": "jobs:\n  a:\n    steps:\n      - uses: ./src/save\n",
		"save/action.yml":         "runs:\n  using: composite\n  steps:\n    - uses: ./load\n",
		"load/action.yml":         "runs: {using: node24, main: ../dist/load/index.js}\n",
		"dist/load/index.js":      "old\n", "other/a.js": "old\n",
	}, nil)
	e := writeEngine(t, f, nil)
	_, err := e.Plan(context.Background(), openRequest("dist/load/index.js", "old", "new"))
	require.ErrorIs(t, err, ErrCIPath)
	_, err = e.Plan(context.Background(), openRequest("other/a.js", "old", "new"))
	require.NoError(t, err)
}

func TestInertText(t *testing.T) {
	for in, want := range map[string]string{
		"@ada and @acme/data":         "@\u2060ada and @\u2060acme/data",
		"ok\n/approve\n  /lgtm":       "ok\n/\u2060approve\n  /\u2060lgtm",
		"Closes #5":                   "Closes \u2060#5",
		"FIXED: acme/x#12":            "FIXED: \u2060acme/x#12",
		"resolves https://x/issues/1": "resolves \u2060https://x/issues/1",
		"Fix GH-12":                   "Fix \u2060GH-12",
		"Duplicate of #97":            "Duplicate of \u2060#97",
		"x [skip ci] [no ci]":         "x [\u2060skip ci] [\u2060no ci]",
		"skip-checks: true":           "s\u2060kip-checks: true",
		"Fix utf-8, see #5 and a/b":   "Fix utf-8, see #5 and a/b",
	} {
		assert.Equal(t, want, inert(in))
		assert.Equal(t, want, inert(inert(in)), "once is enough")
		assert.Equal(t, in, asWritten(inert(in)))
	}
}

func TestPostedTextDoesNothing(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	const text = "Closes #5, @ada\n/approve"
	const posted = "Closes \u2060#5, @\u2060ada\n/\u2060approve"
	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	req.Params["title"], req.Params["body"] = "Fixes #7 [skip ci]", text
	_, opened := planAndExecute(t, f, e, req)
	pr := f.repos["pipelines"].pulls[1]
	assert.Equal(t, "Fixes \u2060#7 [\u2060skip ci]", pr.title)
	assert.True(t, strings.HasPrefix(pr.body, posted), pr.body)
	assert.True(t, strings.HasPrefix(f.commits[pr.headSHA].message, pr.title+"\n\n"))
	number := opened.Undo.Params["number"].(int64)

	push := pushRequest(number, "run.sh", "--env=prod", "--env=dev")
	push.Params["message"] = "Fixes #8"
	planAndExecute(t, f, e, push)
	assert.True(t, strings.HasPrefix(f.commits[pr.headSHA].message, "Fixes \u2060#8\n"))

	_, commented := planAndExecute(t, f, e, request(toolComment, map[string]any{"repo": "pipelines", "number": number, "body": text}))
	assert.True(t, strings.HasPrefix(f.comments[commented.Undo.Params["comment_id"].(int64)].body, posted))
	_, deleted := planAndExecute(t, f, e, stamped(commented.Undo))
	assert.Equal(t, text, deleted.Undo.Params["body"], "as it was asked for")
	planAndExecute(t, f, e, stamped(deleted.Undo))

	_, reviewed := planAndExecute(t, f, e, reviewRequest(number, "COMMENT", text, "config/settings.yaml", int64(1), text))
	rv := f.reviews[reviewed.Undo.Params["review_id"].(int64)]
	assert.True(t, strings.HasPrefix(rv.body, posted))
	assert.True(t, strings.HasPrefix(rv.comments[0]["body"].(string), posted))
	_, withdrawn := planAndExecute(t, f, e, stamped(reviewed.Undo))
	assert.Equal(t, text, withdrawn.Undo.Params["body"])
	assert.Equal(t, text, withdrawn.Undo.Params["comment_body_1"])

	_, err := e.Plan(context.Background(), reviewRequest(number, "COMMENT", "x", "config/settings.yaml", int64(1), "```suggestion\nschedule: \"@daily\"\n```"))
	require.ErrorContains(t, err, "suggested change")

	_, issue := planAndExecute(t, f, e, request(toolOpenIssue, map[string]any{"repo": "pipelines", "title": "Fixes #1", "body": text}))
	is := f.issueByNumber(f.repos["pipelines"], int(issue.Undo.Params["number"].(int64)))
	assert.Equal(t, "Fixes \u2060#1", is["title"])
	assert.True(t, strings.HasPrefix(is["body"].(string), posted))
}

func TestAFailedProposalLeavesOnlyWhatIsOthers(t *testing.T) {
	const refs, pulls = "POST /repos/acme/pipelines/git/refs", "POST /repos/acme/pipelines/pulls"
	for name, tc := range map[string]struct {
		set  func(f *fakeGitHub, branch string)
		want string
		kept bool
	}{
		"the branch's answer is lost":       {func(f *fakeGitHub, _ string) { f.lose = refs }, "creating branch", false},
		"the pull request's answer is lost": {func(f *fakeGitHub, _ string) { f.lose = pulls }, "opened all the same", true},
		"someone pushed to it": {func(f *fakeGitHub, branch string) {
			f.failPulls = true
			f.before = map[string]func(){pulls: func() { f.commit("pipelines", branch, map[string]string{"theirs": "x"}, nil) }}
		}, "holds other commits", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := toolFixture(t)
			e := writeEngine(t, f, nil)
			req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
			plan, err := e.Plan(context.Background(), req)
			require.NoError(t, err)
			branch := strings.TrimPrefix(plan.Target, "acme/pipelines:")
			tc.set(f, branch)
			req.Precondition = plan.Precondition
			_, err = e.Execute(context.Background(), req)
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, tc.kept, len(f.repos["pipelines"].branches) == 2)
		})
	}
}
