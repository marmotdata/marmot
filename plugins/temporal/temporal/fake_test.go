package temporal

import (
	"context"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	namespacepb "go.temporal.io/api/namespace/v1"
	"go.temporal.io/api/nexus/v1"
	"go.temporal.io/api/operatorservice/v1"
	schedulepb "go.temporal.io/api/schedule/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeExec is one workflow execution the fake's visibility store holds.
type fakeExec struct {
	id, run, wfType, queue string
	status                 enumspb.WorkflowExecutionStatus
	start, close           time.Time
}

// fakeTemporal is an in-process Temporal frontend holding namespaces, schedules, executions and Nexus endpoints, with a visibility query evaluator for exactly the query shapes the plugin writes. It records every query and every change so tests can assert on them.
type fakeTemporal struct {
	workflowservice.UnimplementedWorkflowServiceServer
	operatorservice.UnimplementedOperatorServiceServer

	mu         sync.Mutex
	namespaces []*workflowservice.DescribeNamespaceResponse
	schedules  map[string]*workflowservice.DescribeScheduleResponse // namespace/id
	listOnly   []string                                             // schedule IDs listed but gone when described
	execs      map[string][]fakeExec
	endpoints  []*nexus.Endpoint
	// failDescribe makes DescribeSchedule fail with this code.
	failDescribe codes.Code
	// nexusErr makes ListNexusEndpoints fail.
	nexusErr error
	// ignoreExclusions makes visibility ignore != terms, as a broken server would.
	ignoreExclusions bool

	queries []string
	patches []*workflowservice.PatchScheduleRequest
	cancels []*workflowservice.RequestCancelWorkflowExecutionRequest
	terms   []*workflowservice.TerminateWorkflowExecutionRequest
	headers []map[string][]string
}

func newFake() *fakeTemporal {
	return &fakeTemporal{schedules: map[string]*workflowservice.DescribeScheduleResponse{}, execs: map[string][]fakeExec{}}
}

// start serves the fake on a loopback port and returns a config pointing at it.
func (f *fakeTemporal) start(t *testing.T) pluginsdk.RawConfig {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		f.mu.Lock()
		md := map[string][]string{}
		if m, ok := metadataFrom(ctx); ok {
			md = m
		}
		f.headers = append(f.headers, md)
		f.mu.Unlock()
		return h(ctx, req)
	}))
	workflowservice.RegisterWorkflowServiceServer(srv, f)
	operatorservice.RegisterOperatorServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return pluginsdk.RawConfig{"host_port": lis.Addr().String()}
}

func namespaceResp(name string, state enumspb.NamespaceState) *workflowservice.DescribeNamespaceResponse {
	return &workflowservice.DescribeNamespaceResponse{
		NamespaceInfo: &namespacepb.NamespaceInfo{Name: name, Id: "id-" + name, State: state, Description: "The " + name + " namespace", OwnerEmail: "team@example.com"},
		Config: &namespacepb.NamespaceConfig{
			WorkflowExecutionRetentionTtl: durationpb.New(7 * 24 * time.Hour),
			HistoryArchivalState:          enumspb.ARCHIVAL_STATE_ENABLED,
			VisibilityArchivalState:       enumspb.ARCHIVAL_STATE_DISABLED,
		},
	}
}

func scheduleResp(wfType, queue string, paused bool, token string) *workflowservice.DescribeScheduleResponse {
	return &workflowservice.DescribeScheduleResponse{
		Schedule: &schedulepb.Schedule{
			Spec: &schedulepb.ScheduleSpec{StructuredCalendar: []*schedulepb.StructuredCalendarSpec{{
				Second: []*schedulepb.Range{{Start: 0}}, Minute: []*schedulepb.Range{{Start: 0}}, Hour: []*schedulepb.Range{{Start: 6, End: 6, Step: 1}},
				DayOfMonth: []*schedulepb.Range{{Start: 1, End: 31, Step: 1}}, Month: []*schedulepb.Range{{Start: 1, End: 12, Step: 1}}, DayOfWeek: []*schedulepb.Range{{Start: 0, End: 6, Step: 1}},
			}}},
			Action: &schedulepb.ScheduleAction{Action: &schedulepb.ScheduleAction_StartWorkflow{StartWorkflow: &workflowpb.NewWorkflowExecutionInfo{
				WorkflowId: wfType + "-scheduled", WorkflowType: &commonpb.WorkflowType{Name: wfType}, TaskQueue: &taskqueuepb.TaskQueue{Name: queue},
			}}},
			Policies: &schedulepb.SchedulePolicies{OverlapPolicy: enumspb.SCHEDULE_OVERLAP_POLICY_BUFFER_ONE, CatchupWindow: durationpb.New(time.Hour)},
			State:    &schedulepb.ScheduleState{Paused: paused},
		},
		Info:          &schedulepb.ScheduleInfo{CreateTime: timestamppb.New(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)), ActionCount: 4},
		ConflictToken: []byte(token),
	}
}

