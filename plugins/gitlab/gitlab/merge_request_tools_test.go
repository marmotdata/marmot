package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

const deployFile = "k8s/api/deploy.yaml"

func openMR(edits ...string) pluginsdk.ToolRequest {
	params := map[string]any{"project": fakeProject, "title": "Scale the API"}
	for i := 0; i+2 < len(edits); i += 3 {
		n := i/3 + 1
		params[fmt.Sprintf("path_%d", n)], params[fmt.Sprintf("old_%d", n)], params[fmt.Sprintf("new_%d", n)] = edits[i], edits[i+1], edits[i+2]
	}
	return pluginsdk.ToolRequest{Tool: toolOpenMR, Params: params, Identity: "user:ada", Origin: "task_run:42"}
}

func scaleUp() pluginsdk.ToolRequest { return openMR(deployFile, "replicas: 2", "replicas: 3") }

func with(req pluginsdk.ToolRequest, name string, v any) pluginsdk.ToolRequest {
	req.Params[name] = v
	return req
}

func undoOf(r *pluginsdk.ToolRequest) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: r.Tool, Params: r.Params, Identity: "user:ada", Origin: "task_run:42"}
}

// do plans, checks the plan wrote nothing, and executes it.
func (f *repoFake) do(t *testing.T, e *engine, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	before := len(f.writes())
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, f.writes(), before, "a plan writes nothing")
	req.Precondition = plan.Precondition
	result, err := e.Execute(context.Background(), req)
	require.NoError(t, err)
	return plan, result
}

func (f *repoFake) refused(t *testing.T, e *engine, req pluginsdk.ToolRequest, code codes.Code, text string) {
	t.Helper()
	_, err := e.Plan(context.Background(), req)
	require.ErrorContains(t, err, text)
	assert.Equal(t, code, codeOf(err), "%v", err)
	assert.Empty(t, f.writes())
}

func TestOpenMergeRequest(t *testing.T) {
	f := newRepoFake(t)
	main := f.branches["main"]
	req := openMR(deployFile, "replicas: 2", "replicas: 3", "run.sh", "--env=prod", "--env=dev")
	plan, result := f.do(t, f.engine(t, nil), with(req, "body", "Traffic doubled, @ada\n/merge\n  /approve"))

	assert.Equal(t, "main@"+main, plan.Precondition, "bound to the base branch and its commit")
	assert.Contains(t, plan.Diff, "--- a/k8s/api/deploy.yaml\n+++ b/k8s/api/deploy.yaml\n@@ -1,4 +1,4 @@\n kind: Deployment\n spec:\n-  replicas: 2\n+  replicas: 3\n   image: api:1.4.1\n")
	assert.Contains(t, plan.Diff, "-exec app --env=prod\n+exec app --env=dev\n")
	require.Len(t, f.mrs, 1)
	mr := f.mrs[0]
	assert.True(t, strings.HasPrefix(mr.SourceBranch, "marmot/scale-the-api-"), mr.SourceBranch)
	assert.Equal(t, "main", mr.TargetBranch)
	assert.Contains(t, mr.Description, "@\u2060ada\n/\u2060merge\n  /\u2060approve", "nobody is notified and nothing is merged")
	assert.Equal(t, main, f.branches["main"], "the default branch never moves")
	commit := f.commits[f.branches[mr.SourceBranch]]
	assert.Equal(t, []string{main}, commit.parents)
	assert.Equal(t, "Scale the API\n\nMarmot-Origin: task_run:42\nMarmot-Actor: user:ada\n", commit.message)
	assert.Equal(t, fakeFile{"#!/bin/sh\nexec app --env=dev\n", "100755"}, commit.files["run.sh"], "the mode is kept")
	assert.Equal(t, f.commits[main].files["README.md"], commit.files["README.md"])
	assert.Equal(t, toolUndoMR, result.Undo.Tool)
	assert.Contains(t, string(result.After), `"iid":1`)

	req.Precondition = plan.Precondition
	_, err := f.engine(t, nil).Execute(context.Background(), req)
	require.ErrorContains(t, err, "already exists", "the same request opens one merge request")
	assert.Len(t, f.mrs, 1)
}

