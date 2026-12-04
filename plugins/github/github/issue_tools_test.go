package github

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openIssueRequest(origin, fingerprint string) pluginsdk.ToolRequest {
	req := request(toolOpenIssue, map[string]any{"repo": "pipelines", "title": "Orders has null ids", "body": "Since run 12, orders.id is null in 3% of rows."})
	if fingerprint != "" {
		req.Params["fingerprint"] = fingerprint
	}
	req.Origin = origin
	return req
}

func TestOpenIssueAndUndo(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	plan, result := planAndExecute(t, f, e, openIssueRequest("task_run:42", ""))
	assert.Contains(t, plan.Diff, "Orders has null ids")
	require.Len(t, f.repos["pipelines"].issues, 1)
	is := f.repos["pipelines"].issues[0]
	body := is["body"].(string)
	assert.True(t, strings.HasPrefix(body, "Since run 12, orders.id is null in 3% of rows.\n\n---\n<sub>Reported by Marmot</sub>\n"+commentMarker+"\n"+issueKeyMarker), body)

	// Executing the same request again returns the issue it opened.
	req := openIssueRequest("task_run:42", "")
	plan, again := planAndExecute(t, f, e, req)
	assert.Contains(t, plan.Summary, "already reported as #500")
	assert.Nil(t, again.Undo)
	assert.Len(t, f.repos["pipelines"].issues, 1)

	require.Equal(t, toolCloseIssue, result.Undo.Tool)
	_, closed := planAndExecute(t, f, e, stamped(result.Undo))
	assert.Equal(t, "closed", is["state"])
	assert.Equal(t, "not_planned", is["state_reason"])
	planAndExecute(t, f, e, stamped(closed.Undo))
	assert.Equal(t, "open", is["state"])
}

func TestOpenIssueFingerprint(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	planAndExecute(t, f, e, openIssueRequest("task_run:1", fingerprint))
	plan, _ := planAndExecute(t, f, e, openIssueRequest("task_run:2", fingerprint))
	assert.Contains(t, plan.Summary, "already reported")
	assert.Len(t, f.repos["pipelines"].issues, 1, "one issue per finding, whoever asks")

	f.repos["pipelines"].issues[0]["state"] = "closed"
	_, err := e.Plan(context.Background(), openIssueRequest("task_run:3", fingerprint))
	require.ErrorContains(t, err, "already reported and closed")

	// A copy of the marker in someone else's issue does not count.
	other := "different-finding-1234"
	f.repos["pipelines"].issues = append(f.repos["pipelines"].issues, map[string]any{"number": 900, "state": "open", "title": "x",
		"user": map[string]any{"login": "mallory"}, "body": commentMarker + "\n" + issueKeyMarker + other + " -->"})
	planAndExecute(t, f, e, openIssueRequest("task_run:4", other))
	assert.Len(t, f.repos["pipelines"].issues, 3)
	_, err = e.Plan(context.Background(), request(toolCloseIssue, map[string]any{"repo": "pipelines", "number": int64(900)}))
	require.ErrorIs(t, err, ErrNotOurs)
}

func TestOpenIssueNeedsToKnowWhoItIs(t *testing.T) {
	f := toolFixture(t)
	f.login = ""
	_, err := writeEngine(t, f, nil).Plan(context.Background(), openIssueRequest("task_run:1", fingerprint))
	require.ErrorIs(t, err, ErrNotOurs)

	e := testEngine(t, f, map[string]any{"app_slug": "marmot-app", "tools": map[string]any{"repos": []string{"pipelines"}}})
	planAndExecute(t, f, e, openIssueRequest("task_run:1", fingerprint))
	plan, _ := planAndExecute(t, f, e, openIssueRequest("task_run:2", fingerprint))
	assert.Contains(t, plan.Summary, "already reported", "the app's bot is the author")
}

func TestCommentOnIssueAndDelete(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	_, opened := planAndExecute(t, f, e, openIssueRequest("task_run:1", ""))
	number := opened.Undo.Params["number"].(int64)

	_, result := planAndExecute(t, f, e, request(toolCommentIssue, map[string]any{"repo": "pipelines", "number": number, "body": "Still happening in run 13."}))
	require.Equal(t, toolDeleteIssueComment, result.Undo.Tool)
	id := result.Undo.Params["comment_id"].(int64)
	assert.True(t, strings.HasSuffix(f.comments[id].body, commentMarker))

	_, deleted := planAndExecute(t, f, e, stamped(result.Undo))
	assert.Empty(t, f.comments)
	assert.Equal(t, "Still happening in run 13.", deleted.Undo.Params["body"])
	require.NoError(t, pluginsdk.ValidateParams(specNamed(t, toolCommentIssue), deleted.Undo.Params))
}

func TestIssueToolsLeavePullRequestsAlone(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	number := openOne(t, f, e)
	_, err := e.Plan(context.Background(), request(toolCommentIssue, map[string]any{"repo": "pipelines", "number": number, "body": "x"}))
	require.ErrorContains(t, err, "is a pull request")
	_, err = e.Plan(context.Background(), request(toolCloseIssue, map[string]any{"repo": "pipelines", "number": number}))
	require.ErrorContains(t, err, "is a pull request")

	_, result := planAndExecute(t, f, e, request(toolComment, map[string]any{"repo": "pipelines", "number": number, "body": "on the PR"}))
	_, err = e.Plan(context.Background(), request(toolDeleteIssueComment, map[string]any{"repo": "pipelines", "comment_id": result.Undo.Params["comment_id"]}))
	require.ErrorContains(t, err, "on a pull request")
}

func TestCommentOnIssueRefusesAChangedIssue(t *testing.T) {
	f := toolFixture(t)
	e := writeEngine(t, f, nil)
	_, opened := planAndExecute(t, f, e, openIssueRequest("task_run:1", ""))
	req := request(toolCommentIssue, map[string]any{"repo": "pipelines", "number": opened.Undo.Params["number"], "body": "x"})
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	f.repos["pipelines"].issues[0]["updated_at"] = f.tick()
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Empty(t, f.comments)
}
