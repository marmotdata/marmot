package kafkaconnect

import (
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ordersSinkWithTwoTasks is a JDBC sink whose config holds a password, split into two tasks, all RUNNING.
const ordersSinkWithTwoTasks = `{"status":{"name":"orders-sink","connector":{"state":"RUNNING","worker_id":"worker-1:8083"},"tasks":[{"id":0,"state":"RUNNING","worker_id":"worker-1:8083"},{"id":1,"state":"RUNNING","worker_id":"worker-2:8083"}],"type":"sink"},"info":{"name":"orders-sink","config":{"connector.class":"io.confluent.connect.jdbc.JdbcSinkConnector","connection.url":"jdbc:postgresql://db:5432/shop","connection.password":"s3cret-value","topics":"orders","tasks.max":"2","name":"orders-sink"},"tasks":[{"connector":"orders-sink","task":0},{"connector":"orders-sink","task":1}],"type":"sink"}}`

type toolHarness struct {
	t      *testing.T
	f      *fakeConnect
	config pluginsdk.RawConfig
}

func newToolHarness(t *testing.T, allowed ...any) *toolHarness {
	t.Helper()
	f := newFakeConnect().with(ordersSinkWithTwoTasks).with(fileSourceFixture)
	server := f.start(t)
	config := pluginsdk.RawConfig{"host": server.URL, "zone": "prod"}
	if allowed != nil {
		config["tools"] = map[string]any{"connectors": allowed}
	}
	return &toolHarness{t: t, f: f, config: config}
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:1"}
}

func (h *toolHarness) plan(req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return (&Source{}).PlanTool(h.t.Context(), h.config, req)
}

func (h *toolHarness) execute(req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	return (&Source{}).ExecuteTool(h.t.Context(), h.config, req)
}

// run plans a write and executes it against the plan's precondition.
func (h *toolHarness) run(req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	h.t.Helper()
	plan, err := h.plan(req)
	require.NoError(h.t, err)
	req.Precondition = plan.Precondition
	res, err := h.execute(req)
	require.NoError(h.t, err)
	return plan, res
}

func code(err error) codes.Code { return status.Code(err) }

func TestToolManifest_IsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestToolsConfig_HiddenFromTheForm(t *testing.T) {
	for _, field := range Meta().ConfigSpec {
		if field.Name == "tools" {
			assert.True(t, field.Hidden)
			return
		}
	}
	t.Fatal("config spec has no tools field")
}

func TestToolsConfig_RejectsABadPattern(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "http://connect:8083", "tools": map[string]any{"connectors": []any{"orders-["}}})
	assert.ErrorContains(t, err, "tools.connectors")
}

func TestWrites_WithoutAnAllowListAreDenied(t *testing.T) {
	h := newToolHarness(t)
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"}),
		toolReq(toolResumeConnector, map[string]any{"connector": "orders-sink"}),
		toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink"}),
		toolReq(toolRestartTask, map[string]any{"connector": "orders-sink", "task": int64(0)}),
	} {
		_, err := h.plan(req)
		assert.Equal(t, codes.PermissionDenied, code(err), req.Tool)
		_, err = h.execute(req)
		assert.Equal(t, codes.PermissionDenied, code(err), req.Tool)
	}
	assert.Empty(t, h.f.actions)
}