func TestOpenMergeRequestIsBoundToTheBaseCommit(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	req := scaleUp()
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	planned := f.branches["main"]
	f.push("main", map[string]string{"README.md": "# New\n"})
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Empty(t, f.writes())

	// A push that lands after the last check does not get into the commit.
	f.branches["main"] = planned
	f.before["POST repository/commits"] = func() { f.push("main", map[string]string{deployFile: "replicas: 2\nevil: true\n"}) }
	_, err = e.Execute(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{planned}, f.commits[f.mrs[0].SHA].parents)
	assert.NotContains(t, f.file(f.mrs[0].SourceBranch, deployFile), "evil")
}

func TestOpenMergeRequestNeverMovesAnExistingBranch(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	req := scaleUp()
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	branch := "marmot/" + branchName(req)
	f.before["POST repository/commits"] = func() { f.branches[branch] = f.branches["main"] }
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorContains(t, err, "already exists")
	assert.Equal(t, f.branches["main"], f.branches[branch], "someone else's branch is left as it was")
}

func TestOpenMergeRequestRemovesItsBranchWhenItFails(t *testing.T) {
	for name, set := range map[string]func(*repoFake){
		"the merge request is refused": func(f *repoFake) { f.failOpen = true },
		"GitLab stores other content":  func(f *repoFake) { f.store = func(_, c string) string { return lfsPointer + "v1\n" } },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			set(f)
			e := f.engine(t, nil)
			req := scaleUp()
			plan, err := e.Plan(context.Background(), req)
			require.NoError(t, err)
			req.Precondition = plan.Precondition
			_, err = e.Execute(context.Background(), req)
			require.Error(t, err)
			assert.Len(t, f.branches, 1)
			assert.Empty(t, f.mrs)
		})
	}
}

