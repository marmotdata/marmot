package jenkins

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:6f1c1a3e-0000-4000-8000-000000000001"

func toolConfig(f *fake, jobs ...string) pluginsdk.RawConfig {
	list := []any{}
	for _, j := range jobs {
		list = append(list, j)
	}
	return f.config(map[string]any{"tools": map[string]any{"jobs": list}})
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: testOrigin, Identity: "user:ada@example.com"}
}

func code(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	for _, spec := range ToolSpecs() {
		if spec.Name == toolAbortBuild || spec.Name == toolTriggerBuild {
			assert.Equal(t, pluginsdk.ReversibilityIrreversible, spec.Reversibility, spec.Name)
		}
	}
}

// planAndRun plans a write, then executes it with the plan's precondition, checking both against the manifest first as Serve does.
func planAndRun(t *testing.T, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult, error) {
	t.Helper()
	s := &Source{}
	plan, err := s.PlanTool(context.Background(), config, req)
	if err != nil {
		return nil, nil, err
	}
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	return plan, result, err
}

func TestTriggerBuildWithTypedParameters(t *testing.T) {
	f := newFake(t)
	plan, result, err := planAndRun(t, toolConfig(f, "deploy-api"), request(toolTriggerBuild, map[string]any{
		"job": "deploy-api", "param_1_name": "VERSION", "param_1_value": "1.5.0", "param_2_name": "ENVIRONMENT", "param_2_value": "production",
	}))
	require.NoError(t, err)
	assert.Equal(t, "Queue build 8 of Jenkins job deploy-api with ENVIRONMENT=production, VERSION=1.5.0", plan.Summary)
	assert.Contains(t, plan.Warnings, "parameters not given take the job's defaults")
	assert.JSONEq(t, `{"in_queue":true,"queue_item":"41"}`, string(result.After))
	require.Len(t, f.postsMade(), 1)
	path, body, _ := strings.Cut(f.postsMade()[0], "?")
	assert.Equal(t, "/job/deploy-api/buildWithParameters", path)
	form, err := url.ParseQuery(body)
	require.NoError(t, err)
	assert.Equal(t, url.Values{"VERSION": {"1.5.0"}, "ENVIRONMENT": {"production"}}, form)
}

func TestTriggerBuildWithoutParameters(t *testing.T) {
	f := newFake(t)
	_, _, err := planAndRun(t, toolConfig(f, "data/orders-etl"), request(toolTriggerBuild, map[string]any{"job": "data/orders-etl"}))
	require.NoError(t, err)
	assert.Equal(t, []string{"/job/data/job/orders-etl/build?"}, f.postsMade())
}

func TestTriggerBuildWithoutCrumbIssuer(t *testing.T) {
	f := newFake(t)
	f.noCrumbIssuer = true
	_, _, err := planAndRun(t, toolConfig(f, "data/orders-etl"), request(toolTriggerBuild, map[string]any{"job": "data/orders-etl"}))
	require.NoError(t, err)
	assert.Len(t, f.postsMade(), 1)
}

func TestTriggerBuildRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		params map[string]any
		want   codes.Code
		msg    string
	}{
		"not allow-listed":        {map[string]any{"job": "data/orders-etl"}, codes.PermissionDenied, "not in tools.jobs"},
		"choice outside choices":  {map[string]any{"job": "deploy-api", "param_1_name": "ENVIRONMENT", "param_1_value": "prod"}, codes.FailedPrecondition, "takes one of staging, production"},
		"boolean not true/false":  {map[string]any{"job": "deploy-api", "param_1_name": "DRY_RUN", "param_1_value": "yes"}, codes.FailedPrecondition, "true or false"},
		"password parameter":      {map[string]any{"job": "deploy-api", "param_1_name": "TOKEN", "param_1_value": "x"}, codes.FailedPrecondition, "cannot set"},
		"undeclared parameter":    {map[string]any{"job": "deploy-api", "param_1_name": "OTHER", "param_1_value": "x"}, codes.FailedPrecondition, "no parameter OTHER"},
		"name without value":      {map[string]any{"job": "deploy-api", "param_1_name": "VERSION"}, codes.FailedPrecondition, "without param_1_value"},
		"value without name":      {map[string]any{"job": "deploy-api", "param_2_value": "x"}, codes.FailedPrecondition, "without param_2_name"},
		"duplicate parameter":     {map[string]any{"job": "deploy-api", "param_1_name": "VERSION", "param_1_value": "1", "param_2_name": "VERSION", "param_2_value": "2"}, codes.FailedPrecondition, "given twice"},
		"path in job name":        {map[string]any{"job": "deploy-api/../x"}, codes.FailedPrecondition, "not a job's full name"},
		"folder is not buildable": {map[string]any{"job": "data"}, codes.FailedPrecondition, "is a folder"},
		"parameters on plain job": {map[string]any{"job": "data/orders-etl", "param_1_name": "A", "param_1_value": "b"}, codes.FailedPrecondition, "takes no parameters"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			config := toolConfig(f, "deploy-api", "data")
			if name == "parameters on plain job" {
				config = toolConfig(f, "data/orders-etl")
			}
			if name == "path in job name" {
				config = toolConfig(f)
			}
			_, err := (&Source{}).PlanTool(context.Background(), config, request(toolTriggerBuild, tc.params))
			require.Error(t, err)
			assert.Equal(t, tc.want, code(err), err.Error())
			assert.Contains(t, err.Error(), tc.msg)
			assert.Empty(t, f.postsMade())
		})
	}
}

