package github

import (
	"context"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const settings = "retries: 3\ntimeout: 30\nschedule: \"@daily\"\nowner: data\n"

func toolFixture(t *testing.T) *fakeGitHub {
	f := newFake(t)
	f.addRepo("pipelines", map[string]any{"private": true, "visibility": "private"}, map[string]string{
		"config/settings.yaml":     settings,
		"README.md":                "# Pipelines\n",
		"run.sh":                   "#!/bin/sh\nexec python -m pipelines --env=prod\n",
		".github/workflows/ci.yml": "on: pull_request\n",
		".github/actions/x/tool.y": "runs: {}\n",
		"logo.png":                 "\x89PNG\x00",
		"twice.txt":                "a=1\na=1\n",
	})
	f.repos["pipelines"].meta["topics"] = []string{"data"}
	f.addRepo("website", nil, map[string]string{"index.html": "hi"})
	return f
}

func writeEngine(t *testing.T, f *fakeGitHub, tools map[string]any) *engine {
	t.Helper()
	if tools == nil {
		tools = map[string]any{}
	}
	if _, ok := tools["repos"]; !ok {
		tools["repos"] = []string{"pipelines"}
	}
	return testEngine(t, f, map[string]any{"tools": tools})
}

func openRequest(edits ...string) pluginsdk.ToolRequest {
	params := map[string]any{"repo": "pipelines", "title": "Retry five times"}
	for i := 0; i+2 < len(edits); i += 3 {
		n := i/3 + 1
		params[fmt.Sprintf("path_%d", n)] = edits[i]
		params[fmt.Sprintf("old_%d", n)] = edits[i+1]
		params[fmt.Sprintf("new_%d", n)] = edits[i+2]
	}
	return request(toolOpenPullRequest, params)
}

// planAndExecute plans, checks the plan wrote nothing, then executes with
// the plan's precondition.
func planAndExecute(t *testing.T, f *fakeGitHub, e *engine, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	writes := f.writes()
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, writes, f.writes(), "a plan must write nothing")
	require.NotEmpty(t, plan.Precondition)

	req.Precondition = plan.Precondition
	result, err := e.Execute(context.Background(), req)
	require.NoError(t, err)
	return plan, result
}

func TestToolManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), pluginsdk.ManifestDigest(ToolSpecs()))
}

func TestOpenPullRequest(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	base := f.repos["pipelines"].branches["main"]
	req := openRequest(
		"config/settings.yaml", "retries: 3", "retries: 5",
		"run.sh", "--env=prod", "--env=prod --retries=5",
	)
	req.Params["body"] = "The nightly load flakes; give it more retries."

	plan, result := planAndExecute(t, f, e, req)
	assert.Equal(t, "main@"+base, plan.Precondition, "bound to the base branch and its head")
	assert.Equal(t, kindPullRequest, plan.TargetKind)
	assert.True(t, strings.HasPrefix(plan.Target, "acme/pipelines:marmot/retry-five-times-"), plan.Target)
	assert.Equal(t, "--- a/config/settings.yaml\n+++ b/config/settings.yaml\n@@ -1,4 +1,4 @@\n-retries: 3\n+retries: 5\n timeout: 30\n schedule: \"@daily\"\n owner: data\n"+
		"--- a/run.sh\n+++ b/run.sh\n@@ -1,2 +1,2 @@\n #!/bin/sh\n-exec python -m pipelines --env=prod\n+exec python -m pipelines --env=prod --retries=5\n", plan.Diff)
	assert.Contains(t, string(plan.Before), base)
	assert.Contains(t, string(plan.After), blobSHA(strings.Replace(settings, "retries: 3", "retries: 5", 1)), "the plan names the exact blob")

	branch := strings.TrimPrefix(plan.Target, "acme/pipelines:")
	got, _, ok := f.fileAt("pipelines", branch, "config/settings.yaml")
	require.True(t, ok)
	assert.Equal(t, strings.Replace(settings, "retries: 3", "retries: 5", 1), got)
	_, mode, _ := f.fileAt("pipelines", branch, "run.sh")
	assert.Equal(t, "100644", mode)
	untouched, _, _ := f.fileAt("pipelines", branch, "README.md")
	assert.Equal(t, "# Pipelines\n", untouched, "the rest of the tree is the base's")

	head := f.repos["pipelines"].branches[branch]
	c := f.commits[head]
	assert.Equal(t, []string{base}, c.parents, "one commit on the planned base")
	assert.Contains(t, c.message, "Marmot-Origin: task_run:42\nMarmot-Actor: user:alice")
	assert.Equal(t, base, f.repos["pipelines"].branches["main"], "the base branch is never written")

	pr := f.repos["pipelines"].pulls[1]
	require.NotNil(t, pr)
	assert.Equal(t, "Retry five times", pr.title)
	assert.Equal(t, "main", pr.base)
	assert.Contains(t, pr.body, "The nightly load flakes")
	assert.Equal(t, "The nightly load flakes; give it more retries.\n\n---\n<sub>Proposed by Marmot</sub>\n"+commentMarker, pr.body)

	require.NotNil(t, result.Undo)
	assert.Equal(t, toolUndoPullRequest, result.Undo.Tool)
	assert.Equal(t, int64(1), result.Undo.Params["number"])
	assert.Contains(t, string(result.After), `"number":1`)

	for _, ua := range f.userAgents {
		assert.Equal(t, "marmot-plugin-github/tools (origin task_run:42)", ua)
	}

	// Executing again finds its own branch rather than opening a second
	// pull request.
	req.Precondition = plan.Precondition
	_, err := e.Execute(context.Background(), req)
	require.ErrorContains(t, err, "already exists")
	assert.Len(t, f.repos["pipelines"].pulls, 1)
}