func TestWrites_OnlyReachConnectorsTheAllowListMatches(t *testing.T) {
	h := newToolHarness(t, "*-sink")
	_, err := h.plan(toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"}))
	require.NoError(t, err)
	_, err = h.plan(toolReq(toolPauseConnector, map[string]any{"connector": "orders-file-source"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestPause_PlansExecutesAndUndoesWithResume(t *testing.T) {
	h := newToolHarness(t, "orders-sink")

	plan, res := h.run(toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"}))
	assert.Equal(t, "mrn://asset/pipeline/kafka-connect@prod/orders-sink", plan.Target)
	assert.Equal(t, kindConnector, plan.TargetKind)
	assert.JSONEq(t, `{"state":"RUNNING"}`, string(plan.Before))
	assert.JSONEq(t, `{"state":"PAUSED"}`, string(plan.After))
	assert.Equal(t, "- state: RUNNING\n+ state: PAUSED\n", plan.Diff)
	assert.Equal(t, []string{"PUT /connectors/orders-sink/pause"}, h.f.actions)
	assert.Equal(t, statePaused, h.f.status("orders-sink").Connector.State)

	require.NotNil(t, res.Undo)
	assert.Equal(t, toolResumeConnector, res.Undo.Tool)
	assert.Equal(t, map[string]any{"connector": "orders-sink"}, res.Undo.Params)

	_, undone := h.run(toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, stateRunning, h.f.status("orders-sink").Connector.State)
	require.NotNil(t, undone.Undo)
	assert.Equal(t, toolPauseConnector, undone.Undo.Tool)
}

func TestPause_RefusedWhenAlreadyPausedOrStopped(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	h.f.setStates("orders-sink", statePaused)
	_, err := h.plan(toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.ErrorContains(t, err, "already paused")

	h.f.setStates("orders-sink", stateStopped)
	_, err = h.plan(toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestResume_RefusedUnlessPaused(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	for _, state := range []string{stateRunning, stateFailed, stateStopped} {
		h.f.setStates("orders-sink", state)
		_, err := h.plan(toolReq(toolResumeConnector, map[string]any{"connector": "orders-sink"}))
		assert.Equal(t, codes.FailedPrecondition, code(err), state)
	}
}

func TestWrite_RefusedWhenTheStateMovedSinceThePlan(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	req := toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"})
	plan, err := h.plan(req)
	require.NoError(t, err)

	// Still pausable, but not the state that was approved.
	h.f.setStates("orders-sink", stateFailed)
	req.Precondition = plan.Precondition
	_, err = h.execute(req)
	assert.Equal(t, codes.FailedPrecondition, code(err))

	// No longer pausable at all.
	h.f.setStates("orders-sink", statePaused)
	_, err = h.execute(req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, h.f.actions)
}

func TestWrite_WithoutAPreconditionDoesNothing(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	_, err := h.execute(toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, h.f.actions)
}

func TestWrite_UnknownConnectorIsNotFound(t *testing.T) {
	h := newToolHarness(t, "*")
	_, err := h.plan(toolReq(toolPauseConnector, map[string]any{"connector": "ghost"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestWrite_ARebalanceIsUnavailable(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	req := toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"})
	plan, err := h.plan(req)
	require.NoError(t, err)
	h.f.actionStatus = 409
	req.Precondition = plan.Precondition
	_, err = h.execute(req)
	assert.Equal(t, codes.Unavailable, code(err))
}

func TestRestartConnector_OnlyFailedWithNothingFailedIsRefused(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	_, err := h.plan(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink", "include_tasks": true, "only_failed": true}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.ErrorContains(t, err, "neither")

	_, err = h.plan(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink", "only_failed": true}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestRestartConnector_RestartsOnlyTheFailedTask(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	h.f.setStates("orders-sink", stateRunning, stateRunning, stateFailed)

	plan, res := h.run(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink", "include_tasks": true, "only_failed": true}))
	assert.Equal(t, "Restart task 1 of Kafka Connect connector orders-sink", plan.Summary)
	assert.JSONEq(t, `{"tasks":{"1":"FAILED"}}`, string(plan.Before))
	assert.Equal(t, []string{"POST /connectors/orders-sink/restart?includeTasks=true&onlyFailed=true"}, h.f.actions)
	assert.JSONEq(t, `{"connector":"RUNNING","tasks":{"1":"RESTARTING"}}`, string(res.After))
	assert.Nil(t, res.Undo)
	assert.Empty(t, res.Warnings)
	assert.Equal(t, stateRunning, h.f.status("orders-sink").Tasks[1].State)
}

func TestRestartConnector_EverythingWhenAskedForTasks(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	plan, _ := h.run(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink", "include_tasks": true}))
	assert.Equal(t, "Restart the connector instance and tasks 0, 1 of Kafka Connect connector orders-sink", plan.Summary)
	assert.JSONEq(t, `{"connector":"RUNNING","tasks":{"0":"RUNNING","1":"RUNNING"}}`, string(plan.Before))
}

func TestRestartConnector_ConnectorAloneByDefault(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	plan, res := h.run(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink"}))
	assert.Equal(t, "Restart the connector instance of Kafka Connect connector orders-sink", plan.Summary)
	assert.Equal(t, []string{"POST /connectors/orders-sink/restart?includeTasks=false&onlyFailed=false"}, h.f.actions)
	assert.Empty(t, res.Warnings)
}

func TestRestartConnector_WarnsWhenAnOldWorkerIgnoresTheFlags(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	h.f.oldWorker = true
	h.f.setStates("orders-sink", stateFailed)
	_, res := h.run(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink", "include_tasks": true, "only_failed": true}))
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "predates Kafka 3.0")
}

func TestRestartConnector_RefusedWhilePaused(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	h.f.setStates("orders-sink", statePaused)
	_, err := h.plan(toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.ErrorContains(t, err, "resume it first")
}

func TestRestartConnector_StaleWhenATaskChanged(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	req := toolReq(toolRestartConnector, map[string]any{"connector": "orders-sink"})
	plan, err := h.plan(req)
	require.NoError(t, err)
	h.f.setStates("orders-sink", stateRunning, stateFailed)
	req.Precondition = plan.Precondition
	_, err = h.execute(req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestRestartTask_RestartsTheTask(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	h.f.setStates("orders-sink", stateRunning, stateRunning, stateFailed)
	plan, res := h.run(toolReq(toolRestartTask, map[string]any{"connector": "orders-sink", "task": int64(1)}))
	assert.Equal(t, "mrn://asset/task/kafka-connect@prod/orders-sink.task-1", plan.Target)
	assert.Equal(t, kindTask, plan.TargetKind)
	assert.JSONEq(t, `{"state":"FAILED"}`, string(plan.Before))
	assert.Equal(t, []string{"POST /connectors/orders-sink/tasks/1/restart"}, h.f.actions)
	assert.Nil(t, res.Undo)
	assert.Equal(t, stateRunning, h.f.status("orders-sink").Tasks[1].State)
}

func TestRestartTask_UnknownTaskIsNotFound(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	_, err := h.plan(toolReq(toolRestartTask, map[string]any{"connector": "orders-sink", "task": int64(7)}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestRestartTask_RefusedWhilePaused(t *testing.T) {
	h := newToolHarness(t, "orders-sink")
	h.f.setStates("orders-sink", statePaused, statePaused, statePaused)
	_, err := h.plan(toolReq(toolRestartTask, map[string]any{"connector": "orders-sink", "task": int64(0)}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestGetConnectorStatus_NamesAndStatesOnly(t *testing.T) {
	h := newToolHarness(t) // reads need no allow-list entry
	h.f.setStates("orders-sink", stateRunning, stateRunning, stateFailed)

	res, err := h.execute(toolReq(toolGetConnectorStatus, map[string]any{"connector": "orders-sink"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, "mrn://asset/pipeline/kafka-connect@prod/orders-sink", res.Target)
	assert.JSONEq(t, `{"connector":"orders-sink","type":"sink","state":"RUNNING","worker_id":"worker-1:8083","tasks":[{"id":0,"state":"RUNNING","worker_id":"worker-1:8083"},{"id":1,"state":"FAILED","worker_id":"worker-2:8083"}]}`, string(res.Output))

	whole, err := json.Marshal(res)
	require.NoError(t, err)
	for _, leak := range []string{"s3cret-value", "jdbc:postgresql", "ConnectException", "connection."} {
		assert.False(t, strings.Contains(string(whole), leak), "the read returned %q", leak)
	}
	assert.Empty(t, h.f.actions)
	for _, r := range h.f.requests {
		assert.NotContains(t, r, "expand=info", "the read asked for the config")
	}
}

func TestGetConnectorStatus_UnknownConnectorIsNotFound(t *testing.T) {
	h := newToolHarness(t)
	_, err := h.execute(toolReq(toolGetConnectorStatus, map[string]any{"connector": "ghost"}))
	assert.Equal(t, codes.NotFound, code(err))
}