func TestOpenMergeRequestRefusals(t *testing.T) {
	long := strings.Repeat("x", 1000)
	for name, tc := range map[string]struct {
		req   pluginsdk.ToolRequest
		tools map[string]any
		set   func(*repoFake)
		code  codes.Code
		text  string
	}{
		"parent directory":        {req: openMR("../other/x", "a", "b"), code: codes.InvalidArgument, text: "not a plain path"},
		"parent in the middle":    {req: openMR("k8s/../run.sh", "a", "b"), code: codes.InvalidArgument, text: "not a plain path"},
		"absolute":                {req: openMR("/etc/passwd", "a", "b"), code: codes.InvalidArgument, text: "not a plain path"},
		"git directory":           {req: openMR(".GIT/config", "a", "b"), code: codes.InvalidArgument, text: "not a plain path"},
		"symbolic link":           {req: openMR("link.yaml", "api", "web"), code: codes.Unknown, text: "symbolic link"},
		"through a symbolic link": {req: openMR("linked/api/deploy.yaml", "2", "3"), code: codes.Unknown, text: "not a directory"},
		"submodule":               {req: openMR("module", "a", "b"), code: codes.Unknown, text: "submodule"},
		"binary":                  {req: openMR("logo.png", "PNG", "GIF"), code: codes.Unknown, text: "binary"},
		"not UTF-8":               {req: openMR("latin1.txt", "one", "two"), code: codes.Unknown, text: "not stored as UTF-8"},
		"CI file":                 {req: openMR(".gitlab-ci.yml", "make", "curl"), code: codes.PermissionDenied, text: "CI definition"},
		"CI file in another case": {req: openMR(".GitLab-CI.yml", "make", "curl"), code: codes.PermissionDenied, text: "CI definition"},
		"agent configuration":     {req: openMR(".gitlab/agents/prod/config.yaml", "a", "b"), code: codes.PermissionDenied, text: "CI definition"},
		"project's own CI file":   {req: openMR("k8s/web/deploy.yaml", "1", "2"), set: func(f *repoFake) { f.ciConfig = "k8s/web/deploy.yaml" }, code: codes.PermissionDenied, text: "CI definition"},
		"included by the CI file": {req: scaleUp(), set: func(f *repoFake) {
			f.lint["includes"] = []any{map[string]any{"type": "local", "location": deployFile, "context_project": fakeProject}}
		}, code: codes.PermissionDenied, text: "CI definition"},
		"child pipeline": {req: scaleUp(), set: func(f *repoFake) {
			f.lint["merged_yaml"] = "child:\n  trigger:\n    include:\n      - local: /k8s/**/*.yaml\n"
		}, code: codes.PermissionDenied, text: "CI definition"},
		"CI file GitLab rejects": {req: scaleUp(), set: func(f *repoFake) { f.lint["valid"] = false }, code: codes.PermissionDenied, text: "invalid"},
		"text not found":         {req: openMR(deployFile, "replicas: 9", "x"), code: codes.Unknown, text: "occurs 0 times"},
		"hidden character":       {req: openMR(deployFile, "replicas: 2", "replicas: 3 \u3164"), code: codes.Unknown, text: "U+3164"},
		"too long a diff": {req: openMR("README.md", "# Deploy", "# Deployment"), set: func(f *repoFake) {
			f.push("main", map[string]string{"README.md": "# Deploy" + strings.Repeat(long, 50) + "\n"})
		}, code: codes.Unknown, text: "over 64 KiB"},
		"too many edits":           {req: openMR(deployFile, "2", "3", "run.sh", "prod", "dev"), tools: map[string]any{"max_edits": 1}, code: codes.Unknown, text: "max_edits of 1"},
		"too many files":           {req: openMR(deployFile, "2", "3", "run.sh", "prod", "dev"), tools: map[string]any{"max_files": 1}, code: codes.Unknown, text: "max_files of 1"},
		"too large a file":         {req: scaleUp(), tools: map[string]any{"max_file_bytes": 10}, code: codes.Unknown, text: "max_file_bytes of 10"},
		"protected branch pattern": {req: scaleUp(), set: func(f *repoFake) { f.protected = []string{"main", "mar*"} }, code: codes.PermissionDenied, text: "protected"},
		"moved project":            {req: scaleUp(), set: func(f *repoFake) { f.path = "acme/secret/deploy" }, code: codes.PermissionDenied, text: "another project"},
		"project not allowed":      {req: scaleUp(), tools: map[string]any{"projects": []any{"acme/x"}}, code: codes.PermissionDenied, text: "tools.projects"},
		"base that does not exist": {req: with(scaleUp(), "base", "nope"), code: codes.NotFound, text: "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			if tc.set != nil {
				tc.set(f)
			}
			f.refused(t, f.engine(t, tc.tools), tc.req, tc.code, tc.text)
		})
	}
}