func TestOpenPullRequestDraft(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)

	planAndExecute(t, f, e, openRequest("config/settings.yaml", "retries: 3", "retries: 5"))
	assert.False(t, f.repos["pipelines"].pulls[1].draft, "not a draft by default")

	req := openRequest("run.sh", "--env=prod", "--env=dev")
	req.Params["draft"] = true
	plan, _ := planAndExecute(t, f, e, req)
	assert.True(t, f.repos["pipelines"].pulls[2].draft)
	assert.Contains(t, string(plan.After), `"draft":true`)
}

const fingerprint = "dq-orders-null-ids-1a2b3c4d"

func fingerprintRequest(origin string) pluginsdk.ToolRequest {
	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	req.Params["fingerprint"] = fingerprint
	req.Origin = origin
	return req
}

func TestOpenPullRequestRefusesABadFingerprint(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	for _, fp := range []string{"short", "Has-Upper-Case", "under_score1", "dots.in.it", "with space1", "../../etc1"} {
		req := fingerprintRequest("task_run:42")
		req.Params["fingerprint"] = fp
		_, err := e.Plan(context.Background(), req)
		require.ErrorContains(t, err, "must match", fp)
	}
	tooLong := fingerprintRequest("task_run:42")
	tooLong.Params["fingerprint"] = strings.Repeat("a", 65)
	_, err := e.Plan(context.Background(), tooLong)
	require.ErrorContains(t, err, "at most 64 bytes")

	for _, fp := range []string{"abcdefgh", strings.Repeat("a", 64), "0-0-0-0-"} {
		req := fingerprintRequest("task_run:42")
		req.Params["fingerprint"] = fp
		_, err := e.Plan(context.Background(), req)
		require.NoError(t, err, fp)
	}
	assert.Zero(t, f.writes())
}

func TestFingerprintBranchIsStable(t *testing.T) {
	a := fingerprintRequest("task_run:1")
	a.Params["body"] = "first run"
	b := pluginsdk.ToolRequest{Tool: toolOpenPullRequest, Origin: "task_run:9", Identity: "marmot", Params: map[string]any{
		"new_1": "retries: 5", "body": "second run, other words", "fingerprint": fingerprint,
		"old_1": "retries: 3", "title": "Retry five times", "path_1": "config/settings.yaml", "repo": "pipelines",
	}}
	assert.Equal(t, "finding-"+fingerprint, branchName(a))
	b.Params["title"] = "Another title"
	assert.Equal(t, branchName(a), branchName(b), "neither the title nor the origin nor any other parameter changes it")

	a.Params["branch"] = "fix-orders"
	assert.Equal(t, "finding-"+fingerprint, branchName(a))

	// Without a fingerprint the origin still makes each request its own branch.
	delete(a.Params, "fingerprint")
	delete(b.Params, "fingerprint")
	b.Params["branch"] = "fix-orders"
	assert.NotEqual(t, branchName(a), branchName(b))
}

func TestFingerprintWithAnOpenPullRequestChangesNothing(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	planAndExecute(t, f, e, fingerprintRequest("task_run:1"))
	require.Len(t, f.repos["pipelines"].pulls, 1)
	writes := f.writes()

	plan, result := planAndExecute(t, f, e, fingerprintRequest("task_run:7"))
	assert.Contains(t, plan.Summary, "already proposed as #1")
	assert.Empty(t, plan.Diff)
	assert.Equal(t, writes, f.writes(), "executing writes nothing")
	assert.Len(t, f.repos["pipelines"].pulls, 1, "no second pull request")
	assert.Contains(t, string(result.After), `"number":1`)
	assert.Contains(t, string(result.After), "https://github.com/acme/pipelines/pull/1")
	assert.Nil(t, result.Undo, "nothing to undo")
}

