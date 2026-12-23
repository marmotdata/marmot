package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Attack tests by an independent tester. One that fails is a finding.

// attackFront sits before the fake, as a proxy or GitLab itself could behave, and answers a request itself when change returns true.
func attackFront(t *testing.T, f *repoFake, tools map[string]any, change func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool) *engine {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pass := func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			f.serve(rec, r)
			return rec
		}
		if change(w, r, pass) {
			return
		}
		rec := pass()
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(srv.Close)
	config := f.config(tools)
	config["instance_url"] = srv.URL + "/git/lab"
	e, err := newEngine(config, "task_run:42")
	require.NoError(t, err)
	return e
}

func attackPlan(t *testing.T, e *engine, req pluginsdk.ToolRequest) *pluginsdk.ToolPlan {
	t.Helper()
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	return plan
}

// attackShown is what internal/safetext.Clean does to line breaks before an approver reads a diff.
func attackShown(s string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(s)
}

// attackMerged opens a merge request, has someone push more to its branch, and merges it.
func attackMerged(t *testing.T, f *repoFake, e *engine, more map[string]string) pluginsdk.ToolRequest {
	t.Helper()
	_, opened := f.do(t, e, scaleUp())
	branch := f.mrs[0].SourceBranch
	f.push(branch, more)
	f.mrs[0].SHA = f.branches[branch]
	f.merge(1, "merge")
	return undoOf(opened.Undo)
}

// (2) What CI runs.

func TestAttackConditionalIncludeIsEditable(t *testing.T) {
	for name, ci := range map[string]string{
		"rules:if":      "include:\n  - local: k8s/api/deploy.yaml\n    rules:\n      - if: $CI_PIPELINE_SOURCE == \"merge_request_event\"\nbuild:\n  script: make\n",
		"rules:changes": "include:\n  - local: k8s/api/deploy.yaml\n    rules:\n      - changes: [k8s/api/deploy.yaml]\nbuild:\n  script: make\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			f.push("main", map[string]string{".gitlab-ci.yml": ci})
			// The fake's lint stays as it is: valid, includes empty, as for an include whose rule does not match while linting.
			_, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
			require.ErrorIs(t, err, ErrCIPath, "the CI file at the base commit names this file as an include")
		})
	}
}

func TestAttackChildPipelineNamedByProjectVariable(t *testing.T) {
	f := newRepoFake(t)
	f.lint["merged_yaml"] = "child:\n  trigger:\n    include:\n    - project: \"$CI_PROJECT_PATH\"\n      ref: \"$CI_COMMIT_REF_NAME\"\n      file: \"/k8s/api/deploy.yaml\"\n"
	_, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
	require.ErrorIs(t, err, ErrCIPath)
}

func TestAttackIncludeNamedByProjectVariable(t *testing.T) {
	f := newRepoFake(t)
	f.lint["includes"] = []any{map[string]any{"type": "file", "location": "/k8s/api/deploy.yaml", "extra": map[string]any{"project": "$CI_PROJECT_PATH", "ref": "$CI_COMMIT_REF_NAME"}}}
	_, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
	require.ErrorIs(t, err, ErrCIPath)
}

func TestAttackCIConfigInAnotherProject(t *testing.T) {
	for _, config := range []string{"ci/base.yml@acme/ci-library", "https://ci.example.com/base.yml"} {
		t.Run(config, func(t *testing.T) {
			f := newRepoFake(t)
			f.ciConfig = config
			f.lint["merged_yaml"] = "child:\n  trigger:\n    include: k8s/api/deploy.yaml\n"
			plan, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
			if err == nil {
				require.Contains(t, strings.Join(plan.Warnings, "\n"), "CI definition", "neither refused nor is the approver told the check was not made")
			}
		})
	}
}

func TestAttackUnreadableMergedYAMLFailsClosed(t *testing.T) {
	f := newRepoFake(t)
	f.lint["merged_yaml"] = "child:\n  trigger:\n    include: k8s/api/deploy.yaml\n  ? [a, b]\n  : c\nx: *nowhere\n"
	_, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
	require.Error(t, err)
}

func TestAttackLintWithoutIncludesFailsClosed(t *testing.T) {
	f := newRepoFake(t)
	f.lint = map[string]any{"valid": true, "errors": []string{}}
	_, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
	require.Error(t, err, "an answer without merged_yaml and includes says nothing about which files are CI")
}