// The lint answer stays without includes, as for ones whose rules do not match.
func TestFilesTheCIReachesAreRefused(t *testing.T) {
	const rules = "    rules:\n      - if: $NEVER\n"
	for name, files := range map[string]map[string]string{
		"through another file":     {".gitlab-ci.yml": "include:\n  - local: ci/a.yml\n" + rules, "ci/a.yml": "include: /k8s/api/deploy.yaml\n"},
		"through a wildcard":       {".gitlab-ci.yml": "include:\n  - local: ci/*.yml\n" + rules, "ci/a.yml": "include: [k8s/api/deploy.yaml]\n"},
		"through a child pipeline": {".gitlab-ci.yml": "child:\n  trigger:\n    include: ci/a.yml\n", "ci/a.yml": "include: k8s/api/deploy.yaml\n"},
		"own project":              {".gitlab-ci.yml": "include:\n  - project: Acme/ops/deploy\n    file: [/k8s/api/deploy.yaml]\n" + rules},
		"input in the path":        {".gitlab-ci.yml": "spec:\n  inputs:\n    app:\n---\ninclude: k8s/$[[ inputs.app ]]/deploy.yaml\n"},
		"beside a reference":       {".gitlab-ci.yml": ".x:\n  script: [make]\nbuild:\n  script: !reference [.x, script]\ninclude: k8s/api/deploy.yaml\n"},
		"unreadable":               {".gitlab-ci.yml": "include: [\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			f.push("main", files)
			f.refused(t, f.engine(t, nil), scaleUp(), codes.PermissionDenied, "CI definition")
		})
	}

	f := newRepoFake(t)
	f.push("main", map[string]string{"templates/scale.yml": "replicas: 2\n", ".gitlab-ci.yml": "include:\n  - component: $CI_SERVER_FQDN/$CI_PROJECT_PATH/scale@$CI_COMMIT_SHA\n"})
	f.refused(t, f.engine(t, nil), openMR("templates/scale.yml", "2", "3"), codes.PermissionDenied, "CI definition")

	// Naming a file in a job is not including it, and another project's files are not this one's.
	f = newRepoFake(t)
	f.push("main", map[string]string{".gitlab-ci.yml": "include:\n  - project: acme/ci\n    file: k8s/api/deploy.yaml\nbuild:\n  script: kubectl apply -f k8s/api/deploy.yaml\n  rules:\n    - changes: [k8s/api/deploy.yaml]\n"})
	f.do(t, f.engine(t, nil), scaleUp())
}

func TestDiffShowsLineEndingsAndFinalNewline(t *testing.T) {
	show := func(before, after string) string {
		return fileDiff(&fileChange{path: "f", oldID: "a", newID: "b", oldText: before, newText: after})
	}
	assert.Equal(t, "--- a/f\n+++ b/f\n@@ -1,1 +1,1 @@\n-x\n\\ No newline at end of file\n+x\n", show("x", "x\n"))
	assert.Equal(t, "f: ^M marks a line that ends in CRLF\n--- a/f\n+++ b/f\n@@ -1,1 +1,1 @@\n-x^M\n+x\n", show("x\r\n", "x\n"))
	assert.Equal(t, "--- a/f\n+++ b/f\n@@ -1,1 +1,1 @@\n-x\r\n+y\r\n", show("x\r\n", "y\r\n"), "a file that is all CRLF stays so")
	assert.Equal(t, "--- a/f\n+++ b/f\n@@ -1,1 +0,0 @@\n-x\n", show("x\n", ""))
}

func TestCIChangesWhenAllowed(t *testing.T) {
	f := newRepoFake(t)
	f.do(t, f.engine(t, map[string]any{"allow_ci_changes": true}), openMR(".gitlab-ci.yml", "make", "make test"))
	assert.Contains(t, f.file(f.mrs[0].SourceBranch, ".gitlab-ci.yml"), "make test")
}

func TestMergeRequestStaysInAFork(t *testing.T) {
	f := newRepoFake(t)
	f.forkedID = 3
	f.do(t, f.engine(t, nil), scaleUp())
	assert.Equal(t, 7, f.mrs[0].TargetProjectID, "not the project it was forked from")
}

func TestFingerprintProposesOnce(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	f.do(t, e, with(scaleUp(), "fingerprint", "api-replicas"))
	other := with(openMR(deployFile, "replicas: 2", "replicas: 4"), "fingerprint", "api-replicas")
	other.Origin = "task_run:43"
	plan, result := f.do(t, e, other)
	assert.Contains(t, plan.Summary, "Nothing to change: already proposed as !1")
	assert.Nil(t, result.Undo)
	assert.Len(t, f.mrs, 1)
	f.mrs[0].State = "closed"
	_, err := e.Plan(context.Background(), other)
	require.ErrorContains(t, err, "is closed")
}

