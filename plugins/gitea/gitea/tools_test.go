package gitea

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:0f8fad5b-d9cb-469f-a165-70867728950e"

func toolConfig(f *fakeGitea, tools map[string]any) map[string]any {
	if tools == nil {
		tools = map[string]any{"repos": []any{"pipelines"}}
	}
	return f.config(map[string]any{"tools": tools})
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:analyst@example.com", Origin: origin}
}

// planExecute plans a write and executes it against the plan's precondition, as Serve does.
func planExecute(t *testing.T, f *fakeGitea, cfg map[string]any, r pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	s := &Source{}
	plan, err := s.PlanTool(context.Background(), cfg, r)
	require.NoError(t, err)
	r.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, r)
	require.NoError(t, err)
	return plan, res
}

func planErr(t *testing.T, f *fakeGitea, cfg map[string]any, r pluginsdk.ToolRequest) error {
	t.Helper()
	_, err := (&Source{}).PlanTool(context.Background(), cfg, r)
	require.Error(t, err)
	return err
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestCommentOnIssueAndUndo(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)
	plan, res := planExecute(t, f, cfg, req(toolCommentIssue, map[string]any{"repo": "pipelines", "number": 2, "body": "Totals checked against the warehouse."}))
	assert.Contains(t, plan.Warnings[0], "notified")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteIssueComment, res.Undo.Tool)
	c := f.repos["pipelines"].comments[0]
	assert.Contains(t, c.Body, "Totals checked against the warehouse.")
	assert.Contains(t, c.Body, "task run 0f8fad5b-d9cb-469f-a165-70867728950e")
	assert.Contains(t, c.Body, commentMarker)

	undo := req(res.Undo.Tool, res.Undo.Params)
	_, back := planExecute(t, f, cfg, undo)
	assert.Empty(t, f.repos["pipelines"].comments)
	require.NotNil(t, back.Undo)
	assert.Equal(t, toolCommentIssue, back.Undo.Tool)
	assert.Equal(t, "Totals checked against the warehouse.", back.Undo.Params["body"])
}

