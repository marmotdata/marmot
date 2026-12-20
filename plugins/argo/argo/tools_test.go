package argo

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:6f1d2c3b-0000-4000-8000-000000000001"

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func toolConfig(f *fake) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{
		"workflow_templates":  []any{"data/nightly-etl", "slack-notify"},
		"workflow_namespaces": []any{"data"},
		"cron_workflows":      []any{"data/nightly-etl-cron"},
		"applications":        []any{"shop-api", "argocd/shop-worker"},
	}})
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: testOrigin, Identity: "user:ada@example.com"}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

// planAndRun plans a write and executes it with the plan's precondition.
func planAndRun(t *testing.T, cfg pluginsdk.RawConfig, r pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	s := &Source{}
	plan, err := s.PlanTool(context.Background(), cfg, r)
	require.NoError(t, err)
	r.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), cfg, r)
	require.NoError(t, err)
	return plan, result
}

func nightlyETLTemplate(f *fake) {
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflow-templates/data/nightly-etl", Body: `{"metadata":{"name":"nightly-etl","namespace":"data","uid":"u1","resourceVersion":"40114"},
		"spec":{"entrypoint":"pipeline","arguments":{"parameters":[{"name":"date"},{"name":"env","value":"prod","enum":["prod","staging"]}]}}}`})
}

func TestSubmitWorkflow(t *testing.T) {
	f := newFake(t)
	nightlyETLTemplate(f)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.limit": "1"}, Body: `{"metadata":{},"items":[]}`})
	f.override(route{Method: http.MethodPost, Path: "/wf/api/v1/workflows/data/submit", Body: `{"metadata":{"name":"nightly-etl-x7k2p","namespace":"data"}}`})

	plan, result := planAndRun(t, toolConfig(f), req(toolSubmitWorkflow, map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "env=staging\ndate=2026-12-19\n"}))
	assert.Contains(t, plan.Summary, "nightly-etl")
	assert.JSONEq(t, `{"namespace":"data","template":"nightly-etl","parameters":["date=2026-12-19","env=staging"]}`, string(plan.After))
	assert.Contains(t, result.Summary, "nightly-etl-x7k2p")

	submits := f.calls(http.MethodPost, "/wf/api/v1/workflows/data/submit")
	require.Len(t, submits, 1)
	body := submits[0].Body
	assert.Equal(t, "WorkflowTemplate", body["resourceKind"])
	assert.Equal(t, "nightly-etl", body["resourceName"])
	opts := body["submitOptions"].(map[string]any)
	assert.Equal(t, []any{"date=2026-12-19", "env=staging"}, opts["parameters"])
	mark := runLabelValue(testOrigin, "data/nightly-etl", []string{"date=2026-12-19", "env=staging"})
	assert.Equal(t, runLabel+"="+mark, opts["labels"])
	// Before submitting, it looked for this task run's own earlier submission.
	lists := f.calls(http.MethodGet, "/wf/api/v1/workflows/data")
	require.NotEmpty(t, lists)
	assert.Equal(t, runLabel+"="+mark+","+labelWorkflowTemplate+"=nightly-etl", lists[len(lists)-1].Query["listOptions.labelSelector"][0])
}

func TestSubmitWorkflowTwiceStartsOne(t *testing.T) {
	f := newFake(t)
	nightlyETLTemplate(f)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.limit": "1"}, Body: `{"metadata":{},"items":[{"metadata":{"name":"nightly-etl-x7k2p"},"status":{"phase":"Running"}}]}`})
	_, result := planAndRun(t, toolConfig(f), req(toolSubmitWorkflow, map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date=2026-12-19"}))
	assert.Contains(t, result.Summary, "already submitted")
	assert.Empty(t, f.calls(http.MethodPost, "/wf/api/v1/workflows/data/submit"))
}

func TestSubmitWorkflowRefusals(t *testing.T) {
	f := newFake(t)
	nightlyETLTemplate(f)
	s := &Source{}
	for name, tc := range map[string]struct {
		params map[string]any
		code   codes.Code
	}{
		"template not allowed": {map[string]any{"namespace": "data", "template": "extract-orders", "parameters": "date=x"}, codes.PermissionDenied},
		"namespace not read":   {map[string]any{"namespace": "other", "template": "nightly-etl", "parameters": "date=x"}, codes.PermissionDenied},
		"undeclared parameter": {map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date=x\nimage=evil"}, codes.FailedPrecondition},
		"value outside enum":   {map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date=x\nenv=dev"}, codes.FailedPrecondition},
		"missing required":     {map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "env=prod"}, codes.FailedPrecondition},
		"given twice":          {map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date=x\ndate=y"}, codes.FailedPrecondition},
		"not name=value":       {map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date"}, codes.FailedPrecondition},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.PlanTool(context.Background(), toolConfig(f), req(toolSubmitWorkflow, tc.params))
			require.Error(t, err)
			assert.Equal(t, tc.code, codeOf(err), err.Error())
		})
	}
	_, err := s.PlanTool(context.Background(), f.config(nil), req(toolSubmitWorkflow, map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date=x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "an empty tools config allows no writes")
	assert.Empty(t, f.calls(http.MethodPost, "/wf/api/v1/workflows/data/submit"))
}

func TestSubmitWorkflowStale(t *testing.T) {
	f := newFake(t)
	nightlyETLTemplate(f)
	s := &Source{}
	r := req(toolSubmitWorkflow, map[string]any{"namespace": "data", "template": "nightly-etl", "parameters": "date=x"})
	plan, err := s.PlanTool(context.Background(), toolConfig(f), r)
	require.NoError(t, err)
	// The template is edited after the plan.
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflow-templates/data/nightly-etl", Body: `{"metadata":{"name":"nightly-etl","namespace":"data","uid":"u1","resourceVersion":"40999"},
		"spec":{"arguments":{"parameters":[{"name":"date"}]}}}`})
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(f), r)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.calls(http.MethodPost, "/wf/api/v1/workflows/data/submit"))
}

func workflowRoute(phase string, suspend bool, extra string) route {
	return route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data/nightly-etl-x7k2p", Body: `{"metadata":{"name":"nightly-etl-x7k2p","namespace":"data","uid":"w1","labels":{"workflows.argoproj.io/workflow-template":"nightly-etl"}},
		"spec":{"suspend":` + map[bool]string{true: "true", false: "false"}[suspend] + `` + extra + `},"status":{"phase":"` + phase + `","finishedAt":"2026-12-20T02:11:30Z","message":"step failed",
		"nodes":{"a":{"displayName":"load","type":"Pod","templateName":"load","phase":"Failed","message":"exit code 1"},"b":{"displayName":"nightly-etl-x7k2p","type":"DAG","phase":"Failed"}}}}`}
}

func TestSuspendAndResumeWorkflow(t *testing.T) {
	f := newFake(t)
	f.override(workflowRoute("Running", false, ""))
	f.override(route{Method: http.MethodPut, Path: "/wf/api/v1/workflows/data/nightly-etl-x7k2p/suspend", Body: `{"metadata":{"name":"nightly-etl-x7k2p"},"spec":{"suspend":true},"status":{"phase":"Running"}}`})
	params := map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}
	plan, result := planAndRun(t, toolConfig(f), req(toolSuspendWorkflow, params))
	assert.Contains(t, plan.Diff, "+ suspended: true")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolResumeWorkflow, result.Undo.Tool)
	assert.Equal(t, params, result.Undo.Params)
	require.Len(t, f.calls(http.MethodPut, "/wf/api/v1/workflows/data/nightly-etl-x7k2p/suspend"), 1)
	assert.Equal(t, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}, f.calls(http.MethodPut, "/wf/api/v1/workflows/data/nightly-etl-x7k2p/suspend")[0].Body)

	// Suspended now: suspending again is refused, resuming is planned.
	f.override(workflowRoute("Running", true, ""))
	f.override(route{Method: http.MethodPut, Path: "/wf/api/v1/workflows/data/nightly-etl-x7k2p/resume", Body: `{"metadata":{"name":"nightly-etl-x7k2p"},"status":{"phase":"Running"}}`})
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolSuspendWorkflow, params))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	_, result = planAndRun(t, toolConfig(f), req(toolResumeWorkflow, params))
	assert.Equal(t, toolSuspendWorkflow, result.Undo.Tool)
}

func TestStopAndTerminateWorkflow(t *testing.T) {
	for tool, action := range map[string]string{toolStopWorkflow: "stop", toolTerminateWorkflow: "terminate"} {
		t.Run(tool, func(t *testing.T) {
			f := newFake(t)
			f.override(workflowRoute("Running", false, ""))
			f.override(route{Method: http.MethodPut, Path: "/wf/api/v1/workflows/data/nightly-etl-x7k2p/" + action, Body: `{"metadata":{"name":"nightly-etl-x7k2p"},"status":{"phase":"Running"}}`})
			_, result := planAndRun(t, toolConfig(f), req(tool, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
			assert.Nil(t, result.Undo)
			assert.Len(t, f.calls(http.MethodPut, "/wf/api/v1/workflows/data/nightly-etl-x7k2p/"+action), 1)

			// A workflow already shutting down, or finished, has nothing to stop.
			f.override(workflowRoute("Running", false, `,"shutdown":"Stop"`))
			_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), req(tool, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
			assert.Equal(t, codes.FailedPrecondition, codeOf(err))
			f.override(workflowRoute("Succeeded", false, ""))
			_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f), req(tool, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
			assert.Equal(t, codes.FailedPrecondition, codeOf(err))
		})
	}
}

func TestWorkflowToolsNeedAllowedNamespace(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolStopWorkflow, map[string]any{"namespace": "kube-system", "name": "x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestResubmitWorkflow(t *testing.T) {
	f := newFake(t)
	f.override(workflowRoute("Failed", false, ""))
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.labelSelector": labelResubmittedFrom + "=nightly-etl-x7k2p"}, Body: `{"metadata":{},"items":[]}`})
	f.override(route{Method: http.MethodPut, Path: "/wf/api/v1/workflows/data/nightly-etl-x7k2p/resubmit", Body: `{"metadata":{"name":"nightly-etl-m2c4z"},"status":{"phase":"Pending"}}`})
	_, result := planAndRun(t, toolConfig(f), req(toolResubmitWorkflow, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
	assert.JSONEq(t, `{"workflow":"nightly-etl-m2c4z","phase":"Pending"}`, string(result.After))
	calls := f.calls(http.MethodPut, "/wf/api/v1/workflows/data/nightly-etl-x7k2p/resubmit")
	require.Len(t, calls, 1)
	assert.Equal(t, false, calls[0].Body["memoized"])

	// Already resubmitted: refused.
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.labelSelector": labelResubmittedFrom + "=nightly-etl-x7k2p"}, Body: `{"metadata":{},"items":[{"metadata":{"name":"nightly-etl-m2c4z"}}]}`})
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolResubmitWorkflow, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Contains(t, err.Error(), "nightly-etl-m2c4z")

	// A running workflow is not resubmitted.
	f.override(workflowRoute("Running", false, ""))
	_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolResubmitWorkflow, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}

func TestCronWorkflowSuspendResume(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/cron-workflows/data/nightly-etl-cron", Body: `{"metadata":{"name":"nightly-etl-cron","namespace":"data","uid":"c1"},"spec":{"schedules":["0 2 * * *"],"suspend":false}}`})
	f.override(route{Method: http.MethodPut, Path: "/wf/api/v1/cron-workflows/data/nightly-etl-cron/suspend", Body: `{"metadata":{"name":"nightly-etl-cron"},"spec":{"suspend":true}}`})
	params := map[string]any{"namespace": "data", "name": "nightly-etl-cron"}
	_, result := planAndRun(t, toolConfig(f), req(toolSuspendCronWorkflow, params))
	assert.JSONEq(t, `{"suspended":true}`, string(result.After))
	assert.Equal(t, toolResumeCronWorkflow, result.Undo.Tool)
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolResumeCronWorkflow, params))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "resuming a running schedule is refused")
	_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolSuspendCronWorkflow, map[string]any{"namespace": "data", "name": "hourly-report"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func appRoute(file string, name string) route {
	return route{Method: http.MethodGet, Path: "/cd/api/v1/applications/" + name, Body: appJSON(file, name)}
}

// appJSON picks one application out of a testdata list.
func appJSON(file, name string) string {
	var list objectList[json.RawMessage]
	data := mustRead(file)
	_ = json.Unmarshal(data, &list)
	for _, item := range list.Items {
		var a application
		_ = json.Unmarshal(item, &a)
		if a.Metadata.Name == name {
			return string(item)
		}
	}
	return ""
}

func TestSyncApplication(t *testing.T) {
	f := newFake(t)
	f.override(appRoute("applications.json", "shop-worker"))
	f.override(route{Method: http.MethodPost, Path: "/cd/api/v1/applications/shop-worker/sync", Body: `{"metadata":{"name":"shop-worker"},"status":{"operationState":{"phase":"Running"}}}`})
	plan, result := planAndRun(t, toolConfig(f), req(toolSyncApplication, map[string]any{"application": "shop-worker"}))
	assert.Contains(t, plan.Summary, "v1.4.0, 18.1.0")
	assert.JSONEq(t, `{"target_revision":["v1.4.0","18.1.0"],"operation":"Running"}`, string(result.After))
	calls := f.calls(http.MethodPost, "/cd/api/v1/applications/shop-worker/sync")
	require.Len(t, calls, 1)
	// No revision is ever sent, so Argo CD syncs to the application's own target revision, and nothing is pruned.
	assert.Equal(t, map[string]any{"name": "shop-worker", "prune": false, "dryRun": false}, calls[0].Body)
}

func TestSyncApplicationRefusals(t *testing.T) {
	f := newFake(t)
	f.override(appRoute("applications.json", "monitoring"))
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolSyncApplication, map[string]any{"application": "monitoring"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	f.override(route{Method: http.MethodGet, Path: "/cd/api/v1/applications/shop-api", Body: `{"metadata":{"name":"shop-api","namespace":"argocd","uid":"a2"},"spec":{"project":"shop","source":{"repoURL":"https://github.com/acme/shop-deploy.git","targetRevision":"main"}},"status":{"operationState":{"phase":"Running"}}}`})
	_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f), req(toolSyncApplication, map[string]any{"application": "shop-api"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}

func TestSyncApplicationStaleWhenGitMoves(t *testing.T) {
	f := newFake(t)
	f.override(appRoute("applications.json", "shop-api"))
	s := &Source{}
	r := req(toolSyncApplication, map[string]any{"application": "shop-api"})
	plan, err := s.PlanTool(context.Background(), toolConfig(f), r)
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings)
	f.override(route{Method: http.MethodGet, Path: "/cd/api/v1/applications/shop-api", Body: `{"metadata":{"name":"shop-api","namespace":"argocd","uid":"2e8f2b9d-0000-4000-8000-000000000302"},"spec":{"project":"shop","source":{"repoURL":"https://github.com/acme/shop-deploy.git","path":"apps/api","targetRevision":"main"},"destination":{"server":"https://kubernetes.default.svc","namespace":"shop"}},"status":{"sync":{"status":"OutOfSync","revision":"ffff"}}}`})
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(f), r)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.calls(http.MethodPost, "/cd/api/v1/applications/shop-api/sync"))
}

func TestRefreshApplication(t *testing.T) {
	f := newFake(t)
	f.override(appRoute("applications.json", "shop-api"))
	_, result := planAndRun(t, toolConfig(f), req(toolRefreshApplication, map[string]any{"application": "shop-api"}))
	assert.Nil(t, result.Undo)
	var refreshed int
	for _, c := range f.calls(http.MethodGet, "/cd/api/v1/applications/shop-api") {
		if len(c.Query["refresh"]) == 1 && c.Query["refresh"][0] == "normal" {
			refreshed++
		}
	}
	assert.Equal(t, 1, refreshed)
}

func TestReadTools(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	ctx := context.Background()

	f.override(workflowRoute("Failed", false, ""))
	res, err := s.ExecuteTool(ctx, f.config(nil), req(toolGetWorkflow, map[string]any{"namespace": "data", "name": "nightly-etl-x7k2p"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var wf map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &wf))
	assert.Equal(t, "Failed", wf["phase"])
	assert.Equal(t, []any{map[string]any{"name": "load", "template": "load", "phase": "Failed", "message": "exit code 1", "finished_at": ""}}, wf["failed_steps"])

	_, err = s.ExecuteTool(ctx, f.config(nil), req(toolGetWorkflow, map[string]any{"namespace": "kube-system", "name": "x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "reads stay in the configured namespaces")

	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.labelSelector": labelWorkflowTemplate + "=nightly-etl"}, Body: `{"metadata":{},"items":[
		{"metadata":{"name":"old","creationTimestamp":"2026-12-18T02:00:00Z"},"status":{"phase":"Succeeded"}},
		{"metadata":{"name":"new","creationTimestamp":"2026-12-20T02:00:00Z"},"status":{"phase":"Failed"}},
		{"metadata":{"name":"mid","creationTimestamp":"2026-12-19T02:00:00Z"},"status":{"phase":"Succeeded"}}]}`})
	res, err = s.ExecuteTool(ctx, f.config(nil), req(toolListTemplateRuns, map[string]any{"namespace": "data", "template": "nightly-etl", "limit": int64(2)}))
	require.NoError(t, err)
	var runs struct {
		Workflows []map[string]string `json:"workflows"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &runs))
	require.Len(t, runs.Workflows, 2)
	assert.Equal(t, "new", runs.Workflows[0]["name"])
	assert.Equal(t, "mid", runs.Workflows[1]["name"])

	f.override(appRoute("applications.json", "shop-worker"))
	res, err = s.ExecuteTool(ctx, f.config(nil), req(toolGetApplication, map[string]any{"application": "shop-worker"}))
	require.NoError(t, err)
	var app map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &app))
	assert.Equal(t, "Degraded", app["health"])
	assert.Equal(t, "OutOfSync", app["sync_status"])
	assert.Len(t, app["resources_needing_attention"], 1)

	f.override(appRoute("applications.json", "shop-api"))
	res, err = s.ExecuteTool(ctx, f.config(nil), req(toolApplicationHistory, map[string]any{"application": "shop-api", "limit": int64(1)}))
	require.NoError(t, err)
	var hist struct {
		History []map[string]any `json:"history"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &hist))
	require.Len(t, hist.History, 1)
	assert.Equal(t, float64(42), hist.History[0]["id"])

	// An application outside the configured projects is not read.
	f.override(appRoute("applications.json", "monitoring"))
	_, err = s.ExecuteTool(ctx, f.config(map[string]any{"projects": []any{"shop"}}), req(toolGetApplication, map[string]any{"application": "monitoring"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}
