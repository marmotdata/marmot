package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	schedulepb "go.temporal.io/api/schedule/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "temporal", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 8)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"host_port": "temporal.internal:7233", "namespaces": []any{"orders"}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"host_port": "temporal.internal"})
	assert.Error(t, err)
}

// TestAgainstTemporal drives the built binary against a real Temporal server, such as `temporal server start-dev`, when TEMPORAL_TEST_ADDRESS names one: it seeds a schedule and a workflow in the default namespace, discovers them, reads the schedule with a tool, pauses it and undoes the pause, and cancels the workflow, each over the wire and in a process of its own. test/e2e/plugins/temporal README shows how to start one.
func TestAgainstTemporal(t *testing.T) {
	addr := os.Getenv("TEMPORAL_TEST_ADDRESS")
	if addr == "" {
		t.Skip("TEMPORAL_TEST_ADDRESS is not set")
	}
	ctx := context.Background()
	const ns = "default"
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	scheduleID, workflowID, wfType := "live-"+suffix, "live-wf-"+suffix, "LiveCheck"+suffix

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	wf := workflowservice.NewWorkflowServiceClient(conn)

	_, err = wf.CreateSchedule(ctx, &workflowservice.CreateScheduleRequest{
		Namespace: ns, ScheduleId: scheduleID, RequestId: suffix,
		Schedule: &schedulepb.Schedule{
			Spec: &schedulepb.ScheduleSpec{CronString: []string{"30 2 * * *"}},
			Action: &schedulepb.ScheduleAction{Action: &schedulepb.ScheduleAction_StartWorkflow{StartWorkflow: &workflowpb.NewWorkflowExecutionInfo{
				WorkflowId: "live-sched-" + suffix, WorkflowType: &commonpb.WorkflowType{Name: wfType}, TaskQueue: &taskqueuepb.TaskQueue{Name: "live-q"},
			}}},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = wf.DeleteSchedule(context.Background(), &workflowservice.DeleteScheduleRequest{Namespace: ns, ScheduleId: scheduleID})
	})
	_, err = wf.StartWorkflowExecution(ctx, &workflowservice.StartWorkflowExecutionRequest{
		Namespace: ns, WorkflowId: workflowID, RequestId: suffix + "-wf",
		WorkflowType: &commonpb.WorkflowType{Name: wfType}, TaskQueue: &taskqueuepb.TaskQueue{Name: "live-q"},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = wf.TerminateWorkflowExecution(context.Background(), &workflowservice.TerminateWorkflowExecutionRequest{Namespace: ns, WorkflowExecution: &commonpb.WorkflowExecution{WorkflowId: workflowID}})
	})

	bin := plugintest.Build(t, ".")
	config := pluginsdk.RawConfig{"host_port": addr, "namespaces": []any{ns}, "tools": map[string]any{"namespaces": []any{ns}}}

	// Visibility trails the write, so discovery is retried until the seeded objects show; the assertion is on what it then finds.
	var result *pluginsdk.DiscoveryResult
	deadline := time.Now().Add(30 * time.Second)
	for {
		result, err = bin.Discover(ctx, config)
		require.NoError(t, err)
		if hasMRN(result, "mrn://asset/schedule/temporal/default."+scheduleID) && hasMRN(result, "mrn://asset/task-queue/temporal/default.live-q") || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	wfMRN := "mrn://asset/workflow/temporal/default." + "livecheck" + suffix
	require.True(t, hasMRN(result, "mrn://asset/schedule/temporal/default."+scheduleID), "schedule not discovered")
	require.True(t, hasMRN(result, wfMRN), "workflow type not discovered")
	assert.Contains(t, result.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/schedule/temporal/default." + scheduleID, Target: wfMRN, Type: "TRIGGERS"})
	assert.Contains(t, result.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/task-queue/temporal/default.live-q", Target: wfMRN, Type: "DEPENDS_ON"})

	stamp := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:live@example.com", Origin: "task_run:00000000-0000-0000-0000-00000000000a"}
	}
	schedParams := map[string]any{"namespace": ns, "schedule_id": scheduleID}

	// Read tool.
	read, err := bin.ExecuteTool(ctx, config, stamp("describe_schedule", schedParams))
	require.NoError(t, err)
	var described struct {
		WorkflowType string   `json:"workflow_type"`
		Spec         []string `json:"spec"`
		Paused       bool     `json:"paused"`
	}
	require.NoError(t, json.Unmarshal(read.Output, &described))
	assert.Equal(t, wfType, described.WorkflowType)
	assert.Equal(t, []string{"30 2 * * *"}, described.Spec)
	assert.False(t, described.Paused)

	// Reversible write and its undo, each planned and executed in separate processes.
	pauseReq := stamp("pause_schedule", map[string]any{"namespace": ns, "schedule_id": scheduleID, "reason": "live test"})
	plan, err := bin.PlanTool(ctx, config, pauseReq)
	require.NoError(t, err)
	pauseReq.Precondition = plan.Precondition
	res, err := bin.ExecuteTool(ctx, config, pauseReq)
	require.NoError(t, err)
	// The tool waits for the schedule to apply the patch before it returns, so the state is read once, without retrying.
	got, err := wf.DescribeSchedule(ctx, &workflowservice.DescribeScheduleRequest{Namespace: ns, ScheduleId: scheduleID})
	require.NoError(t, err)
	assert.True(t, got.GetSchedule().GetState().GetPaused())
	assert.Empty(t, res.Warnings)
	assert.Equal(t, "live test [Marmot task_run:00000000-0000-0000-0000-00000000000a]", got.GetSchedule().GetState().GetNotes())

	// The executed plan's precondition no longer holds.
	_, err = bin.ExecuteTool(ctx, config, pauseReq)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "re-executing a pause must be refused: %v", err)

	require.NotNil(t, res.Undo)
	undo := stamp(res.Undo.Tool, res.Undo.Params)
	plan, err = bin.PlanTool(ctx, config, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, config, undo)
	require.NoError(t, err)
	got, err = wf.DescribeSchedule(ctx, &workflowservice.DescribeScheduleRequest{Namespace: ns, ScheduleId: scheduleID})
	require.NoError(t, err)
	assert.False(t, got.GetSchedule().GetState().GetPaused())

	// Terminating is off unless the runner allows it.
	_, err = bin.PlanTool(ctx, config, stamp("terminate_workflow", map[string]any{"namespace": ns, "workflow_id": workflowID, "reason": "live test"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// Irreversible write: cancel the running workflow.
	cancelReq := stamp("cancel_workflow", map[string]any{"namespace": ns, "workflow_id": workflowID, "reason": "live test"})
	plan, err = bin.PlanTool(ctx, config, cancelReq)
	require.NoError(t, err)
	cancelReq.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, config, cancelReq)
	require.NoError(t, err)
	hist, err := wf.GetWorkflowExecutionHistory(ctx, &workflowservice.GetWorkflowExecutionHistoryRequest{Namespace: ns, Execution: &commonpb.WorkflowExecution{WorkflowId: workflowID}})
	require.NoError(t, err)
	var cancelRequested bool
	for _, ev := range hist.GetHistory().GetEvents() {
		if ev.GetEventType() == enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_CANCEL_REQUESTED {
			cancelRequested = true
			assert.Equal(t, "live test [Marmot task_run:00000000-0000-0000-0000-00000000000a]", ev.GetWorkflowExecutionCancelRequestedEventAttributes().GetCause())
		}
	}
	assert.True(t, cancelRequested, "the workflow's history has no cancel request")
}

func hasMRN(r *pluginsdk.DiscoveryResult, mrn string) bool {
	for _, a := range r.Assets {
		if a.MRN != nil && *a.MRN == mrn {
			return true
		}
	}
	return false
}