func (f *fakeTemporal) DescribeNamespace(_ context.Context, req *workflowservice.DescribeNamespaceRequest) (*workflowservice.DescribeNamespaceResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ns := range f.namespaces {
		if ns.GetNamespaceInfo().GetName() == req.GetNamespace() {
			return ns, nil
		}
	}
	return nil, status.Errorf(codes.NotFound, "namespace %s not found", req.GetNamespace())
}

func (f *fakeTemporal) ListNamespaces(_ context.Context, req *workflowservice.ListNamespacesRequest) (*workflowservice.ListNamespacesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// One namespace per page, to exercise paging.
	i := 0
	if len(req.GetNextPageToken()) > 0 {
		i = int(req.GetNextPageToken()[0])
	}
	resp := &workflowservice.ListNamespacesResponse{Namespaces: f.namespaces[i : i+1]}
	if i+1 < len(f.namespaces) {
		resp.NextPageToken = []byte{byte(i + 1)}
	}
	return resp, nil
}

func (f *fakeTemporal) ListSchedules(_ context.Context, req *workflowservice.ListSchedulesRequest) (*workflowservice.ListSchedulesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &workflowservice.ListSchedulesResponse{}
	for key := range f.schedules {
		ns, id, _ := strings.Cut(key, "/")
		if ns == req.GetNamespace() {
			resp.Schedules = append(resp.Schedules, &schedulepb.ScheduleListEntry{ScheduleId: id})
		}
	}
	for _, id := range f.listOnly {
		resp.Schedules = append(resp.Schedules, &schedulepb.ScheduleListEntry{ScheduleId: id})
	}
	return resp, nil
}

func (f *fakeTemporal) DescribeSchedule(_ context.Context, req *workflowservice.DescribeScheduleRequest) (*workflowservice.DescribeScheduleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDescribe != codes.OK {
		return nil, status.Error(f.failDescribe, "refused")
	}
	s, ok := f.schedules[req.GetNamespace()+"/"+req.GetScheduleId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "schedule not found")
	}
	return s, nil
}

func (f *fakeTemporal) PatchSchedule(_ context.Context, req *workflowservice.PatchScheduleRequest) (*workflowservice.PatchScheduleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patches = append(f.patches, req)
	s, ok := f.schedules[req.GetNamespace()+"/"+req.GetScheduleId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "schedule not found")
	}
	st := s.GetSchedule().GetState()
	switch {
	case req.GetPatch().GetPause() != "":
		st.Paused, st.Notes = true, req.GetPatch().GetPause()
	case req.GetPatch().GetUnpause() != "":
		st.Paused, st.Notes = false, req.GetPatch().GetUnpause()
	case req.GetPatch().GetTriggerImmediately() != nil:
		s.Info.ActionCount++
	}
	s.ConflictToken = append(s.ConflictToken, '+')
	return &workflowservice.PatchScheduleResponse{}, nil
}

func (f *fakeTemporal) DescribeWorkflowExecution(_ context.Context, req *workflowservice.DescribeWorkflowExecutionRequest) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.execs[req.GetNamespace()] {
		if e.id == req.GetExecution().GetWorkflowId() && (req.GetExecution().GetRunId() == "" || req.GetExecution().GetRunId() == e.run) {
			return &workflowservice.DescribeWorkflowExecutionResponse{
				WorkflowExecutionInfo: toInfo(e),
				PendingActivities: []*workflowpb.PendingActivityInfo{{
					ActivityId: "1", ActivityType: &commonpb.ActivityType{Name: "Charge"}, State: enumspb.PENDING_ACTIVITY_STATE_SCHEDULED, Attempt: 3,
				}},
			}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "workflow not found")
}

func (f *fakeTemporal) RequestCancelWorkflowExecution(_ context.Context, req *workflowservice.RequestCancelWorkflowExecutionRequest) (*workflowservice.RequestCancelWorkflowExecutionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, req)
	return &workflowservice.RequestCancelWorkflowExecutionResponse{}, nil
}

func (f *fakeTemporal) TerminateWorkflowExecution(_ context.Context, req *workflowservice.TerminateWorkflowExecutionRequest) (*workflowservice.TerminateWorkflowExecutionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terms = append(f.terms, req)
	return &workflowservice.TerminateWorkflowExecutionResponse{}, nil
}

func (f *fakeTemporal) ListNexusEndpoints(context.Context, *operatorservice.ListNexusEndpointsRequest) (*operatorservice.ListNexusEndpointsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nexusErr != nil {
		return nil, f.nexusErr
	}
	return &operatorservice.ListNexusEndpointsResponse{Endpoints: f.endpoints}, nil
}

func toInfo(e fakeExec) *workflowpb.WorkflowExecutionInfo {
	info := &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{WorkflowId: e.id, RunId: e.run},
		Type:      &commonpb.WorkflowType{Name: e.wfType},
		Status:    e.status,
		TaskQueue: e.queue,
		StartTime: timestamppb.New(e.start),
	}
	if !e.close.IsZero() {
		info.CloseTime = timestamppb.New(e.close)
	}
	return info
}