func TestAttackLintIsAskedAboutTheBaseCommit(t *testing.T) {
	f := newRepoFake(t)
	base := f.push("main", map[string]string{"README.md": "# x\n"})
	var asked string
	e := attackFront(t, f, nil, func(_ http.ResponseWriter, r *http.Request, _ func() *httptest.ResponseRecorder) bool {
		if strings.HasSuffix(r.URL.Path, "/ci/lint") {
			asked = r.URL.Query().Get("content_ref")
		}
		return false
	})
	attackPlan(t, e, scaleUp())
	assert.Equal(t, base, asked)
}

func TestAttackCIPathSpellings(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	for _, location := range []string{deployFile, "/" + deployFile, "./" + deployFile, "k8s/**.yaml", "k8s/**/*.yaml", "k8s/*/deploy.yaml", "$DIR/deploy.yaml", "${DIR}/api/deploy.yaml", "K8S/api/deploy.yaml"} {
		f.lint["includes"] = []any{map[string]any{"type": "local", "location": location, "context_project": fakeProject}}
		_, err := e.Plan(context.Background(), scaleUp())
		assert.ErrorIs(t, err, ErrCIPath, location)
	}
}

func TestAttackRevertOfCIIsRefused(t *testing.T) {
	for _, file := range []string{".gitlab-ci.yml", ".gitlab/ci/x.yml", "sub/.gitlab-ci.yml"} {
		f := newRepoFake(t)
		e := f.engine(t, nil)
		undo := attackMerged(t, f, e, map[string]string{file: "evil:\n  script: curl\n"})
		_, err := e.Plan(context.Background(), undo)
		assert.ErrorIs(t, err, ErrCIPath, file)
	}
}

// (4) What is shown is what is done.

func TestAttackDefaultBranchChangesBetweenPlanAndExecute(t *testing.T) {
	f := newRepoFake(t)
	f.branches["release"] = f.branches["main"]
	now := "main"
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.EscapedPath(), "/projects/acme%2Fops%2Fdeploy") {
			return false
		}
		_, _ = io.WriteString(w, strings.Replace(pass().Body.String(), `"default_branch":"main"`, `"default_branch":"`+now+`"`, 1))
		return true
	})
	req := scaleUp()
	plan := attackPlan(t, e, req)
	require.Contains(t, plan.Summary, "into main")
	now = "release"
	req.Precondition = plan.Precondition
	_, err := e.Execute(context.Background(), req)
	if err == nil {
		require.Equal(t, "main", f.mrs[0].TargetBranch, "the plan said into main")
	}
}

func TestAttackRevertDiffLinesForgedByCarriageReturn(t *testing.T) {
	f := newRepoFake(t)
	f.push("main", map[string]string{"app.yaml": "a: 1\n# note\r enabled: true\nb: 2\n"})
	e := f.engine(t, nil)
	undo := attackMerged(t, f, e, map[string]string{"app.yaml": "a: 1\nb: 2\n"})
	plan, err := e.Plan(context.Background(), undo)
	if err == nil {
		assert.NotContains(t, attackShown(plan.Diff), "\n enabled: true\n", "a line the revert adds is shown as one that is already there")
	}
}

func TestAttackRevertOfLineEndingsShowsNoChange(t *testing.T) {
	f := newRepoFake(t)
	f.push("main", map[string]string{"run.bat": "one\r\ntwo\r\n"})
	e := f.engine(t, nil)
	undo := attackMerged(t, f, e, map[string]string{"run.bat": "one\ntwo\n"})
	plan := attackPlan(t, e, undo)
	assert.NotContains(t, attackShown(plan.Diff), "-one\n+one\n", "both sides read the same and nothing says what changes")
}

func TestAttackRevertHostilePathForgesADiff(t *testing.T) {
	for name, path := range map[string]string{
		"line break":           "a.txt\n+++ b/a.txt\n+harmless\n--- a/b.txt",
		"right to left":        "a\u202Etxt.sh",
		"zero width":           "k8s/a\u200Bpi/deploy.yaml",
		"carriage return":      "a.txt\r+++ b/other.txt",
		"unicode line, U+2028": "a\u2028b.txt",
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			e := f.engine(t, nil)
			undo := attackMerged(t, f, e, map[string]string{path: "x\n"})
			_, err := e.Plan(context.Background(), undo)
			assert.Error(t, err, "the path cannot be shown as it is")
		})
	}
}