func TestFingerprintRefusesWhatWasAlreadyDecided(t *testing.T) {
	branch := "marmot/finding-" + fingerprint
	for name, tc := range map[string]struct {
		setup func(f *fakeGitHub)
		want  string
	}{
		"closed and not merged": {func(f *fakeGitHub) { f.repos["pipelines"].pulls[1].state = "closed" }, "already proposed and closed"},
		"merged": {func(f *fakeGitHub) {
			f.repos["pipelines"].pulls[1].state, f.repos["pipelines"].pulls[1].merged = "closed", true
		}, "already merged"},
		"merged and its branch deleted": {func(f *fakeGitHub) {
			f.repos["pipelines"].pulls[1].state, f.repos["pipelines"].pulls[1].merged = "closed", true
			delete(f.repos["pipelines"].branches, branch)
		}, "already merged"},
	} {
		t.Run(name, func(t *testing.T) {
			f := toolFixture(t)
			e := writeEngine(t, f, nil)
			planAndExecute(t, f, e, fingerprintRequest("task_run:1"))
			tc.setup(f)
			writes := f.writes()
			_, err := e.Plan(context.Background(), fingerprintRequest("task_run:2"))
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, writes, f.writes())
			assert.Len(t, f.repos["pipelines"].pulls, 1)
		})
	}
}

func TestFingerprintRefusesABranchWithoutAPullRequest(t *testing.T) {
	f := toolFixture(t)
	f.commit("pipelines", "marmot/finding-"+fingerprint, map[string]string{"x": "someone else's"}, nil)
	head := f.repos["pipelines"].branches["marmot/finding-"+fingerprint]
	e := writeEngine(t, f, nil)
	_, err := e.Plan(context.Background(), fingerprintRequest("task_run:1"))
	require.ErrorContains(t, err, "no pull request")
	assert.Zero(t, f.writes())
	assert.Equal(t, head, f.repos["pipelines"].branches["marmot/finding-"+fingerprint])
}

func TestOpenPullRequestKeepsTheFileMode(t *testing.T) {
	f := toolFixture(t)
	f.commit("pipelines", "main", map[string]string{"bin/run": "#!/bin/sh\necho old\n"}, map[string]string{"bin/run": "100755"})
	e := writeEngine(t, f, nil)
	plan, _ := planAndExecute(t, f, e, openRequest("bin/run", "echo old", "echo new"))
	_, mode, _ := f.fileAt("pipelines", strings.TrimPrefix(plan.Target, "acme/pipelines:"), "bin/run")
	assert.Equal(t, "100755", mode)
}

func TestOpenPullRequestRefusesAMovedBase(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)

	// Someone pushes to main between the plan and its execution.
	f.commit("pipelines", "main", map[string]string{"README.md": "# Changed\n"}, nil)

	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(err)))
	assert.Len(t, f.repos["pipelines"].branches, 1, "no branch was created")
	assert.Empty(t, f.repos["pipelines"].pulls)

	req.Precondition = ""
	_, err = e.Execute(context.Background(), req)
	require.Error(t, err, "no precondition, no execution")
}

func TestOpenPullRequestRefusesCIChanges(t *testing.T) {
	f := toolFixture(t)
	for _, path := range []string{".github/workflows/ci.yml", ".GitHub/Workflows/ci.yml", ".github/actions/x/tool.y"} {
		_, err := writeEngine(t, f, nil).Plan(context.Background(), openRequest(path, "on: pull_request", "on: push"))
		require.ErrorIs(t, err, ErrCIPath, path)
		assert.Contains(t, err.Error(), "tools.allow_ci_changes")
		assert.Equal(t, codes.PermissionDenied, status.Code(wireError(err)))
	}

	_, err := writeEngine(t, f, map[string]any{"allow_ci_changes": true}).Plan(context.Background(), openRequest(".github/workflows/ci.yml", "on: pull_request", "on: push"))
	require.NoError(t, err, "a runner can allow it")
}

func TestOpenPullRequestValidatesPaths(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	for _, path := range []string{"../etc/passwd", "config/../../x", "/etc/passwd", ".git/config", "config//settings.yaml", "config/./settings.yaml", "config/"} {
		_, err := e.Plan(context.Background(), openRequest(path, "a", "b"))
		require.ErrorIs(t, err, ErrBadPath, path)
	}
	for _, path := range []string{"config/settings yaml", "config\\settings.yaml", "~/x"} {
		_, err := e.Plan(context.Background(), openRequest(path, "a", "b"))
		require.ErrorContains(t, err, "must match", path)
	}
	assert.Zero(t, f.writes())
}

