package linear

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

const origin = "task_run:run-7"

func toolConfig(teams ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testAPIKey, "tools": map[string]any{"teams": teams}}
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

// planAndRun plans a write and executes it against the precondition its plan returned.
func planAndRun(t *testing.T, s *Source, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	return plan, result
}

// undo plans and runs the undo a result returned.
func undo(t *testing.T, s *Source, config pluginsdk.RawConfig, result *pluginsdk.ToolResult) *pluginsdk.ToolResult {
	t.Helper()
	require.NotNil(t, result.Undo)
	_, r := planAndRun(t, s, config, toolReq(result.Undo.Tool, result.Undo.Params))
	return r
}

func code(err error) codes.Code { return status.Code(err) }

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	for _, spec := range ToolSpecs() {
		if spec.Reversibility == pluginsdk.ReversibilityReversible {
			assert.Equal(t, pluginsdk.RiskBounded, spec.Risk, spec.Name)
		}
	}
}

func TestToolsConfigIsChecked(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"token": testAPIKey, "tools": map[string]any{"teams": []string{"ENG"}}})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"token": testAPIKey, "tools": map[string]any{"teams": []string{"not a key"}}})
	assert.ErrorContains(t, err, "tools.teams")
}

func TestNoTeamsAllowsNoWrites(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolCreateIssue, map[string]any{"team": "ENG", "title": "x"}),
		toolReq(toolAddComment, map[string]any{"issue": "ENG-1", "body": "x"}),
		toolReq(toolSetPriority, map[string]any{"issue": "ENG-1", "priority": "low"}),
	} {
		_, err := s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, req)
		assert.Equal(t, codes.PermissionDenied, code(err), req.Tool)
	}
	assert.Empty(t, w.ops, "refused before Linear is asked anything")
	// An allowed team does not open another team's issues.
	_, err := s.PlanTool(context.Background(), toolConfig("OPS"), toolReq(toolSetPriority, map[string]any{"issue": "ENG-1", "priority": "low"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Zero(t, w.mutations())
}

func TestCreateAndDeleteIssue(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("eng")
	req := toolReq(toolCreateIssue, map[string]any{"team": "ENG", "title": "Backfill orders", "description": "Gap on 12 Dec", "priority": "high", "labels": "bug, infra", "project_id": projectID})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	assert.Equal(t, "team:t-eng/labels:l-bug,l-infra/project:"+projectID, plan.Precondition)
	assert.Equal(t, "team/ENG", plan.Target)
	assert.Zero(t, w.mutations(), "only Execute writes")

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	created := w.find("ENG-3")
	require.NotNil(t, created)
	assert.Equal(t, "Gap on 12 Dec\n\nCreated by Marmot, task run run-7", created.Description)
	assert.Equal(t, 2, created.Priority)
	assert.Equal(t, []string{"l-bug", "l-infra"}, created.Labels, "the team's Bug, not another team's")
	assert.Equal(t, projectID, created.Project)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteIssue, result.Undo.Tool)
	assert.Equal(t, "ENG-3", result.Undo.Params["issue"])

	// Undoing deletes it and returns a create that would bring it back, without the old footer.
	back := undo(t, s, config, result)
	assert.True(t, created.Deleted)
	require.NotNil(t, back.Undo)
	assert.Equal(t, toolCreateIssue, back.Undo.Tool)
	assert.Equal(t, map[string]any{"team": "ENG", "title": "Backfill orders", "description": "Gap on 12 Dec", "priority": "high", "labels": "Bug,infra", "project_id": projectID}, back.Undo.Params)
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[0], back.Undo.Params))
}

