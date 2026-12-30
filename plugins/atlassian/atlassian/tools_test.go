package atlassian

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestToolManifestIsValid(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	assert.Equal(t, pluginsdk.ManifestDigest(specs), pluginsdk.ManifestDigest((&Source{}).Tools()), "the manifest must not vary between calls")
	names := map[string]bool{}
	for _, s := range specs {
		names[s.Name] = true
	}
	for _, n := range []string{"get_issue", "search_issues", "create_issue", "add_comment", "transition_issue", "assign_issue", "add_label", "remove_label", "link_issues", "search_pages", "create_draft_page", "update_draft_page"} {
		assert.True(t, names[n], "tool %s", n)
	}
}

// plan plans a request through the Source, as Serve would after its checks.
func plan(t *testing.T, f *toolFake, tools map[string]any, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	t.Helper()
	req.DryRun = true
	return (&Source{}).PlanTool(context.Background(), f.config(tools), req)
}

func execute(t *testing.T, f *toolFake, tools map[string]any, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	t.Helper()
	return (&Source{}).ExecuteTool(context.Background(), f.config(tools), req)
}

// run plans a write and executes it against the plan's precondition.
func run(t *testing.T, f *toolFake, req pluginsdk.ToolRequest) *pluginsdk.ToolResult {
	t.Helper()
	p, err := plan(t, f, nil, req)
	require.NoError(t, err)
	req.Precondition = p.Precondition
	res, err := execute(t, f, nil, req)
	require.NoError(t, err)
	return res
}

func code(err error) codes.Code { return status.Code(err) }

