package prefect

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

const origin = "task_run:5e1f0000-0000-4000-8000-000000000001"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func code(err error) codes.Code { return status.Code(err) }

// planAndRun plans a write, executes it against the plan's precondition and returns both.
func planAndRun(t *testing.T, cfg pluginsdk.RawConfig, tool string, params map[string]any) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	s := &Source{}
	p, err := s.PlanTool(context.Background(), cfg, toolReq(tool, params))
	require.NoError(t, err, tool)
	req := toolReq(tool, params)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err, tool)
	return p, res
}

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	assert.True(t, byName[toolGetFlowRun].ReadOnly())
	for _, costly := range []string{toolTriggerRun, toolCancelFlowRun} {
		assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[costly].Reversibility, costly)
		assert.Equal(t, pluginsdk.RiskCostly, byName[costly].Risk, costly)
	}
	assert.Equal(t, toolResumeDeployment, byName[toolPauseDeployment].Inverse)
	assert.Equal(t, toolPauseDeployment, byName[toolResumeDeployment].Inverse)
	for _, bounded := range []string{toolPauseDeployment, toolResumeDeployment} {
		assert.Equal(t, pluginsdk.ReversibilityReversible, byName[bounded].Reversibility, bounded)
		assert.Equal(t, pluginsdk.RiskBounded, byName[bounded].Risk, bounded)
	}

	for _, name := range []string{"orders-etl", "a/b/c", "/nightly", "orders-etl/", "a%2f/b", ""} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolPauseDeployment, map[string]any{"deployment": name}), false)
		assert.Error(t, err, name)
	}
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolPauseDeployment, map[string]any{"deployment": "Orders ETL/nightly run"}), false)
	assert.NoError(t, err, "Prefect names may hold spaces")
	for _, id := range []string{"..", "not-a-uuid", scheduledRunID + "/set_state"} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolGetFlowRun, map[string]any{"flow_run_id": id}), true)
		assert.Error(t, err, id)
	}
}

func TestToolsConfig_RejectsAnEntryThatIsNotFlowSlashDeployment(t *testing.T) {
	for _, entry := range []string{"", " ", "orders-etl", "a/b/c", "[/x"} {
		c := ToolsConfig{Deployments: []string{entry}}
		assert.Error(t, c.Validate(), entry)
	}
	c := ToolsConfig{Deployments: []string{"orders-etl/*", "*/nightly"}}
	assert.NoError(t, c.Validate())
}

func TestToolsConfig_IsHiddenFromThePipelineForm(t *testing.T) {
	for _, f := range Meta().ConfigSpec {
		if f.Name == "tools" {
			assert.True(t, f.Hidden)
			return
		}
	}
	t.Fatal("no tools field in the config spec")
}

func TestWrites_NeedTheDeploymentInToolsDeployments(t *testing.T) {
	host := newFakeToolsPrefect().start(t)
	s := &Source{}
	for _, cfg := range []pluginsdk.RawConfig{toolsConfig(host), toolsConfig(host, "broken/*")} {
		for _, tool := range []string{toolPauseDeployment, toolTriggerRun} {
			_, err := s.PlanTool(context.Background(), cfg, toolReq(tool, map[string]any{"deployment": "orders-etl/nightly"}))
			assert.Equal(t, codes.PermissionDenied, code(err), tool)
		}
		_, err := s.PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": scheduledRunID}))
		assert.Equal(t, codes.PermissionDenied, code(err))
	}
}

func TestPauseDeployment_UndoIsResume(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "orders-etl/*")

	plan, res := planAndRun(t, cfg, toolPauseDeployment, map[string]any{"deployment": "orders-etl/nightly"})
	assert.Equal(t, "deployment/orders-etl/nightly", plan.Target)
	assert.Equal(t, kindDeployment, plan.TargetKind)
	assert.JSONEq(t, `{"paused": false}`, string(plan.Before))
	assert.JSONEq(t, `{"paused": true}`, string(plan.After))
	assert.Equal(t, true, fake.deployments[nightlyDeployment]["paused"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolResumeDeployment, res.Undo.Tool)
	assert.Equal(t, map[string]any{"deployment": "orders-etl/nightly"}, res.Undo.Params)

	// Pausing again is refused: it is already paused.
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolPauseDeployment, map[string]any{"deployment": "orders-etl/nightly"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	_, res = planAndRun(t, cfg, res.Undo.Tool, res.Undo.Params)
	assert.Equal(t, false, fake.deployments[nightlyDeployment]["paused"])
	assert.Equal(t, toolPauseDeployment, res.Undo.Tool)
}

func TestPauseDeployment_RefusesWhenTheStateMovedAfterThePlan(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "orders-etl/nightly")
	s := &Source{}
	plan, err := s.PlanTool(context.Background(), cfg, toolReq(toolPauseDeployment, map[string]any{"deployment": "orders-etl/nightly"}))
	require.NoError(t, err)

	// Someone else pauses it in between.
	fake.deployments[nightlyDeployment]["paused"] = true
	req := toolReq(toolPauseDeployment, map[string]any{"deployment": "orders-etl/nightly"})
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))

	// A precondition from another state is refused too.
	fake.deployments[nightlyDeployment]["paused"] = false
	req.Precondition = "v1:00000000000000000000000000000000"
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Equal(t, false, fake.deployments[nightlyDeployment]["paused"])
}