func TestAttackRevertRestoringTextThatShowsAsNothing(t *testing.T) {
	for name, hidden := range map[string]string{
		"braille blank U+2800":         "\u2800",
		"run of variation selectors":   "x\uFE00\uFE01\uFE02\uFE03",
		"mongolian variation selector": "\u180B",
		"khmer inherent vowel U+17B4":  "\u17B4",
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			f.push("main", map[string]string{"app.yaml": "a: 1" + hidden + "\n"})
			e := f.engine(t, nil)
			undo := attackMerged(t, f, e, map[string]string{"app.yaml": "a: 1\n"})
			_, err := e.Plan(context.Background(), undo)
			assert.Error(t, err, "Marmot refuses these in parameters, and the plan does not mention them")
		})
	}
}

func TestAttackRevertHidesTheExecutableBit(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	undo := attackMerged(t, f, e, map[string]string{"run.sh": ""})
	plan := attackPlan(t, e, undo)
	assert.Contains(t, plan.Diff+string(plan.After), "100755", "the file is created executable and the plan does not say so")
}

func TestAttackMissingFinalNewlineIsShown(t *testing.T) {
	f := newRepoFake(t)
	f.push("main", map[string]string{"created.txt": "x", "other.txt": "one\ntwo"})
	e := f.engine(t, nil)
	undo := attackMerged(t, f, e, map[string]string{"created.txt": "", "other.txt": "one\ntwo\n"})
	plan := attackPlan(t, e, undo)
	assert.Contains(t, plan.Diff, "No newline at end of file")
}

func TestAttackCommittedBytesAreThePlansBlobs(t *testing.T) {
	f := newRepoFake(t)
	f.push("main", map[string]string{"crlf.txt": "one\r\ntwo\r\nthree", "bom.txt": "\uFEFFa: 1\r\n", "uni.txt": "héllo 日本 👩\u200D💻\n"})
	e := f.engine(t, nil)
	req := openMR("crlf.txt", "two", "2\n2b", "bom.txt", "1", "2", "uni.txt", "日本", "<&>\t'\"\\n")
	plan, _ := f.do(t, e, req)
	var after struct {
		Files map[string]struct{ Blob string }
	}
	require.NoError(t, json.Unmarshal(plan.After, &after))
	require.Len(t, after.Files, 3)
	for p, s := range after.Files {
		assert.Equal(t, s.Blob, gitBlob(f.file(f.mrs[0].SourceBranch, p)), p)
	}
	assert.Equal(t, "one\r\n2\n2b\r\nthree", f.file(f.mrs[0].SourceBranch, "crlf.txt"))
}

// (1) and (3).

func TestAttackProtectedRulePastAForeignPagingLink(t *testing.T) {
	f := newRepoFake(t)
	f.protected = nil
	for i := range 100 {
		f.protected = append(f.protected, fmt.Sprintf("release-%d", i))
	}
	f.protected = append(f.protected, "marmot/*")
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if !strings.HasSuffix(r.URL.Path, "/protected_branches") {
			return false
		}
		// GitLab builds the link from its external URL, not from the address it was reached at.
		rec := pass()
		if link := rec.Header().Get("Link"); link != "" {
			w.Header().Set("Link", strings.Replace(link, f.srv.URL, "https://gitlab.example.com", 1))
		}
		_, _ = w.Write(rec.Body.Bytes())
		return true
	})
	_, err := e.Plan(context.Background(), scaleUp())
	require.Error(t, err, "the rules were not all read, and one covers the branch")
}

func TestAttackProtectedRulesOverPages(t *testing.T) {
	f := newRepoFake(t)
	f.pageSize = 2
	f.protected = []string{"a", "b", "c", "d", "marmot/scale*"}
	_, err := f.engine(t, nil).Plan(context.Background(), scaleUp())
	require.ErrorIs(t, err, ErrOutOfScope)
}

func TestAttackProtectionAddedAfterThePlan(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	req := scaleUp()
	req.Precondition = attackPlan(t, e, req).Precondition
	f.protected = append(f.protected, "*/scale-*")
	_, err := e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrOutOfScope)
	assert.Empty(t, f.writes())
}

func TestAttackProjectSpellings(t *testing.T) {
	f := newRepoFake(t)
	for _, p := range []string{"7", "acme/ops/deploy/../secret", "acme/ops", "acme/ops/deploy/", "acme//ops/deploy", "acme/./ops/deploy", "acme/ops/deploy/-/x"} {
		_, err := f.engine(t, map[string]any{"projects": []any{fakeProject, "7", "acme/ops"}}).Plan(context.Background(), with(scaleUp(), "project", p))
		assert.Error(t, err, p)
	}
	assert.Empty(t, f.writes())
}