func TestOpenPullRequestCaps(t *testing.T) {
	f := toolFixture(t)
	f.commit("pipelines", "main", map[string]string{"link": "config/settings.yaml"}, map[string]string{"link": "120000"})
	plan := func(tools map[string]any, req pluginsdk.ToolRequest) error {
		_, err := writeEngine(t, f, tools).Plan(context.Background(), req)
		return err
	}

	require.ErrorContains(t, plan(map[string]any{"max_files": 1}, openRequest(
		"config/settings.yaml", "retries: 3", "retries: 5", "run.sh", "prod", "dev")), "max_files of 1")
	require.NoError(t, plan(map[string]any{"max_files": 1}, openRequest(
		"config/settings.yaml", "retries: 3", "retries: 5", "config/settings.yaml", "timeout: 30", "timeout: 60")), "two edits to one file are one file")

	require.ErrorContains(t, plan(map[string]any{"max_file_bytes": 20}, openRequest("config/settings.yaml", "retries: 3", "retries: 5")), "max_file_bytes of 20")
	require.ErrorContains(t, plan(nil, openRequest("twice.txt", "a=1", "a=2")), "occurs 2 times")
	require.ErrorContains(t, plan(nil, openRequest("config/settings.yaml", "retries: 9", "retries: 5")), "occurs 0 times")
	require.ErrorContains(t, plan(nil, openRequest("logo.png", "PNG", "GIF")), "binary")
	require.ErrorContains(t, plan(nil, openRequest("link", "x", "y")), "symbolic link")
	require.ErrorContains(t, plan(nil, openRequest("config", "x", "y")), "directory")
	require.ErrorContains(t, plan(nil, openRequest("missing.txt", "x", "y")), "does not exist")
	require.ErrorContains(t, plan(nil, openRequest("config/settings.yaml", "retries: 3", "retries: 3")), "changes nothing")
	require.ErrorContains(t, plan(nil, openRequest("config/settings.yaml", "", "x")), "is empty")

	// The SDK's own bounds: no control characters but line breaks and tabs, at most 1 KiB a parameter.
	require.ErrorContains(t, plan(nil, openRequest("config/settings.yaml", "retries: 3", "retries: 5\r\nrm: -rf")), "control characters")
	require.ErrorContains(t, plan(nil, openRequest("config/settings.yaml", "retries: 3", strings.Repeat("x", 1025))), "at most 1024 bytes")

	partial := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	partial.Params["path_2"] = "run.sh"
	require.ErrorContains(t, plan(nil, partial), "together")

	assert.Zero(t, f.writes())
}

func TestOpenPullRequestInsertsLines(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	req := openRequest("config/settings.yaml", "timeout: 30\n", "timeout: 30\nbackoff: 10\njitter: true\n")

	plan, _ := planAndExecute(t, f, e, req)
	assert.Equal(t, "--- a/config/settings.yaml\n+++ b/config/settings.yaml\n@@ -1,4 +1,6 @@\n retries: 3\n timeout: 30\n+backoff: 10\n+jitter: true\n schedule: \"@daily\"\n owner: data\n", plan.Diff,
		"every inserted line is in the diff an approver sees")

	branch := strings.TrimPrefix(plan.Target, "acme/pipelines:")
	got, _, ok := f.fileAt("pipelines", branch, "config/settings.yaml")
	require.True(t, ok)
	assert.Equal(t, "retries: 3\ntimeout: 30\nbackoff: 10\njitter: true\nschedule: \"@daily\"\nowner: data\n", got)
}

func TestDiffShowsEveryLineOfTwoEditsInOneFile(t *testing.T) {
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj"

	// Both edits add lines: everything between them is shown, removed and added again.
	after := strings.Replace(strings.Replace(before, "b\n", "b\nb2\n", 1), "i\n", "i\ni2\n", 1)
	diff := unifiedDiff("f", before, after)
	for _, line := range []string{"+b2", "+i2"} {
		assert.Contains(t, diff, "\n"+line+"\n")
	}

	// One edit adds a line and another removes one, so the count is unchanged but lines shift.
	after = strings.Replace(strings.Replace(before, "b\n", "b\nb2\n", 1), "h\n", "", 1)
	diff = unifiedDiff("f", before, after)
	assert.Contains(t, diff, "+b2\n")
	assert.Contains(t, diff, "-h\n")
}

func TestBlockDiffRemovesLines(t *testing.T) {
	assert.Equal(t, "--- a/f\n+++ b/f\n@@ -1,4 +1,3 @@\n a\n-b\n c\n d\n\\ No newline at end of file\n",
		unifiedDiff("f", "a\nb\nc\nd", "a\nc\nd"))
}