func TestPauseDeployment_UnknownDeploymentIsNotFound(t *testing.T) {
	cfg := toolsConfig(newFakeToolsPrefect().start(t), "*/*")
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolPauseDeployment, map[string]any{"deployment": "orders-etl/hourly"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestTriggerRun_CreatesARunWithTheCallersParameters(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "broken/on-demand")

	plan, res := planAndRun(t, cfg, toolTriggerRun, map[string]any{"deployment": "broken/on-demand", "parameters": `{"rows": 5}`})
	assert.Equal(t, "deployment/broken/on-demand", plan.Target)
	assert.JSONEq(t, `{"parameters": {"rows": 5}}`, string(plan.After))
	require.Len(t, fake.created, 1)
	assert.Equal(t, map[string]any{"parameters": map[string]any{"rows": float64(5)}}, fake.created[0])

	var after map[string]any
	require.NoError(t, json.Unmarshal(res.After, &after))
	assert.Equal(t, "SCHEDULED", after["state"])
	assert.Equal(t, []any{"rows"}, after["parameter_names"])
	assert.Regexp(t, `^34e9e64c-`, after["flow_run_id"])
	assert.Nil(t, res.Undo, "a run's effects cannot be taken back, so trigger_run has no undo")
}

func TestTriggerRun_NeverEchoesTheDeploymentsOwnParameterValues(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "orders-etl/nightly")

	plan, res := planAndRun(t, cfg, toolTriggerRun, map[string]any{"deployment": "orders-etl/nightly"})
	for _, text := range []string{string(plan.After), string(plan.Before), plan.Summary, string(res.After), string(res.Output), res.Summary} {
		assert.NotContains(t, text, "s3cr3t")
	}
	assert.Equal(t, map[string]any{"parameters": map[string]any{}}, fake.created[0])
}

func TestTriggerRun_RefusesParametersTheFlowDoesNotDeclare(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "*/*")
	s := &Source{}
	for params, want := range map[[2]string]string{
		{"orders-etl/nightly", `{"rows": 5}`}:       "declares no parameters",
		{"broken/on-demand", `{"limit": 5}`}:        "not a parameter the flow declares (rows)",
		{"broken/on-demand", `{"rows": "five"}`}:    "is a string, but the flow declares it as integer",
		{"broken/on-demand", `{"rows": 5.5}`}:       "is a number, but the flow declares it as integer",
		{"broken/on-demand", `[1]`}:                 "must be a JSON object",
		{"broken/on-demand", `{"rows": 1} {"x":1}`}: "one JSON object",
	} {
		_, err := s.PlanTool(context.Background(), cfg, toolReq(toolTriggerRun, map[string]any{"deployment": params[0], "parameters": params[1]}))
		assert.Equal(t, codes.FailedPrecondition, code(err), params)
		assert.ErrorContains(t, err, want, params)
		assert.NotContains(t, err.Error(), "five")
	}
	assert.Empty(t, fake.created)
}

func TestTriggerRun_SaysAPausedDeploymentStillRunsIt(t *testing.T) {
	fake := newFakeToolsPrefect()
	fake.deployments[nightlyDeployment]["paused"] = true
	plan, err := (&Source{}).PlanTool(context.Background(), toolsConfig(fake.start(t), "orders-etl/nightly"), toolReq(toolTriggerRun, map[string]any{"deployment": "orders-etl/nightly"}))
	require.NoError(t, err)
	assert.Contains(t, plan.Summary, "paused")
}