func TestCreateRefusesUnknownLabelAndForeignProject(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	_, err := s.PlanTool(context.Background(), toolConfig("ENG"), toolReq(toolCreateIssue, map[string]any{"team": "ENG", "title": "x", "labels": "nope"}))
	assert.Equal(t, codes.NotFound, code(err))
	_, err = s.PlanTool(context.Background(), toolConfig("OPS"), toolReq(toolCreateIssue, map[string]any{"team": "OPS", "title": "x", "project_id": projectID}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestDeleteRefusesIssuesNotCreatedByThePlugin(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	_, err := s.PlanTool(context.Background(), toolConfig("ENG"), toolReq(toolDeleteIssue, map[string]any{"issue": "ENG-1"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.ErrorContains(t, err, "not created by this plugin")
}

func TestOwnDescription(t *testing.T) {
	for in, want := range map[string]struct {
		text string
		ours bool
	}{
		"Created by Marmot, task run r1":               {"", true},
		"Body\n\nCreated by Marmot, task run r1\n":     {"Body", true},
		"Body\n\nCreated by Marmot, task run run\\_1":  {"Body", true},
		"Body\n\nCreated by Marmot, task run r1\nmore": {"", false},
		"Body": {"", false},
		"Body\n\nCreated by Marmot, task run r1 and someone": {"", false},
	} {
		text, ours := ownDescription(in)
		assert.Equal(t, want.ours, ours, in)
		assert.Equal(t, want.text, text, in)
	}
}

func TestStalePlanIsRefused(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("ENG")
	req := toolReq(toolTransitionIssue, map[string]any{"issue": "ENG-1", "state": "in progress"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	w.mu.Lock()
	w.find("ENG-1").UpdatedAt = w.stamp()
	w.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Zero(t, w.mutations())
}

func TestTransitionAndUndo(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("ENG")
	plan, result := planAndRun(t, s, config, toolReq(toolTransitionIssue, map[string]any{"issue": "ENG-1", "state": "In Progress"}))
	assert.JSONEq(t, `{"state":"Todo","state_type":"unstarted"}`, string(plan.Before))
	assert.Equal(t, "s-doing", w.find("ENG-1").State)
	assert.Equal(t, map[string]any{"issue": "ENG-1", "state": "Todo"}, result.Undo.Params)
	undo(t, s, config, result)
	assert.Equal(t, "s-todo", w.find("ENG-1").State)

	_, err := s.PlanTool(context.Background(), config, toolReq(toolTransitionIssue, map[string]any{"issue": "ENG-1", "state": "Todo"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already there")
	_, err = s.PlanTool(context.Background(), config, toolReq(toolTransitionIssue, map[string]any{"issue": "ENG-1", "state": "Shipped"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestAssignAndUndo(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("ENG")
	_, result := planAndRun(t, s, config, toolReq(toolAssignIssue, map[string]any{"issue": "ENG-1", "assignee": "Alice"}))
	assert.Equal(t, "0000000a-0000-4000-8000-000000000001", w.find("ENG-1").Assignee)
	assert.JSONEq(t, `{"assignee":"alice"}`, string(result.After))
	assert.Equal(t, "none", result.Undo.Params["assignee"])
	undo(t, s, config, result)
	assert.Equal(t, "", w.find("ENG-1").Assignee)

	_, result = planAndRun(t, s, config, toolReq(toolAssignIssue, map[string]any{"issue": "ENG-2", "assignee": "none"}))
	assert.Equal(t, "", w.find("ENG-2").Assignee)
	assert.Equal(t, "0000000a-0000-4000-8000-000000000001", result.Undo.Params["assignee"])
	undo(t, s, config, result)
	assert.Equal(t, "0000000a-0000-4000-8000-000000000001", w.find("ENG-2").Assignee)

	_, err := s.PlanTool(context.Background(), config, toolReq(toolAssignIssue, map[string]any{"issue": "ENG-1", "assignee": "bob"}))
	assert.Equal(t, codes.NotFound, code(err), "a deactivated user is not offered")
	_, err = s.PlanTool(context.Background(), config, toolReq(toolAssignIssue, map[string]any{"issue": "ENG-1", "assignee": "0000000b-0000-4000-8000-000000000002"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestSetPriorityAndUndo(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("ENG")
	_, result := planAndRun(t, s, config, toolReq(toolSetPriority, map[string]any{"issue": "ENG-1", "priority": "urgent"}))
	assert.Equal(t, 1, w.find("ENG-1").Priority)
	assert.Equal(t, "high", result.Undo.Params["priority"])
	undo(t, s, config, result)
	assert.Equal(t, 2, w.find("ENG-1").Priority)
}

func TestLabelPair(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("ENG")
	_, result := planAndRun(t, s, config, toolReq(toolAddLabel, map[string]any{"issue": "ENG-1", "label": "Infra"}))
	assert.Equal(t, []string{"l-bug", "l-infra"}, w.find("ENG-1").Labels)
	assert.Equal(t, toolRemoveLabel, result.Undo.Tool)
	back := undo(t, s, config, result)
	assert.Equal(t, []string{"l-bug"}, w.find("ENG-1").Labels)
	assert.Equal(t, toolAddLabel, back.Undo.Tool)

	_, err := s.PlanTool(context.Background(), config, toolReq(toolAddLabel, map[string]any{"issue": "ENG-1", "label": "bug"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), config, toolReq(toolRemoveLabel, map[string]any{"issue": "ENG-1", "label": "infra"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestLinkPair(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	config := toolConfig("ENG")
	params := map[string]any{"issue": "ENG-1", "related_issue": "ENG-2", "type": "blocks"}
	_, result := planAndRun(t, s, config, toolReq(toolLinkIssues, params))
	require.Len(t, w.relations, 1)
	assert.Equal(t, fakeRelation{ID: "r-1", From: "i-1", To: "i-2", Type: "blocks"}, w.relations[0])
	assert.Equal(t, toolUnlinkIssues, result.Undo.Tool)
	assert.Equal(t, params, result.Undo.Params)

	_, err := s.PlanTool(context.Background(), config, toolReq(toolLinkIssues, params))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already linked")

	back := undo(t, s, config, result)
	assert.Empty(t, w.relations)
	assert.Equal(t, toolLinkIssues, back.Undo.Tool)

	// Both ends must be in allowed teams.
	_, err = s.PlanTool(context.Background(), config, toolReq(toolLinkIssues, map[string]any{"issue": "ENG-1", "related_issue": "OPS-1", "type": "related"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestAddCommentIsIrreversibleAndSigned(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	_, result := planAndRun(t, s, toolConfig("ENG"), toolReq(toolAddComment, map[string]any{"issue": "ENG-1", "body": "Seen in the orders backfill."}))
	require.Len(t, w.comments, 1)
	assert.Equal(t, "Seen in the orders backfill.\n\nPosted by Marmot, task run run-7", w.comments[0]["body"])
	assert.Equal(t, "i-1", w.comments[0]["issueId"])
	assert.Nil(t, result.Undo)
	assert.Contains(t, result.Warnings, "Linear notifies the issue's subscribers of the comment.")
}

func TestToolsSendTheTaskRunInTheUserAgent(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	planAndRun(t, s, toolConfig("ENG"), toolReq(toolSetPriority, map[string]any{"issue": "ENG-1", "priority": "low"}))
	require.NotEmpty(t, w.agents)
	for _, a := range w.agents {
		assert.Equal(t, "marmot-plugin-linear/tools (origin task_run:run-7)", a)
	}
}

func TestGetIssue(t *testing.T) {
	w := newWorkspace(t)
	w.find("ENG-1").Description = strings.Repeat("d", maxDescriptionOutput+100)
	s := &Source{endpoint: w.srv.URL}
	result, err := s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, toolReq(toolGetIssue, map[string]any{"issue": "eng-1", "comments": 2}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out issueSummary
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, "ENG-1", out.Identifier)
	assert.Equal(t, "high", out.Priority)
	assert.Equal(t, "Todo", out.State)
	assert.Equal(t, []string{"Bug"}, out.Labels)
	assert.Len(t, out.Description, maxDescriptionOutput)
	require.Len(t, out.Comments, 2)
	assert.Equal(t, "second", out.Comments[0]["body"], "most recent first")
	assert.Equal(t, "alice", out.Comments[1]["author"], "display name, not the full name")
	assert.Equal(t, float64(2), w.vars[0]["comments"])

	_, err = s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, toolReq(toolGetIssue, map[string]any{"issue": "ENG-99"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestSearchIssuesBuildsATypedFilter(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	result, err := s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, toolReq(toolSearchIssues, map[string]any{
		"team": "ENG", "state_type": "started", "label": "Bug", "priority": "urgent", "text": "deploy", "limit": 10,
	}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out struct {
		Issues []issueSummary `json:"issues"`
		More   bool           `json:"more"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Len(t, out.Issues, 3)
	assert.True(t, out.More)
	assert.Empty(t, out.Issues[0].Description, "search returns no descriptions")
	filter, err := json.Marshal(w.vars[0]["filter"])
	require.NoError(t, err)
	assert.JSONEq(t, `{"and":[
		{"team":{"key":{"eqIgnoreCase":"ENG"}}},
		{"state":{"type":{"eq":"started"}}},
		{"labels":{"some":{"name":{"eqIgnoreCase":"Bug"}}}},
		{"priority":{"eq":1}},
		{"or":[{"title":{"containsIgnoreCase":"deploy"}},{"description":{"containsIgnoreCase":"deploy"}}]},
		{"team":{"or":[{"visibility":{"eq":"public"}}]}}
	]}`, string(filter))
	assert.Equal(t, float64(10), w.vars[0]["first"])

	_, err = s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, toolReq(toolSearchIssues, map[string]any{}))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"and": []any{map[string]any{"team": map[string]any{"or": []any{map[string]any{"visibility": map[string]any{"eq": "public"}}}}}}}, w.vars[1]["filter"])
	assert.Equal(t, float64(defaultSearchLimit), w.vars[1]["first"])
}

func TestReadsAreRefusedAsPlans(t *testing.T) {
	s := &Source{}
	_, err := s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, toolReq(toolGetIssue, map[string]any{"issue": "ENG-1"}))
	assert.Error(t, err)
}

func TestLinearErrorsMapToCodes(t *testing.T) {
	w := newWorkspace(t)
	s := &Source{endpoint: w.srv.URL}
	w.errNext = "AUTHENTICATION_ERROR"
	_, err := s.PlanTool(context.Background(), toolConfig("ENG"), toolReq(toolSetPriority, map[string]any{"issue": "ENG-1", "priority": "low"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.NotContains(t, err.Error(), testAPIKey)
}