func TestWritesStayInScope(t *testing.T) {
	f := toolFixture(t)
	req := openRequest("index.html", "hi", "hello")
	req.Params["repo"] = "website"

	_, err := writeEngine(t, f, nil).Plan(context.Background(), req)
	require.ErrorIs(t, err, ErrOutOfScope)
	assert.False(t, f.requested("GET /repos/acme/website"), "a repository outside tools.repos is not even read")

	_, err = testEngine(t, f, nil).Plan(context.Background(), openRequest("config/settings.yaml", "retries: 3", "retries: 5"))
	require.ErrorIs(t, err, ErrOutOfScope, "no tools.repos allows no writes")

	_, err = writeEngine(t, f, map[string]any{"repos": []string{"pipelines"}}).Plan(context.Background(), func() pluginsdk.ToolRequest {
		r := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
		r.Params["base"] = "nope"
		return r
	}())
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(wireError(err)))
}

func TestOpenPullRequestRemovesItsBranchWhenThePullRequestFails(t *testing.T) {
	f := toolFixture(t)
	f.failPulls = true
	e := writeEngine(t, f, nil)
	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorContains(t, err, "opening the pull request")
	assert.Equal(t, []string{"main"}, keys(f.repos["pipelines"].branches))
}

// stamped is an undo as whoever undoes it sends it.
func stamped(undo *pluginsdk.ToolRequest) pluginsdk.ToolRequest {
	return request(undo.Tool, undo.Params)
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// openOne opens a pull request through the plugin and returns its number.
func openOne(t *testing.T, f *fakeGitHub, e *engine) int64 {
	t.Helper()
	_, result := planAndExecute(t, f, e, openRequest("config/settings.yaml", "retries: 3", "retries: 5"))
	return result.Undo.Params["number"].(int64)
}

func TestCloseAndReopenPullRequest(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)

	plan, result := planAndExecute(t, f, e, request(toolClosePullRequest, map[string]any{"repo": "pipelines", "number": number}))
	assert.Equal(t, "- state: open\n+ state: closed\n", plan.Diff)
	assert.Equal(t, "closed", f.repos["pipelines"].pulls[1].state)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolReopenPullRequest, result.Undo.Tool)
	assert.Len(t, f.repos["pipelines"].branches, 2, "the branch is kept so the close can be undone")

	_, err := e.Plan(context.Background(), request(toolClosePullRequest, map[string]any{"repo": "pipelines", "number": number}))
	require.ErrorContains(t, err, "already closed")

	_, result = planAndExecute(t, f, e, stamped(result.Undo))
	assert.Equal(t, "open", f.repos["pipelines"].pulls[1].state)
	assert.Equal(t, toolClosePullRequest, result.Undo.Tool)
}

func TestClosePullRequestRefusesAChangedPullRequest(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)
	req := request(toolClosePullRequest, map[string]any{"repo": "pipelines", "number": number})
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)

	f.repos["pipelines"].pulls[1].updated = f.tick()
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Equal(t, "open", f.repos["pipelines"].pulls[1].state)
}

func TestClosePullRequestOnlyTouchesItsOwn(t *testing.T) {
	f := toolFixture(t)
	r := f.repos["pipelines"]
	f.commit("pipelines", "feature", map[string]string{"x": "1"}, nil)
	f.commit("pipelines", "marmot/done", map[string]string{"x": "2"}, nil)
	r.pulls[1] = &fakePR{number: 1, state: "open", head: "feature", base: "main", headRepo: "acme/pipelines", user: "bob"}
	r.pulls[2] = &fakePR{number: 2, state: "open", head: "marmot/evil", base: "main", headRepo: "mallory/pipelines", user: "mallory"}
	r.pulls[3] = &fakePR{number: 3, state: "closed", head: "marmot/done", base: "main", headRepo: "acme/pipelines", merged: true}
	r.pulls[4] = &fakePR{number: 4, state: "closed", head: "marmot/gone", base: "main", headRepo: "acme/pipelines"}
	e := writeEngine(t, f, nil)

	for n, want := range map[int64]error{1: ErrNotOurs, 2: ErrNotOurs} {
		_, err := e.Plan(context.Background(), request(toolClosePullRequest, map[string]any{"repo": "pipelines", "number": n}))
		require.ErrorIs(t, err, want, n)
		assert.Equal(t, codes.PermissionDenied, status.Code(wireError(err)))
	}
	_, err := e.Plan(context.Background(), request(toolReopenPullRequest, map[string]any{"repo": "pipelines", "number": int64(3)}))
	require.ErrorContains(t, err, "merged")
	_, err = e.Plan(context.Background(), request(toolReopenPullRequest, map[string]any{"repo": "pipelines", "number": int64(4)}))
	require.ErrorContains(t, err, "has been deleted")
	_, err = e.Plan(context.Background(), request(toolClosePullRequest, map[string]any{"repo": "pipelines", "number": int64(99)}))
	assert.Equal(t, codes.NotFound, status.Code(wireError(err)))
	assert.Zero(t, f.writes())
}