func TestCommentRefusals(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)

	err := planErr(t, f, toolConfig(f, map[string]any{}), req(toolCommentIssue, map[string]any{"repo": "pipelines", "number": 2, "body": "x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a repository outside tools.repos")

	err = planErr(t, f, cfg, req(toolCommentIssue, map[string]any{"repo": "pipelines", "number": 1, "body": "x"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "number 1 is a pull request")

	err = planErr(t, f, cfg, req(toolCommentPull, map[string]any{"repo": "pipelines", "number": 2, "body": "x"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "number 2 is an issue")

	// A comment carrying the marker but written by someone else is not the plugin's.
	f.repos["pipelines"].comments = append(f.repos["pipelines"].comments,
		issueComment{ID: 7, Body: "pasted" + footer("Posted", origin), User: account{Login: "someone"}, IssueURL: f.srv.URL + "/analytics/pipelines/issues/2"},
		issueComment{ID: 8, Body: "no marker", User: account{Login: "marmot-bot"}, IssueURL: f.srv.URL + "/analytics/pipelines/issues/2"},
	)
	for _, id := range []int{7, 8} {
		err = planErr(t, f, cfg, req(toolDeleteIssueComment, map[string]any{"repo": "pipelines", "comment_id": id}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err), "comment %d", id)
	}
	assert.Empty(t, f.wrote())
}

func TestExecuteRefusesAStalePlan(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)
	r := req(toolCommentIssue, map[string]any{"repo": "pipelines", "number": 2, "body": "x"})
	plan, err := (&Source{}).PlanTool(context.Background(), cfg, r)
	require.NoError(t, err)
	// Someone comments in between, which moves the issue's updated time.
	f.repos["pipelines"].issues[1].UpdatedAt = f.repos["pipelines"].issues[1].UpdatedAt.Add(1e9 * 60)
	r.Precondition = plan.Precondition
	_, err = (&Source{}).ExecuteTool(context.Background(), cfg, r)
	assert.ErrorContains(t, err, ErrStale.Error())
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.wrote())
}

func TestOpenPullRequestAndClose(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)
	r := req(toolOpenPullRequest, map[string]any{
		"repo": "pipelines", "title": "Print two", "body": "Fixes the count.",
		"path_1": "orders.py", "old_1": "print(1)", "new_1": "print(2)",
	})
	plan, res := planExecute(t, f, cfg, r)
	assert.Contains(t, plan.Diff, "-print(1)\n+print(2)")
	assert.Contains(t, plan.Target, "analytics/pipelines:marmot/print-two-")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolClosePullRequest, res.Undo.Tool)

	pr := f.repos["pipelines"].pulls[1]
	assert.Equal(t, "main", pr.Base.Ref)
	assert.Contains(t, pr.Head.Ref, "marmot/print-two-")
	assert.Contains(t, pr.Body, "Fixes the count.")
	assert.Contains(t, pr.Body, commentMarker)

	// The plugin's own pull request can be closed, and reopened by the undo.
	_, closed := planExecute(t, f, cfg, req(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, "closed", f.repos["pipelines"].pulls[1].State)
	require.NotNil(t, closed.Undo)
	assert.Equal(t, toolReopenPullRequest, closed.Undo.Tool)
	planExecute(t, f, cfg, req(closed.Undo.Tool, closed.Undo.Params))
	assert.Equal(t, "open", f.repos["pipelines"].pulls[1].State)

	// Executing the same request again finds its branch and refuses.
	r.Precondition = plan.Precondition
	_, err := (&Source{}).ExecuteTool(context.Background(), cfg, r)
	assert.ErrorContains(t, err, "already exists")
}

func TestOpenPullRequestFingerprintReturnsTheOpenOne(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)
	params := map[string]any{"repo": "pipelines", "title": "Print two", "fingerprint": "orders-count-01", "path_1": "orders.py", "old_1": "print(1)", "new_1": "print(2)"}
	planExecute(t, f, cfg, req(toolOpenPullRequest, params))
	writes := len(f.wrote())
	plan, _ := planExecute(t, f, cfg, pluginsdk.ToolRequest{Tool: toolOpenPullRequest, Params: params, Identity: "user:other@example.com", Origin: "task_run:11111111-2222-3333-4444-555555555555"})
	assert.Contains(t, plan.Summary, "Nothing to change")
	assert.Len(t, f.wrote(), writes, "nothing written the second time")
}

func TestOpenPullRequestRefusals(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)
	for name, tc := range map[string]struct {
		params map[string]any
		code   codes.Code
		cfg    map[string]any
	}{
		"CI path":         {params: map[string]any{"path_1": ".gitea/workflows/ci.yml", "old_1": "CI", "new_1": "Pwned"}, code: codes.PermissionDenied},
		"forgejo CI path": {params: map[string]any{"path_1": ".Forgejo/Workflows/x.yml", "old_1": "a", "new_1": "b"}, code: codes.PermissionDenied},
		"traversal":       {params: map[string]any{"path_1": "a/../orders.py", "old_1": "print(1)", "new_1": "print(2)"}, code: codes.InvalidArgument},
		"git dir":         {params: map[string]any{"path_1": ".git/config", "old_1": "a", "new_1": "b"}, code: codes.InvalidArgument},
		"old not found":   {params: map[string]any{"path_1": "orders.py", "old_1": "print(9)", "new_1": "print(2)"}, code: codes.Unknown},
		"too many edits": {params: map[string]any{"path_1": "orders.py", "old_1": "print(1)", "new_1": "print(2)", "path_2": "orders.py", "old_2": "import os", "new_2": "import sys"},
			code: codes.Unknown, cfg: toolConfig(f, map[string]any{"repos": []any{"pipelines"}, "max_edits": 1})},
	} {
		t.Run(name, func(t *testing.T) {
			p := map[string]any{"repo": "pipelines", "title": "Change"}
			for k, v := range tc.params {
				p[k] = v
			}
			c := cfg
			if tc.cfg != nil {
				c = tc.cfg
			}
			err := planErr(t, f, c, req(toolOpenPullRequest, p))
			assert.Equal(t, tc.code, codeOf(err), err.Error())
		})
	}
	assert.Empty(t, f.wrote())

	// CI changes are allowed only when the runner says so.
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f, map[string]any{"repos": []any{"pipelines"}, "allow_ci_changes": true}),
		req(toolOpenPullRequest, map[string]any{"repo": "pipelines", "title": "CI", "path_1": ".gitea/workflows/ci.yml", "old_1": "CI", "new_1": "Checks"}))
	assert.NoError(t, err)
}