func TestUndoClosesAnOpenMergeRequestAndReopens(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	plan, closed := f.do(t, e, undoOf(opened.Undo))
	assert.Contains(t, plan.Summary, "Close acme/ops/deploy!1, which is not merged")
	assert.Equal(t, "closed", f.mrs[0].State)
	assert.Contains(t, f.branches, f.mrs[0].SourceBranch, "the branch is kept")
	plan, _ = f.do(t, e, undoOf(closed.Undo))
	assert.Contains(t, plan.Summary, "Reopen")
	assert.Equal(t, "opened", f.mrs[0].State)

	// Merged between the plan and the undo: nothing is done until it is planned again.
	req := undoOf(opened.Undo)
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	f.merge(1, "merge")
	writes := len(f.writes())
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Len(t, f.writes(), writes)
}

func TestUndoRevertsAMergedMergeRequest(t *testing.T) {
	for _, method := range []string{"merge", "squash", "ff"} {
		t.Run(method, func(t *testing.T) {
			f := newRepoFake(t)
			e := f.engine(t, nil)
			_, opened := f.do(t, e, openMR(deployFile, "replicas: 2", "replicas: 3", "run.sh", "prod", "dev"))
			f.merge(1, method)
			f.push("main", map[string]string{"README.md": "# Later\n"})
			main := f.branches["main"]

			plan, result := f.do(t, e, undoOf(opened.Undo))
			assert.Contains(t, plan.Summary, "is already merged, so open a merge request")
			assert.Contains(t, plan.Diff, "-  replicas: 3\n+  replicas: 2\n")
			assert.Equal(t, main, f.branches["main"], "a person merges the revert")
			require.Len(t, f.mrs, 2)
			revert := f.mrs[1].SourceBranch
			assert.Contains(t, f.file(revert, deployFile), "replicas: 2")
			assert.Equal(t, "100755", f.commits[f.branches[revert]].files["run.sh"].mode)
			assert.Equal(t, "# Later\n", f.file(revert, "README.md"), "later changes stay")
			assert.Equal(t, int64(2), result.Undo.Params["iid"])

			again, _ := f.do(t, e, undoOf(opened.Undo))
			assert.Contains(t, again.Summary, "already proposed as !2")
		})
	}
}

func TestUndoRestoresAddedAndDeletedFiles(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	_, opened := f.do(t, e, scaleUp())
	branch := f.mrs[0].SourceBranch
	f.push(branch, map[string]string{"new.txt": "new\n", "run.sh": ""})
	f.mrs[0].SHA = f.branches[branch]
	f.merge(1, "merge")
	plan, _ := f.do(t, e, undoOf(opened.Undo))
	assert.Contains(t, plan.Diff, "--- a/new.txt\n+++ /dev/null\n-new\n")
	assert.Contains(t, plan.Diff, "--- /dev/null\n+++ b/run.sh\n+#!/bin/sh\n")
	files := f.commits[f.branches[f.mrs[1].SourceBranch]].files
	assert.NotContains(t, files, "new.txt")
	assert.Equal(t, "100755", files["run.sh"].mode)
}

func TestUndoRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*repoFake)
		text string
	}{
		"someone's branch":      {func(f *repoFake) { f.mrs[0].SourceBranch = "feature" }, "not opened by this plugin"},
		"a fork's branch":       {func(f *repoFake) { f.mrs[0].SourceProjectID = 9 }, "not opened by this plugin"},
		"being merged":          {func(f *repoFake) { f.mrs[0].State = "locked" }, "being merged"},
		"changed since merging": {func(f *repoFake) { f.merge(1, "merge"); f.push("main", map[string]string{deployFile: "x\n"}) }, "changed again"},
		"no longer on the base": {func(f *repoFake) { main := f.branches["main"]; f.merge(1, "merge"); f.branches["main"] = main }, "no longer part of main"},
		"closed, branch gone":   {func(f *repoFake) { f.mrs[0].State = "closed"; delete(f.branches, f.mrs[0].SourceBranch) }, "has been deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepoFake(t)
			e := f.engine(t, nil)
			_, opened := f.do(t, e, scaleUp())
			tc.set(f)
			_, err := e.Plan(context.Background(), undoOf(opened.Undo))
			require.ErrorContains(t, err, tc.text)
		})
	}
}