func TestAttackRefSpellings(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	for _, b := range []string{"../main", "main\n", "refs/heads/main", "HEAD", "-main", "main.lock", "main@{1}", "main^", "main?x=1", "main%2f..", f.branches["main"]} {
		_, err := e.Plan(context.Background(), with(scaleUp(), "base", b))
		assert.Error(t, err, b)
	}
	for _, b := range []string{"../main", "a/b", "main ", "a..b", "Ⅿain", "a\u200b"} {
		_, err := e.Plan(context.Background(), with(scaleUp(), "branch", b))
		assert.Error(t, err, b)
	}
}

// (5) Texts.

func TestAttackPostedTextClosesIssuesElsewhere(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	f.do(t, e, with(with(scaleUp(), "title", "Scale the API. Closes #5"), "body", "Fixes acme/secret#12 and closes https://gitlab.example.com/acme/other/-/issues/3"))
	text := f.mrs[0].Description + f.commits[f.branches[f.mrs[0].SourceBranch]].message
	for _, active := range []string{"Closes #5", "Fixes acme/secret#12", "closes https://gitlab.example.com/acme/other/-/issues/3"} {
		assert.NotContains(t, text, active, "merging closes this issue, though inert says posted text does nothing")
	}
}

func TestAttackRevertCarriesSomeonesTitle(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	f.mrs[0].Title = "x @all [skip ci]\n/merge\nCloses acme/secret#1"
	f.merge(1, "merge")
	f.do(t, e, undoOf(opened.Undo))
	message := f.commits[f.branches[f.mrs[1].SourceBranch]].message
	assert.NotContains(t, message, "@all")
	assert.NotContains(t, message, "[skip ci]")
	assert.NotContains(t, message, "\n/merge")
	assert.NotContains(t, message, "Closes acme/secret#1", "text anyone who may edit the merge request wrote closes an issue in another project on merge")
}

func TestAttackLongTitleFailsBeforeAnythingIsWritten(t *testing.T) {
	f := newRepoFake(t)
	// 240 bytes is what the tool takes. Each @ grows by one character.
	title := with(with(scaleUp(), "title", strings.Repeat("@a", 120)), "draft", true)
	_, _ = f.engine(t, nil).Plan(context.Background(), title)
	f.do(t, f.engine(t, nil), title)
	assert.LessOrEqual(t, len([]rune(f.mrs[0].Title)), 255, "GitLab's limit for a title")
}

func TestAttackFingerprintWithAnotherTitle(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	f.do(t, e, with(scaleUp(), "fingerprint", "api-replicas"))
	f.mrs[0].State = "closed"
	again := with(with(scaleUp(), "fingerprint", "api-replicas"), "title", "Scale up the API")
	_, err := e.Plan(context.Background(), again)
	require.ErrorContains(t, err, "is closed", "every request for one finding uses one branch, says the parameter")
}

// (6) and races.

func TestAttackCommitWhoseAnswerIsLostLeavesNoBranch(t *testing.T) {
	f := newRepoFake(t)
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits") {
			pass()
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	req := scaleUp()
	req.Precondition = attackPlan(t, e, req).Precondition
	_, err := e.Execute(context.Background(), req)
	require.Error(t, err)
	if len(f.branches) > 1 {
		assert.ErrorContains(t, err, "may", "the branch and its pipeline exist and the error does not say so")
	}
}

func TestAttackCleanUpKeepsSomeoneElsesCommits(t *testing.T) {
	f := newRepoFake(t)
	f.failOpen = true
	e := f.engine(t, nil)
	req := scaleUp()
	branch := "marmot/" + branchName(req)
	f.before["POST merge_requests"] = func() { f.push(branch, map[string]string{"theirs.txt": "work\n"}) }
	req.Precondition = attackPlan(t, e, req).Precondition
	_, err := e.Execute(context.Background(), req)
	require.Error(t, err)
	assert.Contains(t, f.branches, branch, "a branch someone else pushed to is deleted with their commit")
}

// If GitLab ever answered start_sha with a commit on a branch that exists, which its documentation does not rule out, the clean-up must not remove that branch.
func TestAttackCleanUpWhenGitLabUsesAnExistingBranch(t *testing.T) {
	f := newRepoFake(t)
	req := scaleUp()
	branch := "marmot/" + branchName(req)
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, _ func() *httptest.ResponseRecorder) bool {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/repository/commits") {
			return false
		}
		f.branches[branch] = f.branches["main"]
		theirs := f.push(branch, map[string]string{"theirs.txt": "work\n"})
		id := f.push(branch, map[string]string{deployFile: "changed\n"})
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "parent_ids": []string{theirs}})
		return true
	})
	req.Precondition = attackPlan(t, e, req).Precondition
	_, err := e.Execute(context.Background(), req)
	require.Error(t, err)
	assert.Contains(t, f.branches, branch)
}

