package powerbi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:0f2d"

func toolConfig() pluginsdk.RawConfig {
	return secretConfig(map[string]any{"tools": map[string]any{"workspaces": []any{testWS}}})
}

func toolReq(tool string, extra map[string]any) pluginsdk.ToolRequest {
	params := map[string]any{"workspace_id": testWS, "dataset_id": testDataset}
	for k, v := range extra {
		params[k] = v
	}
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: testOrigin}
}

func code(err error) codes.Code { return status.Code(err) }

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, spec := range ToolSpecs() {
		switch spec.Name {
		case toolRefreshHistory, toolRefreshSchedule:
			assert.True(t, spec.ReadOnly(), spec.Name)
		case toolRefresh, toolCancelRefresh:
			assert.Equal(t, pluginsdk.ReversibilityIrreversible, spec.Reversibility, spec.Name)
		}
	}
}

func TestRefreshHistoryReads(t *testing.T) {
	f := newFake(t)
	f.history = []refresh{{RequestID: testRefresh, RefreshType: "Scheduled", Status: refreshFailed, StartTime: "2017-06-13T09:25:43.153Z", EndTime: "2017-06-13T09:31:43.153Z", ServiceExceptionJSON: `{"errorCode":"ModelRefreshFailed_CredentialsNotSpecified"}`}}
	// Reads need no tools.workspaces entry.
	result, err := f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolRefreshHistory, map[string]any{"top": int64(3)}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out struct {
		Refreshes []refresh `json:"refreshes"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &out))
	require.Len(t, out.Refreshes, 1)
	assert.Equal(t, refreshFailed, out.Refreshes[0].Status)
	assert.Contains(t, f.requests, "GET /v1.0/myorg/groups/"+testWS+"/datasets/"+testDataset+"/refreshes?$top=3")
	assert.Contains(t, f.agents, "marmot-plugin-powerbi ("+testOrigin+")", "the run is stamped on every call")

	result, err = f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolRefreshSchedule, nil))
	require.NoError(t, err)
	assert.JSONEq(t, `{"days":["Monday"],"times":["07:00"],"enabled":true,"localTimeZoneId":"UTC","notifyOption":"NoNotification"}`, string(result.Output))
}

func TestRefreshPlansThenRunsOnTheStateItSaw(t *testing.T) {
	f := newFake(t)
	f.history = []refresh{{RequestID: testRefresh, RefreshType: "Scheduled", Status: refreshCompleted, EndTime: "2017-06-13T09:31:43.153Z"}}
	s := f.source()
	req := toolReq(toolRefresh, nil)

	plan, err := s.PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Zero(t, f.refreshCalls, "a plan changes nothing")
	assert.NotEmpty(t, plan.Warnings)

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, 1, f.refreshCalls)
	assert.Contains(t, result.Summary, "87f31ef7-1e3a-4006-9b0b-191693e79e9e")

	// Another refresh finished in between: the plan is stale.
	f.history = []refresh{{RequestID: "11111111-25d1-44f8-8576-136d7e9014b1", Status: refreshCompleted}}
	_, err = s.ExecuteTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Equal(t, 1, f.refreshCalls)

	// One is running: refused at plan time.
	f.history = []refresh{{RequestID: testRefresh, Status: refreshRunning}}
	_, err = s.PlanTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestWritesStayInsideToolsWorkspaces(t *testing.T) {
	f := newFake(t)
	for _, tool := range []string{toolRefresh, toolDisableSchedule, toolEnableSchedule} {
		_, err := f.source().PlanTool(context.Background(), secretConfig(nil), toolReq(tool, nil))
		assert.Equal(t, codes.PermissionDenied, code(err), tool)
	}
	_, err := f.source().PlanTool(context.Background(), secretConfig(nil), toolReq(toolCancelRefresh, map[string]any{"refresh_id": testRefresh}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.requests, "nothing is read for a workspace out of scope")
}

func TestCancelRefresh(t *testing.T) {
	f := newFake(t)
	f.history = []refresh{{RequestID: testRefresh, Status: refreshRunning}}
	s := f.source()
	req := toolReq(toolCancelRefresh, map[string]any{"refresh_id": strings.ToUpper(testRefresh)})
	plan, err := s.PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{testRefresh}, f.cancelled)

	f.history = []refresh{{RequestID: testRefresh, Status: refreshCompleted}}
	_, err = s.PlanTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err), "a finished refresh cannot be cancelled")

	_, err = s.PlanTool(context.Background(), toolConfig(), toolReq(toolCancelRefresh, map[string]any{"refresh_id": "22222222-25d1-44f8-8576-136d7e9014b1"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestScheduleOffAndBackOn(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := toolReq(toolDisableSchedule, nil)
	plan, err := s.PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	require.Len(t, f.patches, 1)
	assert.Equal(t, map[string]any{"value": map[string]any{"enabled": false}}, f.patches[0], "only enabled changes")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolEnableSchedule, result.Undo.Tool)
	assert.Empty(t, result.Warnings, "the undo is the declared inverse with valid parameters")

	_, err = s.PlanTool(context.Background(), toolConfig(), toolReq(toolDisableSchedule, nil))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already off")

	undo := pluginsdk.ToolRequest{Tool: result.Undo.Tool, Params: result.Undo.Params, Identity: "user:alice@example.com", Origin: testOrigin}
	plan, err = s.PlanTool(context.Background(), toolConfig(), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(), undo)
	require.NoError(t, err)
	assert.True(t, f.schedule.Enabled)

	f.schedule = schedule{Enabled: false}
	_, err = s.PlanTool(context.Background(), toolConfig(), toolReq(toolEnableSchedule, nil))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a schedule with no days is not turned on")
}

func TestRefreshFailedTrigger(t *testing.T) {
	f := newFake(t)
	f.datasets = []watchedDataset{{ID: testDataset, Name: "Revenue", IsRefreshable: true}, {ID: "33333333-25d1-44f8-8576-136d7e9014b1", Name: "Push", IsRefreshable: false}}
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	f.history = []refresh{{RequestID: "44444444-25d1-44f8-8576-136d7e9014b1", Status: refreshFailed, EndTime: old}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan pluginsdk.TriggerEvent, 4)
	done := make(chan error, 1)
	go func() {
		done <- f.source().Watch(ctx, secretConfig(nil), triggerRefreshFailed, map[string]any{"workspaces": []string{testWS}}, func(ev pluginsdk.TriggerEvent) error {
			checked, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
			if err != nil {
				return err
			}
			events <- checked
			return nil
		})
	}()

	time.Sleep(30 * time.Millisecond)
	f.mu.Lock()
	f.history = append([]refresh{{RequestID: testRefresh, RefreshType: "Scheduled", Status: refreshFailed, EndTime: time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano), ServiceExceptionJSON: `{"errorCode":"ModelRefreshFailed_CredentialsNotSpecified"}`}}, f.history...)
	f.mu.Unlock()

	select {
	case ev := <-events:
		assert.Equal(t, testDataset, ev.Target.Name)
		assert.Equal(t, testWS, ev.Target.Namespace)
		assert.Equal(t, "ModelRefreshFailed_CredentialsNotSpecified", ev.Facts["error_code"])
		assert.Equal(t, testRefresh, ev.Facts["refresh_id"])
		assert.Equal(t, "Revenue", ev.Facts["dataset_name"])
	case <-time.After(2 * time.Second):
		t.Fatal("no event for the new failure")
	}
	time.Sleep(30 * time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	assert.Empty(t, events, "the failure before the watch started and repeats of the new one are not reported")
	for _, r := range f.requests {
		assert.NotContains(t, r, "33333333", "a model that cannot refresh is not polled")
	}
}