func TestNothingIsAllowedWithoutAnAllowList(t *testing.T) {
	f := newToolFake(t)
	none := map[string]any{}
	_, err := plan(t, f, none, request(toolAddComment, map[string]any{"issue_key": "ENG-1", "text": "hi"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = plan(t, f, none, request(toolCreateIssue, map[string]any{"project_key": "ENG", "issue_type": "Bug", "summary": "x"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = execute(t, f, none, request(toolSearchIssues, map[string]any{}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = execute(t, f, none, request(toolGetIssue, map[string]any{"issue_key": "ENG-1"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = plan(t, f, none, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "x", "body": "y"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = execute(t, f, none, request(toolSearchPages, map[string]any{"cql": "type = page"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.writes)
}

func TestGetIssue(t *testing.T) {
	f := newToolFake(t)
	res, err := execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": "ENG-1", "comments": 1}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Issue    map[string]any   `json:"issue"`
		Comments []map[string]any `json:"comments"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Grace Hopper", out.Issue["assignee"])
	assert.Equal(t, "acc-grace", out.Issue["assignee_account_id"])
	assert.Equal(t, "Ada Lovelace", out.Issue["reporter"])
	assert.Contains(t, out.Issue["description"], "three hours late")
	require.Len(t, out.Comments, 1)
	assert.Equal(t, "Ada Lovelace", out.Comments[0]["author"])

	_, err = execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": "SEC-1"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": "ENG-404"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestSearchIssuesIsBounded(t *testing.T) {
	f := newToolFake(t)
	res, err := execute(t, f, nil, request(toolSearchIssues, map[string]any{"jql": `status = "To Do" order by created`}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, `project in ("ENG") AND (status = "To Do") order by created`, f.queries[len(f.queries)-1])
	assert.Contains(t, string(res.Output), `"ENG-1"`)
	assert.NotContains(t, string(res.Output), "SEC-1", "an issue outside the allowed projects is dropped whatever Jira returns")

	for _, jql := range []string{`status = Done) OR (project = SEC`, `summary ~ "open`, `a = 1 ORDER BY x ORDER BY y`, `(a = 1`} {
		_, err := execute(t, f, nil, request(toolSearchIssues, map[string]any{"jql": jql}))
		assert.Equal(t, codes.FailedPrecondition, code(err), jql)
	}
}

func TestCreateIssueAndItsUndo(t *testing.T) {
	f := newToolFake(t)
	req := request(toolCreateIssue, map[string]any{"project_key": "ENG", "issue_type": "bug", "summary": "Orders late again", "description": "Seen at 09:00.\n\n- check the loader", "priority": "Highest"})
	p, err := plan(t, f, nil, req)
	require.NoError(t, err)
	assert.Contains(t, p.Summary, "Create a Bug in ENG")
	assert.Empty(t, f.writes, "planning writes nothing")

	req.Precondition = p.Precondition
	res, err := execute(t, f, nil, req)
	require.NoError(t, err)
	posts := f.writesTo("POST", "/rest/api/3/issue")
	require.Len(t, posts, 1)
	fields := posts[0].Body["fields"].(map[string]any)
	assert.Equal(t, map[string]any{"id": "1"}, fields["priority"])
	assert.Contains(t, mustJSON(fields["description"]), issueFooterPrefix+"0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10")
	assert.Contains(t, mustJSON(posts[0].Body["properties"]), createdByProperty)
	assert.Contains(t, posts[0].UA, testOrigin)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteIssue, res.Undo.Tool)
	key := res.Undo.Params["issue_key"].(string)

	undo := run(t, f, request(toolDeleteIssue, res.Undo.Params))
	assert.NotContains(t, f.issues, key)
	require.NotNil(t, undo.Undo)
	assert.Equal(t, toolCreateIssue, undo.Undo.Tool)
	assert.Equal(t, "Orders late again", undo.Undo.Params["summary"])
	assert.NotContains(t, undo.Undo.Params["description"], issueFooterPrefix, "restoring does not stack footers")
	assert.Contains(t, undo.Undo.Params["description"], "check the loader")
	assert.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[0], undo.Undo.Params))
}

func TestCreateIssueIsCheckedAgainstCreateMeta(t *testing.T) {
	f := newToolFake(t)
	for name, params := range map[string]map[string]any{
		"unknown type":           {"project_key": "ENG", "issue_type": "Epic", "summary": "x"},
		"required field unset":   {"project_key": "ENG", "issue_type": "Incident", "summary": "x"},
		"priority not offered":   {"project_key": "ENG", "issue_type": "Bug", "summary": "x", "priority": "Meh"},
		"subtask with no parent": {"project_key": "ENG", "issue_type": "Sub-task", "summary": "x"},
	} {
		_, err := plan(t, f, nil, request(toolCreateIssue, params))
		assert.Equal(t, codes.FailedPrecondition, code(err), name)
	}
	_, err := plan(t, f, nil, request(toolCreateIssue, map[string]any{"project_key": "ENG", "issue_type": "Bug", "summary": "x", "parent_key": "SEC-1"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "a parent outside the allowed projects")
}

func TestDeleteIssueOnlyTakesUntouchedOwnIssues(t *testing.T) {
	f := newToolFake(t)
	_, err := plan(t, f, nil, request(toolDeleteIssue, map[string]any{"issue_key": "ENG-2"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "an issue the plugin did not create")

	res := run(t, f, request(toolCreateIssue, map[string]any{"project_key": "ENG", "issue_type": "Bug", "summary": "Mine"}))
	key := res.Undo.Params["issue_key"].(string)
	run(t, f, request(toolAddComment, map[string]any{"issue_key": key, "text": "worked on"}))
	_, err = plan(t, f, nil, request(toolDeleteIssue, map[string]any{"issue_key": key}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "an issue with activity is not deleted, so the create's undo is unavailable")
	assert.Contains(t, f.issues, key)
}

func TestAddCommentIsIrreversibleAndStampsTheRun(t *testing.T) {
	f := newToolFake(t)
	req := request(toolAddComment, map[string]any{"issue_key": "ENG-1", "text": "Loader restarted."})
	p, err := plan(t, f, nil, req)
	require.NoError(t, err)

	// Someone else comments between the plan and the execution.
	f.issues["ENG-1"].Updated = "2026-12-02T00:00:00.000+0000"
	req.Precondition = p.Precondition
	_, err = execute(t, f, nil, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.writesTo("POST", "/rest/api/3/issue/ENG-1/comment"))

	res := run(t, f, req)
	assert.Nil(t, res.Undo)
	posts := f.writesTo("POST", "/rest/api/3/issue/ENG-1/comment")
	require.Len(t, posts, 1)
	assert.Contains(t, mustJSON(posts[0].Body["body"]), "Posted by Marmot, task run 0f4c1e1a")
}

func TestTransitionIssue(t *testing.T) {
	f := newToolFake(t)
	res := run(t, f, request(toolTransitionIssue, map[string]any{"issue_key": "ENG-2", "to_status": "in progress"}))
	assert.Equal(t, statusDoing, f.issues["ENG-2"].Status)
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"issue_key": "ENG-2", "to_status": "To Do"}, res.Undo.Params)
	assert.Contains(t, mustJSON(f.writesTo("POST", "/rest/api/3/issue/ENG-2/transitions")[0].Body["properties"]), taskRunProperty)

	// Done has no transitions out of it in this workflow, so there is no way back.
	res = run(t, f, request(toolTransitionIssue, map[string]any{"issue_key": "ENG-2", "to_status": "Done"}))
	assert.Nil(t, res.Undo)
	assert.Contains(t, strings.Join(res.Warnings, " "), "cannot be undone")

	_, err := plan(t, f, nil, request(toolTransitionIssue, map[string]any{"issue_key": "ENG-1", "to_status": "Done"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a status no available transition reaches")

	f.transitions[statusToDo.ID] = []map[string]any{transitionTo("12", "Resolve", statusDone, true)}
	_, err = plan(t, f, nil, request(toolTransitionIssue, map[string]any{"issue_key": "ENG-1", "to_status": "Done"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a transition whose screen requires fields")
}

func TestAssignIssuePair(t *testing.T) {
	f := newToolFake(t)
	res := run(t, f, request(toolAssignIssue, map[string]any{"issue_key": "ENG-2", "account_id": "acc-linus"}))
	assert.Equal(t, "acc-linus", f.issues["ENG-2"].Assignee.AccountID)
	assert.Equal(t, map[string]any{"issue_key": "ENG-2", "account_id": unassigned}, res.Undo.Params)
	assert.Contains(t, f.issues["ENG-2"].Properties, taskRunProperty)

	run(t, f, request(toolAssignIssue, res.Undo.Params))
	assert.Nil(t, f.issues["ENG-2"].Assignee)

	_, err := plan(t, f, nil, request(toolAssignIssue, map[string]any{"issue_key": "ENG-2", "account_id": "acc-nobody"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a person the issue cannot be assigned to")
}

func TestLabelPair(t *testing.T) {
	f := newToolFake(t)
	res := run(t, f, request(toolAddLabel, map[string]any{"issue_key": "ENG-1", "label": "needs-triage"}))
	assert.Equal(t, []string{"data", "needs-triage"}, f.issues["ENG-1"].Labels)
	assert.Equal(t, toolRemoveLabel, res.Undo.Tool)
	_, err := plan(t, f, nil, request(toolAddLabel, map[string]any{"issue_key": "ENG-1", "label": "needs-triage"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	run(t, f, request(toolRemoveLabel, res.Undo.Params))
	assert.Equal(t, []string{"data"}, f.issues["ENG-1"].Labels)
}

func TestLinkPair(t *testing.T) {
	f := newToolFake(t)
	res := run(t, f, request(toolLinkIssues, map[string]any{"from_issue": "ENG-1", "to_issue": "ENG-2", "link_type": "blocks"}))
	require.NotNil(t, res.Undo)
	id := res.Undo.Params["link_id"].(string)
	assert.Equal(t, &fakeLink{ID: id, Type: "Blocks", Outward: "ENG-1", Inward: "ENG-2"}, f.links[id])

	_, err := plan(t, f, nil, request(toolLinkIssues, map[string]any{"from_issue": "ENG-2", "to_issue": "ENG-1", "link_type": "Blocks"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a link of that type already joins them, and its undo would remove the existing one")
	_, err = plan(t, f, nil, request(toolLinkIssues, map[string]any{"from_issue": "ENG-1", "to_issue": "SEC-1", "link_type": "Blocks"}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	undo := run(t, f, request(toolUnlinkIssues, res.Undo.Params))
	assert.Empty(t, f.links)
	assert.Equal(t, map[string]any{"from_issue": "ENG-1", "to_issue": "ENG-2", "link_type": "Blocks"}, undo.Undo.Params)
}

func TestDraftPages(t *testing.T) {
	f := newToolFake(t)
	res := run(t, f, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "Orders incident", "body": "# Timeline\n\n- 09:00 late"}))
	require.NotNil(t, res.Undo)
	id := res.Undo.Params["page_id"].(string)
	page := f.pages[id]
	assert.Equal(t, "draft", page.Status)
	assert.Contains(t, page.ADF, draftFooterPrefix)

	upd := run(t, f, request(toolUpdateDraft, map[string]any{"page_id": id, "title": "Orders incident review", "body": "Rewritten"}))
	assert.Equal(t, "Orders incident review", f.pages[id].Title)
	assert.Equal(t, "Orders incident", upd.Undo.Params["title"])
	assert.Contains(t, upd.Undo.Params["body"], "09:00 late")
	assert.NotContains(t, upd.Undo.Params["body"], draftFooterPrefix)
	put := f.writesTo("PUT", "/wiki/api/v2/pages/"+id)
	require.Len(t, put, 1)
	assert.Equal(t, "draft", put[0].Body["status"])

	del := run(t, f, request(toolDeleteDraft, map[string]any{"page_id": id}))
	assert.NotContains(t, f.pages, id)
	assert.Equal(t, toolCreateDraft, del.Undo.Tool)
	assert.Equal(t, "draft=true", f.writesTo("DELETE", "/wiki/api/v2/pages/"+id)[0].Query)

	f.pages["7004"] = &fakePage{ID: "7004", SpaceID: "1002", Title: "Marmot's own", Status: "draft", ADF: adfJSON(textToADF("Text", draftFooterPrefix+"x")), Version: 1}
	_, err := plan(t, f, nil, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "Runbook", "body": "x"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a published page already has the title")
	_, err = plan(t, f, nil, request(toolUpdateDraft, map[string]any{"page_id": "7001", "title": "x", "body": "y"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a published page is never edited")
	_, err = plan(t, f, nil, request(toolDeleteDraft, map[string]any{"page_id": "7002"}))
	assert.Equal(t, codes.NotFound, code(err), "a draft the plugin did not write")
	_, err = plan(t, f, nil, request(toolUpdateDraft, map[string]any{"page_id": "7004", "title": "x", "body": "y"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "a draft outside the allowed spaces")
	assert.Empty(t, f.writesTo("PUT", "/wiki/api/v2/pages/7001"))
}

func TestUpdateDraftIsStaleAfterAnEdit(t *testing.T) {
	f := newToolFake(t)
	id := run(t, f, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "Notes", "body": "First"})).Undo.Params["page_id"].(string)
	req := request(toolUpdateDraft, map[string]any{"page_id": id, "title": "Draft", "body": "Mine now"})
	p, err := plan(t, f, nil, req)
	require.NoError(t, err)
	f.pages[id].ADF = adfJSON(textToADF("Someone kept typing", draftFooterPrefix+"x"))
	req.Precondition = p.Precondition
	_, err = execute(t, f, nil, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.writesTo("PUT", "/wiki/api/v2/pages/"+id))
}

func TestSearchPagesIsBounded(t *testing.T) {
	f := newToolFake(t)
	res, err := execute(t, f, nil, request(toolSearchPages, map[string]any{"cql": `type = page AND text ~ "loader"`}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, `space in ("ENG") AND (type = page AND text ~ "loader")`, f.queries[len(f.queries)-1])
	assert.Contains(t, string(res.Output), `"title":"Runbook"`)
	assert.Contains(t, string(res.Output), "Restart the loader")
	assert.NotContains(t, string(res.Output), "Leaked")
}

func TestToolsConfigIsValidated(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"site_url": "https://acme.atlassian.net", "email": "a@b.c", "token": "t", "tools": map[string]any{"jira_projects": []any{"eng"}}})
	assert.Error(t, err)
	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"site_url": "https://acme.atlassian.net", "email": "a@b.c", "token": "t", "tools": map[string]any{"jira_projects": []any{"ENG"}, "confluence_spaces": []any{"~ada", "ENG"}}})
	assert.NoError(t, err)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