var (
	termPattern = regexp.MustCompile(`(WorkflowType|TaskQueue|ExecutionStatus|StartTime|CloseTime) (!=|=|>=) '((?:[^'\\]|\\.)*)'`)
	inPattern   = regexp.MustCompile(`(WorkflowType|ExecutionStatus) IN \(([^)]*)\)`)
	litPattern  = regexp.MustCompile(`'((?:[^'\\]|\\.)*)'`)
)

func unquote(s string) string {
	return strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(s)
}

func statusName(s enumspb.WorkflowExecutionStatus) string { return s.String() }

// matches evaluates the plugin's query shapes: terms joined by AND, with the one OR the plugin writes, (StartTime >= x OR ExecutionStatus = 'Running').
func (f *fakeTemporal) matches(e fakeExec, query string) bool {
	for _, m := range inPattern.FindAllStringSubmatch(query, -1) {
		var vals []string
		for _, l := range litPattern.FindAllStringSubmatch(m[2], -1) {
			vals = append(vals, unquote(l[1]))
		}
		v := e.wfType
		if m[1] == "ExecutionStatus" {
			v = statusName(e.status)
		}
		if !slices.Contains(vals, v) {
			return false
		}
	}
	for _, m := range termPattern.FindAllStringSubmatch(query, -1) {
		attr, op, val := m[1], m[2], unquote(m[3])
		switch attr {
		case "StartTime":
			since, _ := time.Parse(time.RFC3339, val)
			if e.start.Before(since) && e.status != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
				return false
			}
			continue
		case "CloseTime":
			since, _ := time.Parse(time.RFC3339, val)
			if e.close.IsZero() || e.close.Before(since) {
				return false
			}
			continue
		case "ExecutionStatus":
			if strings.Contains(query, "OR ExecutionStatus = 'Running'") && val == "Running" {
				continue // part of the StartTime disjunction
			}
		}
		v := map[string]string{"WorkflowType": e.wfType, "TaskQueue": e.queue, "ExecutionStatus": statusName(e.status)}[attr]
		if op == "!=" {
			if f.ignoreExclusions {
				continue
			}
			if v == val {
				return false
			}
		} else if v != val {
			return false
		}
	}
	return true
}

func (f *fakeTemporal) ListWorkflowExecutions(_ context.Context, req *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, req.GetQuery())
	resp := &workflowservice.ListWorkflowExecutionsResponse{}
	for _, e := range f.execs[req.GetNamespace()] {
		if f.matches(e, req.GetQuery()) {
			resp.Executions = append(resp.Executions, toInfo(e))
		}
	}
	if n := int(req.GetPageSize()); n > 0 && len(resp.Executions) > n {
		resp.Executions = resp.Executions[:n]
		resp.NextPageToken = []byte("more")
	}
	return resp, nil
}

// seeded returns a fake holding an orders namespace with a schedule, executions of two types on two queues, an old closed execution outside the lookback and a Nexus endpoint, and the time discovery runs at.
func seeded() (*fakeTemporal, time.Time) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	f := newFake()
	f.namespaces = []*workflowservice.DescribeNamespaceResponse{namespaceResp("orders", enumspb.NAMESPACE_STATE_REGISTERED)}
	f.schedules["orders/nightly"] = scheduleResp("OrdersETL", "etl", false, "t1")
	f.execs["orders"] = []fakeExec{
		{id: "etl-1", run: "r1", wfType: "OrdersETL", queue: "etl", status: enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, start: now.Add(-2 * time.Hour), close: now.Add(-time.Hour)},
		{id: "etl-2", run: "r2", wfType: "OrdersETL", queue: "etl-backfill", status: enumspb.WORKFLOW_EXECUTION_STATUS_FAILED, start: now.Add(-3 * time.Hour), close: now.Add(-2 * time.Hour)},
		{id: "inv-1", run: "r3", wfType: "Invoice's Sync", queue: "billing", status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, start: now.Add(-400 * 24 * time.Hour)},
		{id: "old-1", run: "r4", wfType: "Retired", queue: "old", status: enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, start: now.Add(-60 * 24 * time.Hour), close: now.Add(-59 * 24 * time.Hour)},
	}
	f.endpoints = []*nexus.Endpoint{{
		Id: "ep-1",
		Spec: &nexus.EndpointSpec{
			Name:        "payments",
			Description: &commonpb.Payload{Metadata: map[string][]byte{"encoding": []byte("json/plain")}, Data: []byte(`"Takes card payments"`)},
			Target:      &nexus.EndpointTarget{Variant: &nexus.EndpointTarget_Worker_{Worker: &nexus.EndpointTarget_Worker{Namespace: "orders", TaskQueue: "payments"}}},
		},
	}}
	return f, now
}

func metadataFrom(ctx context.Context) (map[string][]string, bool) {
	md, ok := metadata.FromIncomingContext(ctx)
	return md, ok
}