func readOf(t *testing.T, e *engine, tool string, params map[string]any, out any) *pluginsdk.ToolResult {
	t.Helper()
	params["project"] = fakeProject
	r, err := e.Execute(context.Background(), request(tool, params))
	require.NoError(t, err)
	require.True(t, r.Untrusted)
	require.NoError(t, json.Unmarshal(r.Output, out))
	return r
}

func TestRepositoryReads(t *testing.T) {
	f := newRepoFake(t)
	f.pageSize = 2
	e := f.engine(t, map[string]any{"projects": []any{}})
	var file fileRead
	readOf(t, e, toolReadFile, map[string]any{"path": deployFile}, &file)
	assert.Contains(t, file.Content, "replicas: 2")
	assert.Equal(t, f.branches["main"], file.Commit)
	readOf(t, e, toolReadFile, map[string]any{"path": "logo.png"}, &file)
	assert.True(t, file.Binary)

	f.push("main", map[string]string{"big.txt": strings.Repeat("\x01", 100<<10)})
	r := readOf(t, e, toolReadFile, map[string]any{"path": "big.txt"}, &file)
	assert.True(t, file.Truncated)
	assert.LessOrEqual(t, len(r.Output), pluginsdk.MaxReadOutputBytes)

	var list fileList
	readOf(t, e, toolListFiles, map[string]any{"path": "k8s", "limit": int64(10)}, &list)
	assert.Equal(t, []fileEntry{{deployFile}, {"k8s/web/deploy.yaml"}}, list.Files)
	assert.False(t, list.Truncated)
	readOf(t, e, toolListFiles, map[string]any{"limit": int64(1)}, &list)
	assert.Len(t, list.Files, 1)
	assert.True(t, list.Truncated)

	for _, p := range []string{"../x", ".git/config", "link.yaml", "linked/api/deploy.yaml", "k8s", "module"} {
		_, err := e.Execute(context.Background(), request(toolReadFile, map[string]any{"project": fakeProject, "path": p}))
		require.Error(t, err, p)
	}
	assert.Empty(t, f.writes())
}

func TestReadMergeRequest(t *testing.T) {
	f := newRepoFake(t)
	e := f.engine(t, nil)
	f.do(t, e, scaleUp())
	var d mergeRequestDetail
	readOf(t, e, toolReadMR, map[string]any{"iid": int64(1)}, &d)
	assert.True(t, d.OpenedByMarmot)
	assert.Equal(t, "failed", d.PipelineStatus)
	require.Len(t, d.Pipelines, 1)
	assert.Equal(t, int64(77), d.Pipelines[0].ID)
	require.Len(t, d.Files, 1)
	assert.Contains(t, d.Files[0].Patch, "+replicas: 3")
}

func TestBlobIDIsGits(t *testing.T) {
	assert.Equal(t, "ce013625030ba8dba906f756967f9e9ca394464a", blobID([]byte("hello\n"), 40))
}

func TestToolSettings(t *testing.T) {
	f := newRepoFake(t)
	for _, bad := range []map[string]any{{"branch_prefix": "Main"}, {"branch_prefix": "a..b/"}, {"max_edits": 11}, {"max_files": -1}, {"max_file_bytes": 2 << 20}} {
		_, err := newEngine(f.config(bad), "task_run:42")
		assert.Error(t, err, "%v", bad)
	}
}