func TestCancelFlowRun_CancelsAScheduledRunOutright(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "orders-etl/nightly")

	plan, res := planAndRun(t, cfg, toolCancelFlowRun, map[string]any{"flow_run_id": scheduledRunID})
	assert.Equal(t, "flowrun/"+scheduledRunID, plan.Target)
	assert.Equal(t, kindFlowRun, plan.TargetKind)
	assert.JSONEq(t, `{"state": "SCHEDULED"}`, string(plan.Before))
	assert.JSONEq(t, `{"state": "CANCELLED"}`, string(plan.After))
	assert.Equal(t, "CANCELLED", fake.runs[scheduledRunID]["state_type"])
	assert.Contains(t, fake.runs[scheduledRunID]["state"].(map[string]any)["message"], origin)
	assert.JSONEq(t, `{"state": "CANCELLED"}`, string(res.After))

	// A cancelled run cannot be cancelled again.
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": scheduledRunID}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestCancelFlowRun_MarksARunningRunCancellingForItsWorker(t *testing.T) {
	fake := newFakeToolsPrefect()
	planAndRun(t, toolsConfig(fake.start(t), "orders-etl/nightly"), toolCancelFlowRun, map[string]any{"flow_run_id": runningRunID})
	assert.Equal(t, "CANCELLING", fake.runs[runningRunID]["state_type"])
}

func TestCancelFlowRun_Refusals(t *testing.T) {
	fake := newFakeToolsPrefect()
	cfg := toolsConfig(fake.start(t), "orders-etl/nightly")
	s := &Source{}

	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": completedRunID}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a finished run")

	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": adhocRunID}))
	assert.Equal(t, codes.PermissionDenied, code(err), "a run started without a deployment")

	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": "00000000-0000-4000-8000-000000000000"}))
	assert.Equal(t, codes.NotFound, code(err))

	// The run moves on between the plan and the execution.
	plan, err := s.PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": runningRunID}))
	require.NoError(t, err)
	fake.runs[runningRunID]["state"].(map[string]any)["id"] = "state-newer"
	req := toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": runningRunID})
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Equal(t, "RUNNING", fake.runs[runningRunID]["state_type"])

	// Prefect's orchestration rules can refuse the change.
	fake.rejectState = "This run cannot transition to CANCELLED"
	plan, err = s.PlanTool(context.Background(), cfg, toolReq(toolCancelFlowRun, map[string]any{"flow_run_id": runningRunID}))
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.ErrorContains(t, err, "REJECT")
}

func TestGetFlowRun_ReturnsParameterNamesNotValues(t *testing.T) {
	fake := newFakeToolsPrefect()
	fake.runs[scheduledRunID]["state"].(map[string]any)["message"] = strings.Repeat("x", 3000)
	// Reads need no entry in tools.deployments.
	res, err := (&Source{}).ExecuteTool(context.Background(), toolsConfig(fake.start(t)), toolReq(toolGetFlowRun, map[string]any{"flow_run_id": strings.ToUpper(scheduledRunID)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, "flowrun/"+scheduledRunID, res.Target)
	assert.NotContains(t, string(res.Output), "s3cr3t")

	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, []any{"api_token", "rows"}, out["parameter_names"])
	assert.Equal(t, "orders-etl", out["flow"])
	assert.Equal(t, "orders-etl/nightly", out["deployment"])
	assert.Equal(t, "SCHEDULED", out["state"])
	assert.Equal(t, "local-pool", out["work_pool"])
	assert.Len(t, []rune(out["state_message"].(string)), maxStateMessage+3)
	_, hasEnd := out["end_time"]
	assert.False(t, hasEnd, "a null end_time is left out")
}

func TestGetFlowRun_OfARunWithoutADeployment(t *testing.T) {
	res, err := (&Source{}).ExecuteTool(context.Background(), toolsConfig(newFakeToolsPrefect().start(t)), toolReq(toolGetFlowRun, map[string]any{"flow_run_id": adhocRunID}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	_, has := out["deployment"]
	assert.False(t, has)
}

func TestTools_InvalidConfigIsInvalidArgument(t *testing.T) {
	_, err := (&Source{}).PlanTool(context.Background(), pluginsdk.RawConfig{"host": "http://h/api", "tools": map[string]any{"deployments": []any{"nope"}}}, toolReq(toolPauseDeployment, map[string]any{"deployment": "a/b"}))
	assert.Equal(t, codes.InvalidArgument, code(err))
}