func TestCommentAndDeleteComment(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)

	plan, result := planAndExecute(t, f, e, request(toolComment, map[string]any{"repo": "pipelines", "number": number, "body": "CI passed; ready for review."}))
	assert.Equal(t, f.repos["pipelines"].pulls[1].headSHA, plan.Precondition)
	assert.Contains(t, plan.Warnings[0], "notified")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteComment, result.Undo.Tool)
	id := result.Undo.Params["comment_id"].(int64)
	c := f.comments[id]
	assert.Equal(t, "CI passed; ready for review.\n\n---\n<sub>Posted by Marmot</sub>\n"+commentMarker, c.body)
	assert.True(t, strings.HasSuffix(c.body, commentMarker))

	_, result = planAndExecute(t, f, e, stamped(result.Undo))
	assert.Empty(t, f.comments)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolComment, result.Undo.Tool)
	assert.Equal(t, "CI passed; ready for review.", result.Undo.Params["body"], "undo posts the same text again")
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[3], result.Undo.Params))
}

func TestDeleteCommentOnlyDeletesItsOwn(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)
	now := f.tick()
	f.comments[1] = &fakeComment{id: 1, repo: "pipelines", issue: int(number), body: "LGTM", user: "bob", created: now, updated: now}
	f.comments[2] = &fakeComment{id: 2, repo: "pipelines", issue: int(number), body: "sneaky\n" + commentMarker, user: "bob", created: now, updated: now}

	for _, id := range []int64{1, 2} {
		_, err := e.Plan(context.Background(), request(toolDeleteComment, map[string]any{"repo": "pipelines", "comment_id": id}))
		require.ErrorIs(t, err, ErrNotOurs, id)
	}

	// With an installation token there is no /user; Marmot sets app_slug
	// and the app's bot is the author instead.
	f.login = ""
	e = testEngine(t, f, map[string]any{"app_slug": "marmot-app", "tools": map[string]any{"repos": []string{"pipelines"}}})
	_, result := planAndExecute(t, f, e, request(toolComment, map[string]any{"repo": "pipelines", "number": number, "body": "from the app"}))
	_, err := e.Plan(context.Background(), request(toolDeleteComment, map[string]any{"repo": "pipelines", "comment_id": int64(2)}))
	require.ErrorIs(t, err, ErrNotOurs, "a person's comment with the marker pasted in")
	planAndExecute(t, f, e, stamped(result.Undo))
}

// markedComment adds a comment carrying Marmot's marker to pull request 1,
// written by login, through app when app is not empty.
func markedComment(f *fakeGitHub, id int64, login, app string) {
	now := f.tick()
	f.comments[id] = &fakeComment{id: id, repo: "pipelines", issue: 1, body: "hello\n" + commentMarker,
		user: login, bot: app != "", app: app, created: now, updated: now}
}

func deleteRequest(id int64) pluginsdk.ToolRequest {
	return request(toolDeleteComment, map[string]any{"repo": "pipelines", "comment_id": id})
}

func TestDeleteCommentWithAnAppSlugOnlyDeletesThatAppsComments(t *testing.T) {
	f := toolFixture(t)
	openOne(t, f, writeEngine(t, f, nil))
	// An installation token: no /user.
	f.login = ""
	e := testEngine(t, f, map[string]any{"app_slug": "marmot-data", "tools": map[string]any{"repos": []string{"pipelines"}}})

	writes := f.writes()
	markedComment(f, 1, "github-actions[bot]", "github-actions")
	markedComment(f, 2, "marmot-data[bot]", "other-app")
	markedComment(f, 3, "marmot-data", "")
	markedComment(f, 4, "marmot-data[bot]", "marmot-data")
	// A person acting through the app, as with a user-to-server token.
	markedComment(f, 5, "bob", "marmot-data")
	for _, id := range []int64{1, 2, 3, 5} {
		_, err := e.Plan(context.Background(), deleteRequest(id))
		require.ErrorIs(t, err, ErrNotOurs, id)
	}
	assert.Equal(t, writes, f.writes())

	planAndExecute(t, f, e, deleteRequest(4))
	assert.NotContains(t, f.comments, int64(4))
	assert.Len(t, f.comments, 4)
}

func TestDeleteCommentWithAPersonalTokenOnlyDeletesItsUsersComments(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	openOne(t, f, e)

	markedComment(f, 1, "bob", "")
	markedComment(f, 2, "marmot-data[bot]", "marmot-data")
	markedComment(f, 3, "marmot-bot", "")
	// The token's own user, but written by hand: no marker.
	markedComment(f, 4, "marmot-bot", "")
	f.comments[4].body = "a note of my own"
	for _, id := range []int64{1, 2, 4} {
		_, err := e.Plan(context.Background(), deleteRequest(id))
		require.ErrorIs(t, err, ErrNotOurs, id)
	}
	planAndExecute(t, f, e, deleteRequest(3))
	assert.NotContains(t, f.comments, int64(3))

	// Without app_slug a token with no /user owns no comments, not every
	// app's.
	f.login = ""
	_, err := e.Plan(context.Background(), deleteRequest(2))
	require.ErrorIs(t, err, ErrNotOurs)
	assert.Len(t, f.comments, 3)
}