func TestClosePullRequestNotOurs(t *testing.T) {
	f := seedFake(t)
	err := planErr(t, f, toolConfig(f, nil), req(toolClosePullRequest, map[string]any{"repo": "pipelines", "number": 1}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestIssueOpenCloseReopen(t *testing.T) {
	f := seedFake(t)
	cfg := toolConfig(f, nil)
	_, res := planExecute(t, f, cfg, req(toolOpenIssue, map[string]any{"repo": "pipelines", "title": "Late load", "body": "orders_daily is late", "fingerprint": "late-load-0001"}))
	require.NotNil(t, res.Undo)
	n := res.Undo.Params["number"]

	// The same finding again returns the open issue.
	plan, _ := planExecute(t, f, cfg, req(toolOpenIssue, map[string]any{"repo": "pipelines", "title": "Late load", "fingerprint": "late-load-0001"}))
	assert.Contains(t, plan.Summary, "Nothing to change")

	_, closed := planExecute(t, f, cfg, req(toolCloseIssue, map[string]any{"repo": "pipelines", "number": n}))
	require.NotNil(t, closed.Undo)
	assert.Equal(t, toolReopenIssue, closed.Undo.Tool)

	// A closed finding is not reported again.
	err := planErr(t, f, cfg, req(toolOpenIssue, map[string]any{"repo": "pipelines", "title": "Late load", "fingerprint": "late-load-0001"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	planExecute(t, f, cfg, req(toolReopenIssue, map[string]any{"repo": "pipelines", "number": n}))

	// Someone else's issue is not the plugin's to close.
	err = planErr(t, f, cfg, req(toolCloseIssue, map[string]any{"repo": "pipelines", "number": 2}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestLabels(t *testing.T) {
	f := seedFake(t)
	f.repos["pipelines"].labels = append(f.repos["pipelines"].labels, label{ID: 3, Name: "needs-review"})
	cfg := toolConfig(f, nil)

	plan, res := planExecute(t, f, cfg, req(toolAddLabel, map[string]any{"repo": "pipelines", "number": 2, "label": "needs-review"}))
	assert.JSONEq(t, `{"labels":["data-quality"]}`, string(plan.Before))
	assert.JSONEq(t, `{"labels":["data-quality","needs-review"]}`, string(plan.After))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveLabel, res.Undo.Tool)
	_, back := planExecute(t, f, cfg, req(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []string{"data-quality"}, labelNames(f.repos["pipelines"].issues[1].Labels))
	assert.Equal(t, toolAddLabel, back.Undo.Tool)

	// An organisation's label works on a pull request too.
	planExecute(t, f, cfg, req(toolAddLabel, map[string]any{"repo": "pipelines", "number": 1, "label": "org-wide"}))

	for name, r := range map[string]pluginsdk.ToolRequest{
		"exclusive":     req(toolAddLabel, map[string]any{"repo": "pipelines", "number": 2, "label": "kind/bug"}),
		"missing label": req(toolAddLabel, map[string]any{"repo": "pipelines", "number": 2, "label": "nope"}),
		"already there": req(toolAddLabel, map[string]any{"repo": "pipelines", "number": 2, "label": "data-quality"}),
		"not there":     req(toolRemoveLabel, map[string]any{"repo": "pipelines", "number": 2, "label": "needs-review"}),
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, codes.FailedPrecondition, codeOf(planErr(t, f, cfg, r)))
		})
	}
}

func execRead(t *testing.T, f *fakeGitea, cfg map[string]any, tool string, params map[string]any) map[string]any {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(context.Background(), cfg, req(tool, params))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out
}

func TestReads(t *testing.T) {
	f := seedFake(t)
	// Reads need no entry in tools.repos.
	cfg := toolConfig(f, map[string]any{})

	file := execRead(t, f, cfg, toolReadFile, map[string]any{"repo": "pipelines", "path": "orders.py"})
	assert.Equal(t, "import os\nprint(1)\n", file["content"])
	assert.Equal(t, "main", file["ref"])

	pr := execRead(t, f, cfg, toolReadPullRequest, map[string]any{"repo": "pipelines", "number": 1})
	assert.Equal(t, "Dedupe orders", pr["title"])
	assert.Equal(t, "feature/dedupe", pr["head"])
	assert.Len(t, pr["files"], 1)

	is := execRead(t, f, cfg, toolReadIssue, map[string]any{"repo": "pipelines", "number": 2})
	assert.Equal(t, "Daily totals are high.", is["body"])
	assert.Equal(t, []any{"data-quality"}, is["labels"])

	list := execRead(t, f, cfg, toolListPullRequests, map[string]any{"repo": "pipelines"})
	assert.Equal(t, "open", list["state"])
	assert.Len(t, list["pull_requests"], 1)

	assert.Empty(t, f.wrote())

	// A private repository the discovery settings leave out cannot be read.
	_, err := (&Source{}).ExecuteTool(context.Background(), cfg, req(toolReadFile, map[string]any{"repo": "secrets", "path": "README.md"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = (&Source{}).ExecuteTool(context.Background(), cfg, req(toolReadFile, map[string]any{"repo": "pipelines", "path": "../etc/passwd"}))
	assert.Error(t, err)
}

func TestReadsAreNeverPlanned(t *testing.T) {
	f := seedFake(t)
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f, nil), req(toolReadFile, map[string]any{"repo": "pipelines", "path": "orders.py"}))
	assert.ErrorContains(t, err, "only reads")
}

func TestToolRequestsNeedATaskRun(t *testing.T) {
	f := seedFake(t)
	r := req(toolCommentIssue, map[string]any{"repo": "pipelines", "number": 2, "body": "x"})
	r.Origin = "cli"
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f, nil), r)
	assert.ErrorContains(t, err, "not a task run")
}

func TestFooterNamesOnlyATaskRun(t *testing.T) {
	assert.Contains(t, footer("Posted", origin), "(task run 0f8fad5b-d9cb-469f-a165-70867728950e)")
	assert.NotContains(t, footer("Posted", "task_run:](javascript:x)"), "javascript")
	assert.Equal(t, "body", withoutFooter("body"+footer("Posted", origin)))
}
