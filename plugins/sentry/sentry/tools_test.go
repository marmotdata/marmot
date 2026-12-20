package sentry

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

const origin = "task_run:6f1c2d3e-0000-4000-8000-000000000001"

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	for _, s := range ToolSpecs() {
		if !s.ReadOnly() {
			assert.Equal(t, pluginsdk.RiskBounded, s.Risk, s.Name)
			assert.Equal(t, pluginsdk.ReversibilityReversible, s.Reversibility, s.Name)
		}
	}
}

func toolConfig(f *fakeSentry, extra map[string]any) pluginsdk.RawConfig {
	cfg := map[string]any{"tools": map[string]any{"projects": []any{"acme/checkout"}}}
	for k, v := range extra {
		cfg[k] = v
	}
	return f.config(cfg)
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ops@example.com", Origin: origin}
}

// planAndRun plans a write, executes it against the plan's precondition and returns the result.
func planAndRun(t *testing.T, s *Source, cfg pluginsdk.RawConfig, r pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), cfg, r)
	require.NoError(t, err)
	r.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), cfg, r)
	require.NoError(t, err)
	return plan, result
}

func code(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestResolveAndUndo(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", nil)
	s, cfg := f.source(), toolConfig(f, nil)

	plan, result := planAndRun(t, s, cfg, req(toolResolve, map[string]any{"organization": "acme", "issue_id": "42"}))
	assert.Equal(t, "issue/acme/42", plan.Target)
	assert.JSONEq(t, `{"status":"unresolved"}`, string(plan.Before))
	assert.Equal(t, "resolved", f.issues["42"]["status"])
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolUnresolve, result.Undo.Tool)
	assert.Equal(t, []string{"PUT /organizations/acme/issues/42/"}, f.writes)

	// Planning again shows the issue is no longer unresolved.
	_, err := s.PlanTool(context.Background(), cfg, req(toolResolve, map[string]any{"organization": "acme", "issue_id": "42"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	undo := req(result.Undo.Tool, result.Undo.Params)
	_, back := planAndRun(t, s, cfg, undo)
	assert.Equal(t, "unresolved", f.issues["42"]["status"])
	assert.Equal(t, toolResolve, back.Undo.Tool)
}

func TestStalePlanIsRefused(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", nil)
	s, cfg := f.source(), toolConfig(f, nil)
	r := req(toolResolve, map[string]any{"organization": "acme", "issue_id": "42"})
	plan, err := s.PlanTool(context.Background(), cfg, r)
	require.NoError(t, err)
	// Someone assigns the issue between plan and execute.
	f.issues["42"]["assignedTo"] = map[string]any{"type": "user", "id": "7", "name": "Grace"}
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, r)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.writes)
}

func TestWritesNeedAnAllowedProject(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", map[string]any{"project": map[string]any{"id": "102", "slug": "storefront"}})
	s := f.source()
	_, err := s.PlanTool(context.Background(), toolConfig(f, nil), req(toolResolve, map[string]any{"organization": "acme", "issue_id": "42"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(context.Background(), f.config(nil), req(toolResolve, map[string]any{"organization": "acme", "issue_id": "42"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "no tools.projects allows no changes")
	_, err = s.PlanTool(context.Background(), toolConfig(f, map[string]any{"organizations": []any{"other"}}), req(toolResolve, map[string]any{"organization": "acme", "issue_id": "42"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "an organization outside the config is not read")
	assert.Empty(t, f.writes)
}

func TestAssignAndUndoRestoresPreviousAssignee(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", nil)
	f.routes["GET /teams/acme/payments/"] = map[string]any{"id": "11", "slug": "payments", "name": "Payments"}
	f.routes["GET /organizations/acme/members/"] = []any{
		map[string]any{"id": "m1", "email": "pending@example.com", "user": nil},
		map[string]any{"id": "m2", "email": "ada@example.com", "user": map[string]any{"id": "7", "email": "ada@example.com"}},
	}
	s, cfg := f.source(), toolConfig(f, nil)

	plan, result := planAndRun(t, s, cfg, req(toolAssign, map[string]any{"organization": "acme", "issue_id": "42", "assignee": "team:payments"}))
	assert.JSONEq(t, `{"assignee":"none"}`, string(plan.Before))
	assert.JSONEq(t, `{"assignee":"team:payments"}`, string(plan.After))
	require.NotNil(t, result.Undo)
	assert.Equal(t, "none", result.Undo.Params["assignee"])

	_, result = planAndRun(t, s, cfg, req(toolAssign, map[string]any{"organization": "acme", "issue_id": "42", "assignee": "user:ADA@example.com"}))
	assert.Equal(t, map[string]any{"type": "user", "id": "7", "name": "Ada Lovelace", "email": "ada@example.com"}, f.issues["42"]["assignedTo"])
	assert.Equal(t, "team:payments", result.Undo.Params["assignee"], "the undo puts the team back")

	_, result = planAndRun(t, s, cfg, req(toolAssign, result.Undo.Params))
	assert.Equal(t, "user:7", result.Undo.Params["assignee"])
	assert.Equal(t, "team", f.issues["42"]["assignedTo"].(map[string]any)["type"])

	_, err := s.PlanTool(context.Background(), cfg, req(toolAssign, map[string]any{"organization": "acme", "issue_id": "42", "assignee": "user:pending@example.com"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "an invitation not yet accepted cannot be assigned")
	_, err = s.PlanTool(context.Background(), cfg, req(toolAssign, map[string]any{"organization": "acme", "issue_id": "42", "assignee": "team:ghosts"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, req(toolAssign, map[string]any{"organization": "acme", "issue_id": "42", "assignee": "team:payments"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already assigned")
}

func TestIgnoreAndUnignore(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", nil)
	s, cfg := f.source(), toolConfig(f, nil)

	_, result := planAndRun(t, s, cfg, req(toolIgnore, map[string]any{"organization": "acme", "issue_id": "42", "minutes": 60}))
	assert.Equal(t, "ignored", f.issues["42"]["status"])
	assert.JSONEq(t, `{"status":"ignored","ignore_until":"2026-12-20T13:00:00Z"}`, string(result.After))
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolUnignore, result.Undo.Tool)

	_, back := planAndRun(t, s, cfg, req(result.Undo.Tool, result.Undo.Params))
	assert.Equal(t, "unresolved", f.issues["42"]["status"])
	require.NotNil(t, back.Undo)
	assert.Equal(t, int64(60), back.Undo.Params["minutes"], "the undo ignores it again for the time that was left")

	_, err := s.PlanTool(context.Background(), cfg, req(toolIgnore, map[string]any{"organization": "acme", "issue_id": "42", "minutes": 5}))
	assert.Error(t, err, "below the bound")

	f.seedIssue("43", map[string]any{"status": "ignored", "substatus": "archived_forever"})
	_, err = s.PlanTool(context.Background(), cfg, req(toolUnignore, map[string]any{"organization": "acme", "issue_id": "43"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "an issue ignored forever could not be put back")
}

func TestCommentAndDelete(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", nil)
	f.comments["42"] = []map[string]any{{"id": "1", "type": "note", "data": map[string]any{"text": "someone else's"}}}
	s, cfg := f.source(), toolConfig(f, nil)

	_, result := planAndRun(t, s, cfg, req(toolComment, map[string]any{"organization": "acme", "issue_id": "42", "text": "Root cause: a zero total.\nSee the runbook."}))
	require.NotNil(t, result.Undo)
	id := result.Undo.Params["comment_id"].(string)
	text := f.comments["42"][1]["data"].(map[string]any)["text"].(string)
	assert.True(t, strings.HasSuffix(text, "\n\n[Posted by Marmot, task_run:6f1c2d3e-0000-4000-8000-000000000001]"), text)

	_, err := s.PlanTool(context.Background(), cfg, req(toolDeleteComment, map[string]any{"organization": "acme", "issue_id": "42", "comment_id": "1"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "a comment the plugin did not add is left alone")

	_, back := planAndRun(t, s, cfg, req(toolDeleteComment, map[string]any{"organization": "acme", "issue_id": "42", "comment_id": id}))
	assert.Len(t, f.comments["42"], 1)
	require.NotNil(t, back.Undo)
	assert.Equal(t, "Root cause: a zero total.\nSee the runbook.", back.Undo.Params["text"])
}

func TestReadsAreUntrustedAndStripPersonalData(t *testing.T) {
	f := newFake(t)
	f.seedIssue("42", map[string]any{"assignedTo": map[string]any{"type": "user", "id": "7", "name": "ada@example.com", "email": "ada@example.com"}})
	f.routes["GET /projects/acme/checkout/issues/"] = []any{f.issues["42"]}
	f.routes["GET /latest-event"] = map[string]any{
		"eventID": "9999aaaaca8b46d797c23c6077c6ff01", "title": "ZeroDivisionError: division by zero", "message": "", "platform": "python", "dateCreated": "2026-12-20T11:00:00Z",
		"user": map[string]any{"email": "hell@boy.cat", "ip_address": "192.168.1.1", "username": "hellboy"},
		"tags": []any{
			map[string]any{"key": "environment", "value": "production"}, map[string]any{"key": "release", "value": "checkout@1.4.2"},
			map[string]any{"key": "user", "value": "email:hell@boy.cat"}, map[string]any{"key": "url", "value": "https://shop.example/cart?token=secret"},
		},
		"contexts": map[string]any{"device": map[string]any{"name": "Hell's phone"}},
		"entries": []any{
			map[string]any{"type": "exception", "data": map[string]any{"values": []any{map[string]any{
				"type": "ZeroDivisionError", "value": "division by zero",
				"stacktrace": map[string]any{"frames": []any{
					map[string]any{"filename": "django/core/handlers.py", "function": "inner", "lineNo": 47, "inApp": false, "vars": map[string]any{"request": "<WSGIRequest>"}},
					map[string]any{"filename": "checkout/views.py", "function": "total", "lineNo": 12, "inApp": true, "vars": map[string]any{"card": "4111111111111111"}, "context": []any{[]any{12, "return a / b"}}},
				}},
			}}}},
			map[string]any{"type": "request", "data": map[string]any{"url": "https://shop.example/cart", "headers": []any{[]any{"Cookie", "session=abc"}}}},
			map[string]any{"type": "breadcrumbs", "data": map[string]any{"values": []any{map[string]any{"message": "user hell@boy.cat logged in"}}}},
		},
	}
	f.routes["GET /projects/acme/checkout/releases/"] = []any{
		map[string]any{"version": "checkout@1.4.2", "shortVersion": "1.4.2", "dateCreated": "2026-12-19T00:00:00Z", "dateReleased": "2026-12-19T01:00:00Z", "commitCount": 3, "deployCount": 1, "newGroups": 2,
			"lastDeploy": map[string]any{"environment": "production", "dateFinished": "2026-12-19T01:05:00Z"}, "authors": []any{map[string]any{"email": "dev@example.com"}}},
	}
	s, cfg := f.source(), f.config(nil)

	result, err := s.ExecuteTool(context.Background(), cfg, req(toolGetIssue, map[string]any{"organization": "acme", "issue_id": "42"}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	out := string(result.Output)
	for _, leak := range []string{"hell@boy.cat", "192.168.1.1", "hellboy", "session=abc", "4111111111111111", "token=secret", "Hell's phone", "ada@example.com", "return a / b"} {
		assert.NotContains(t, out, leak)
	}
	var got struct {
		Issue       issueSummary `json:"issue"`
		LatestEvent struct {
			Tags       map[string]string  `json:"tags"`
			Exceptions []exceptionSummary `json:"exceptions"`
		} `json:"latest_event"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &got))
	assert.Equal(t, "user:7", got.Issue.AssignedTo)
	assert.Equal(t, int64(150), got.Issue.Events)
	assert.Equal(t, map[string]string{"environment": "production", "release": "checkout@1.4.2"}, got.LatestEvent.Tags)
	require.Len(t, got.LatestEvent.Exceptions, 1)
	assert.Equal(t, []frameSummary{{Filename: "checkout/views.py", Function: "total", Line: 12}}, got.LatestEvent.Exceptions[0].Frames)

	result, err = s.ExecuteTool(context.Background(), cfg, req(toolListIssues, map[string]any{"organization": "acme", "project": "checkout", "limit": 5}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	assert.Contains(t, string(result.Output), `"short_id":"CHECKOUT-42"`)
	assert.Contains(t, f.requests, "GET /projects/acme/checkout/issues/?limit=5&query=is%3Aunresolved&sort=date")

	result, err = s.ExecuteTool(context.Background(), cfg, req(toolListReleases, map[string]any{"organization": "acme", "project": "checkout"}))
	require.NoError(t, err)
	assert.NotContains(t, string(result.Output), "dev@example.com")
	assert.Contains(t, string(result.Output), `"last_deploy":{"date_finished":"2026-12-19T01:05:00Z","environment":"production"}`)

	_, err = s.ExecuteTool(context.Background(), f.config(map[string]any{"projects": []any{"storefront"}}), req(toolListIssues, map[string]any{"organization": "acme", "project": "checkout"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "a project outside the config is not read")
	assert.Empty(t, f.writes)
}