func TestCommentRefusesAMovedHead(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)
	req := request(toolComment, map[string]any{"repo": "pipelines", "number": number, "body": "looks fine"})
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)

	f.repos["pipelines"].pulls[1].headSHA = "0000000000000000000000000000000000000000"
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Empty(t, f.comments)
}

func TestThroughSource(t *testing.T) {
	f := toolFixture(t)
	s := &Source{}
	raw := f.config(map[string]any{"tools": map[string]any{"repos": []string{"pipelines"}}})
	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	plan, err := s.PlanTool(context.Background(), raw, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), raw, req)
	require.NoError(t, err)
	assert.NotNil(t, result.Undo)

	_, err = s.PlanTool(context.Background(), raw, openRequest(".github/workflows/ci.yml", "on: pull_request", "on: push"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestWireErrorCodes(t *testing.T) {
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(fmt.Errorf("x: %w", ErrStale))))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(fmt.Errorf("x: %w", ErrOutOfScope))))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(fmt.Errorf("x: %w", ErrNotOurs))))
	assert.Equal(t, codes.InvalidArgument, status.Code(wireError(fmt.Errorf("x: %w", ErrBadPath))))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(&apiError{Status: 403})))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(&apiError{Status: 422})))
	assert.Nil(t, wireError(nil))
}

const runID = "0b9e5f1c-3d2a-4c7e-9f10-5a6b7c8d9e0f"

func TestFooter(t *testing.T) {
	for _, tc := range []struct {
		name, verb, url, origin, want string
	}{
		{"task run", "Proposed", "https://acme.marmotdata.cloud", "task_run:" + runID,
			"\n\n---\n<sub>Proposed by [Marmot](https://acme.marmotdata.cloud) · [View the task run](https://acme.marmotdata.cloud/tasks/runs/" + runID + ")</sub>\n" + commentMarker},
		{"comment on a task run", "Posted", "https://acme.marmotdata.cloud", "task_run:" + runID,
			"\n\n---\n<sub>Posted by [Marmot](https://acme.marmotdata.cloud) · [View the task run](https://acme.marmotdata.cloud/tasks/runs/" + runID + ")</sub>\n" + commentMarker},
		{"other origin", "Proposed", "https://acme.marmotdata.cloud", "user:alice",
			"\n\n---\n<sub>Proposed by [Marmot](https://acme.marmotdata.cloud)</sub>\n" + commentMarker},
		{"no url", "Proposed", "", "task_run:" + runID, "\n\n---\n<sub>Proposed by Marmot</sub>\n" + commentMarker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, footer(tc.verb, tc.url, tc.origin))
		})
	}
}

// An origin that is not exactly task_run:<uuid> never becomes a link, so
// nothing the origin carries can reach the markdown.
func TestFooterNeverLinksAnOriginThatIsNotATaskRun(t *testing.T) {
	for _, origin := range []string{
		"task_run:42",
		"task_run:" + runID + ")[x](javascript:alert(1)",
		"task_run:" + strings.ToUpper(runID),
		"task_run:../../../../admin/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"task_run:" + runID + "x",
		"xtask_run:" + runID,
		"task_run:" + runID + "\n",
		"",
	} {
		got := footer("Proposed", "https://acme.marmotdata.cloud", origin)
		assert.Equal(t, "\n\n---\n<sub>Proposed by [Marmot](https://acme.marmotdata.cloud)</sub>\n"+commentMarker, got, origin)
	}
}

func TestMarmotURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://acme.marmotdata.cloud":                  "https://acme.marmotdata.cloud",
		"https://acme.marmotdata.cloud/":                 "https://acme.marmotdata.cloud",
		"https://marmot.internal:8443":                   "https://marmot.internal:8443",
		"HTTPS://acme.marmotdata.cloud":                  "https://acme.marmotdata.cloud",
		"":                                               "",
		"http://acme.marmotdata.cloud":                   "",
		"https://user:pass@acme.marmotdata.cloud":        "",
		"https://user@acme.marmotdata.cloud":             "",
		"https://acme.marmotdata.cloud?x=1":              "",
		"https://acme.marmotdata.cloud/?":                "",
		"https://acme.marmotdata.cloud#top":              "",
		"https://acme.marmotdata.cloud/#":                "",
		"https://acme.marmotdata.cloud/marmot":           "",
		"https://acme.marmotdata.cloud//":                "",
		"https://acme.marmotdata.cloud/%2e":              "",
		"javascript:alert(1)":                            "",
		"javascript://acme.marmotdata.cloud/%0aalert(1)": "",
		"https://":                    "",
		"https:///tasks":              "",
		"https:acme.marmotdata.cloud": "",
		"//acme.marmotdata.cloud":     "",
		"acme.marmotdata.cloud":       "",
		"https://acme.marmotdata.cloud) [x](https://evil": "",
		"https://acme.marmotdata.cloud\\":                 "",
		"https://acme.marmotdata.cloud\n":                 "",
		"https://acme.marmotdata.cloud)":                  "",
		"https://acme.marmotdata.cloud)](https:":          "",
		"https://acme.marmotdata.cloud<b>":                "",
		"https://acme.marmotdata.cloud*":                  "",
		"https://[::1]":                                   "",
		" https://acme.marmotdata.cloud":                  "",
	} {
		assert.Equal(t, want, publicRoot(raw), "%q", raw)
	}
}