func TestTriggerBuildRefusesDisabledOrQueuedJob(t *testing.T) {
	for name, change := range map[string]map[string]any{
		"disabled": {"buildable": false, "disabled": true},
		"queued":   {"inQueue": true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			state := copyMap(f.json["/job/deploy-api|item"].(map[string]any))
			for k, v := range change {
				state[k] = v
			}
			f.set("/job/deploy-api|item", state)
			_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f, "deploy-api"), request(toolTriggerBuild, map[string]any{"job": "deploy-api"}))
			assert.Equal(t, codes.FailedPrecondition, code(err))
		})
	}
}

func TestTriggerBuildIsStaleWhenParametersChange(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	config := toolConfig(f, "deploy-api")
	req := request(toolTriggerBuild, map[string]any{"job": "deploy-api", "param_1_name": "VERSION", "param_1_value": "2"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)

	state := copyMap(f.json["/job/deploy-api|item"].(map[string]any))
	state["property"] = []any{map[string]any{"parameterDefinitions": []any{
		map[string]any{"name": "VERSION", "type": "StringParameterDefinition"},
		map[string]any{"name": "REGION", "type": "ChoiceParameterDefinition", "choices": []any{"eu"}},
	}}}
	f.set("/job/deploy-api|item", state)

	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.postsMade())
}

func TestAbortBuild(t *testing.T) {
	f := newFake(t)
	plan, _, err := planAndRun(t, toolConfig(f, "deploy-api"), request(toolAbortBuild, map[string]any{"job": "deploy-api", "build": int64(8)}))
	require.NoError(t, err)
	assert.Equal(t, "build/deploy-api/8", plan.Target)
	assert.Equal(t, []string{"/job/deploy-api/8/stop?"}, f.postsMade())

	_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f, "deploy-api"), request(toolAbortBuild, map[string]any{"job": "deploy-api", "build": int64(7)}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a finished build is not aborted")

	_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f, "deploy-api"), request(toolAbortBuild, map[string]any{"job": "deploy-api", "build": int64(99)}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestDisableAndEnableAreAReversiblePair(t *testing.T) {
	f := newFake(t)
	config := toolConfig(f, "deploy-api")
	_, result, err := planAndRun(t, config, request(toolDisableJob, map[string]any{"job": "deploy-api"}))
	require.NoError(t, err)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolEnableJob, result.Undo.Tool)
	assert.Equal(t, map[string]any{"job": "deploy-api"}, result.Undo.Params)
	assert.Equal(t, []string{"/job/deploy-api/disable?"}, f.postsMade())

	_, err = (&Source{}).PlanTool(context.Background(), config, request(toolEnableJob, map[string]any{"job": "deploy-api"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "enabling an enabled job is refused")

	state := copyMap(f.json["/job/deploy-api|item"].(map[string]any))
	state["disabled"] = true
	f.set("/job/deploy-api|item", state)
	_, result, err = planAndRun(t, config, request(toolEnableJob, map[string]any{"job": "deploy-api"}))
	require.NoError(t, err)
	assert.Equal(t, toolDisableJob, result.Undo.Tool)

	_, err = (&Source{}).PlanTool(context.Background(), toolConfig(f, "data"), request(toolDisableJob, map[string]any{"job": "data"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a folder has no disabled state")
}

func TestExecuteWithoutMatchingPreconditionIsRefused(t *testing.T) {
	f := newFake(t)
	req := request(toolDisableJob, map[string]any{"job": "deploy-api"})
	req.Precondition = "v1:00000000000000000000000000000000"
	_, err := (&Source{}).ExecuteTool(context.Background(), toolConfig(f, "deploy-api"), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.postsMade())
}

func TestReadsNeedNoAllowList(t *testing.T) {
	f := newFake(t)
	s := &Source{}

	got, err := s.ExecuteTool(context.Background(), f.config(nil), request(toolGetBuild, map[string]any{"job": "deploy-api"}))
	require.NoError(t, err)
	assert.True(t, got.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(got.Output, &out))
	assert.Equal(t, float64(7), out["number"])
	assert.Equal(t, "SUCCESS", out["result"])
	assert.Equal(t, []any{"Started by user admin"}, out["causes"])
	assert.Equal(t, []any{map[string]any{"name": "VERSION", "value": "1.4.0"}, map[string]any{"name": "TOKEN"}}, out["parameters"])
	assert.NotContains(t, string(got.Output), "should-never-appear")

	got, err = s.ExecuteTool(context.Background(), f.config(nil), request(toolListBuilds, map[string]any{"job": "deploy-api", "limit": int64(1)}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(got.Output, &out))
	assert.Len(t, out["builds"], 1)

	got, err = s.ExecuteTool(context.Background(), f.config(nil), request(toolConsoleTail, map[string]any{"job": "deploy-api", "max_bytes": int64(1024)}))
	require.NoError(t, err)
	assert.True(t, got.Untrusted)
	require.NoError(t, json.Unmarshal(got.Output, &out))
	assert.Equal(t, float64(7), out["build"])
	assert.Equal(t, true, out["truncated"])
	assert.Equal(t, float64(5018), out["bytes_read"])
	tail := out["log_tail"].(string)
	assert.Len(t, tail, 1024)
	assert.True(t, strings.HasSuffix(tail, "Finished: SUCCESS\n"))
}

func TestPlanRefusesReadTools(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).PlanTool(context.Background(), f.config(nil), request(toolGetBuild, map[string]any{"job": "deploy-api"}))
	assert.Error(t, err)
}

func TestTrimToRune(t *testing.T) {
	assert.Equal(t, "é!", string(trimToRune([]byte("é!"))))
	assert.Equal(t, "!", string(trimToRune([]byte("é!")[1:])))
}

func copyMap(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}