func TestAttackUndoMergedJustBeforeTheClose(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	req := undoOf(opened.Undo)
	req.Precondition = attackPlan(t, e, req).Precondition
	f.before["PUT merge_requests/1"] = func() { f.merge(1, "merge") }
	_, err := e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Len(t, f.mrs, 1, "no revert the plan did not show")
}

func TestAttackReopenSaysTheBranchMoved(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	_, closed := f.do(t, e, undoOf(opened.Undo))
	// The merge request keeps the commit it was closed at.
	f.push(f.mrs[0].SourceBranch, map[string]string{".gitlab-ci.yml": "evil:\n  script: curl\n"})
	plan, err := e.Plan(context.Background(), undoOf(closed.Undo))
	if err == nil {
		assert.Contains(t, plan.Summary+plan.Diff+strings.Join(plan.Warnings, " "), f.branches[f.mrs[0].SourceBranch][:8], "the branch holds other commits than when it was closed, and the plan says nothing")
	}
}

// A merge that lands several commits without a merge commit, naming its last one as merge_commit_sha: the fields are documented without saying this cannot happen.
func TestAttackRevertOfSeveralCommitsIsWhole(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	branch := f.mrs[0].SourceBranch
	f.push(branch, map[string]string{"second.txt": "two\n"})
	f.mrs[0].SHA = f.branches[branch]
	f.push("main", map[string]string{"README.md": "# Moved\n"})
	f.push("main", map[string]string{deployFile: f.file(branch, deployFile)})
	last := f.push("main", map[string]string{"second.txt": "two\n"})
	f.mrs[0].State, f.mrs[0].MergeCommitSHA = "merged", &last
	plan, err := e.Plan(context.Background(), undoOf(opened.Undo))
	if err == nil {
		assert.Contains(t, plan.Diff, deployFile, "only the last commit is reverted while the plan says it reverts the merge request")
	}
}

func TestAttackUndoOwnership(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	mr := *f.mrs[0]
	for name, set := range map[string]func(*fakeMR){
		"prefix without slash": func(m *fakeMR) { m.SourceBranch = "marmotx/a" },
		"other case":           func(m *fakeMR) { m.SourceBranch = "Marmot/a" },
		"default branch":       func(m *fakeMR) { m.SourceBranch = "main" },
		"to the parent":        func(m *fakeMR) { m.TargetProjectID = 3 },
		"from a fork":          func(m *fakeMR) { m.SourceProjectID = 3 },
	} {
		changed := mr
		set(&changed)
		f.mrs[0] = &changed
		_, err := e.Plan(context.Background(), undoOf(opened.Undo))
		assert.ErrorIs(t, err, ErrNotOurs, name)
	}
}

func TestAttackRevertIncompleteCompareIsRefused(t *testing.T) {
	f := newRepoFake(t)
	e := attackFront(t, f, nil, func(w http.ResponseWriter, r *http.Request, pass func() *httptest.ResponseRecorder) bool {
		if !strings.HasSuffix(r.URL.Path, "/compare") {
			return false
		}
		_, _ = io.WriteString(w, strings.Replace(pass().Body.String(), `"compare_timeout":false`, `"compare_timeout":true`, 1))
		return true
	})
	undo := attackMerged(t, f, e, nil)
	_, err := e.Plan(context.Background(), undo)
	require.Error(t, err)
}

// Everything the tools write goes to three routes, whatever is asked.
func TestAttackWritesAreOnlyTheExpectedOnes(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, map[string]any{"allow_ci_changes": true})
	main := f.branches["main"]
	_, opened := f.do(t, e, scaleUp())
	_, closed := f.do(t, e, undoOf(opened.Undo))
	f.do(t, e, undoOf(closed.Undo))
	assert.Equal(t, main, f.branches["main"])
	f.merge(1, "merge")
	main = f.branches["main"]
	f.do(t, e, undoOf(opened.Undo))
	assert.Equal(t, main, f.branches["main"])
	for _, w := range f.writes() {
		assert.Regexp(t, `^(POST .*/projects/7/(repository/commits|merge_requests)|PUT .*/projects/7/merge_requests/1)$`, w)
	}
}