func TestPullRequestAndCommentFooterLinkTheTaskRun(t *testing.T) {
	f := toolFixture(t)
	e := testEngine(t, f, map[string]any{"marmot_url": "https://acme.marmotdata.cloud/", "tools": map[string]any{"repos": []string{"pipelines"}}})
	want := "\n\n---\n<sub>%s by [Marmot](https://acme.marmotdata.cloud) · [View the task run](https://acme.marmotdata.cloud/tasks/runs/" + runID + ")</sub>\n" + commentMarker

	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	req.Origin = "task_run:" + runID
	req.Identity = "user:admin"
	req.Params["body"] = "Give the nightly load more retries."
	_, result := planAndExecute(t, f, e, req)
	pr := f.repos["pipelines"].pulls[1]
	assert.Equal(t, "Give the nightly load more retries."+fmt.Sprintf(want, "Proposed"), pr.body)

	comment := request(toolComment, map[string]any{"repo": "pipelines", "number": result.Undo.Params["number"], "body": "CI passed."})
	comment.Origin, comment.Identity = req.Origin, req.Identity
	_, result = planAndExecute(t, f, e, comment)
	c := f.comments[result.Undo.Params["comment_id"].(int64)]
	assert.Equal(t, "CI passed."+fmt.Sprintf(want, "Posted"), c.body)

	for _, text := range []string{pr.body, c.body} {
		assert.NotContains(t, text, "user:admin", "the identity is never shown")
		assert.NotContains(t, text, "task_run:", "the raw origin is never shown")
	}

	// The comment is still the plugin's own, and its undo posts the text
	// without the footer.
	_, result = planAndExecute(t, f, e, stamped(result.Undo))
	assert.Equal(t, "CI passed.", result.Undo.Params["body"])
}

func TestFooterWithAnInvalidMarmotURL(t *testing.T) {
	for _, raw := range []string{"http://acme.marmotdata.cloud", "https://u:p@acme.marmotdata.cloud", "https://acme.marmotdata.cloud?q=1",
		"https://acme.marmotdata.cloud#f", "https://acme.marmotdata.cloud/x", "javascript:alert(1)", "https://"} {
		f := toolFixture(t)
		e := testEngine(t, f, map[string]any{"marmot_url": raw, "tools": map[string]any{"repos": []string{"pipelines"}}})
		req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
		req.Origin = "task_run:" + runID
		planAndExecute(t, f, e, req)
		body := f.repos["pipelines"].pulls[1].body
		assert.Equal(t, "\n\n---\n<sub>Proposed by Marmot</sub>\n"+commentMarker, body, raw)
		assert.NotContains(t, body, "acme.marmotdata.cloud", raw)
	}
}

func TestMarmotURLIsHiddenAndNotSensitive(t *testing.T) {
	for _, field := range pluginsdk.GenerateConfigSpec(Config{}) {
		if field.Name == "marmot_url" {
			assert.True(t, field.Hidden, "set by Marmot, not by people")
			assert.False(t, field.Sensitive)
			return
		}
	}
	t.Fatal("no marmot_url field")
}

// The body is the shape of a task result: a paragraph, a list and links,
// so it takes line breaks.
func TestOpenPullRequestBodyTakesLineBreaks(t *testing.T) {
	req := openRequest("config/settings.yaml", "retries: 3", "retries: 5")
	req.Params["body"] = "Give the nightly load more retries.\n\n- retries: 3 to 5\n\nEvidence: [the failing run](https://acme.marmotdata.cloud/runs/1)"
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[0], req.Params))
}

func TestCommentBodyTakesLineBreaks(t *testing.T) {
	params := map[string]any{"repo": "pipelines", "number": int64(1), "body": "CI passed.\n\n- lint\n- tests"}
	require.Equal(t, toolComment, ToolSpecs()[3].Name)
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[3], params))
}
