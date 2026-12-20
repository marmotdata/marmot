package temporal

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	enumspb "go.temporal.io/api/enums/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Temporal and report workflow executions that ended badly as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerWorkflowFailed = "workflow_failed"

	conditionFailed     = "failed"
	conditionTimedOut   = "timed_out"
	conditionTerminated = "terminated"

	defaultPollSeconds = 60
	// visibilityLag is how far back each poll reaches past the last one, since visibility records can arrive after the close time they carry. Executions already reported are remembered, so the overlap never reports one twice.
	visibilityLag = 2 * time.Minute
	// maxPerPoll bounds the executions one poll reads; the rest are read by the next poll.
	maxPerPoll = 200
)

var failureConditions = []string{conditionFailed, conditionTimedOut, conditionTerminated}

var conditionStatus = map[string]string{
	conditionFailed:     "Failed",
	conditionTimedOut:   "TimedOut",
	conditionTerminated: "Terminated",
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerWorkflowFailed,
		Version: 1,
		Title:   "Workflow execution failed",
		Description: "Fires once per execution when an execution of a watched workflow type in one namespace closes as failed or timed out, and as terminated when asked for. Executions that closed before the watch started are not reported. " +
			"Reads Temporal's visibility store, which can trail the server by a few seconds.",
		Targets:    []pluginsdk.TargetKind{kindWorkflow},
		Conditions: failureConditions,
		Params: []pluginsdk.ToolParam{
			{Name: "namespace", Description: "Namespace to watch, such as orders", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `[A-Za-z0-9][A-Za-z0-9._-]{0,254}`},
			{Name: "workflow_types", Description: "Workflow types to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: maxIDLength},
			{Name: "conditions", Description: "Conditions to report. Defaults to failed and timed_out", Type: pluginsdk.ParamEnumList, MaxItems: len(failureConditions), Enum: failureConditions},
			{Name: "poll_seconds", Description: "How often to ask Temporal. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Temporal will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerWorkflowFailed {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newFailureWatch(params, emit, time.Now)
	if err != nil {
		return err
	}
	if len(config.Namespaces) > 0 && !slices.Contains(config.Namespaces, w.namespace) {
		return status.Errorf(codes.PermissionDenied, "namespace %s is not one this pipeline catalogs", w.namespace)
	}
	c, err := dial(ctx, config, "marmot-plugin-temporal/triggers")
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	w.c = c
	return w.run(ctx)
}

// failureWatch polls Temporal for one workflow_failed trigger.
type failureWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	namespace  string
	types      []string
	conditions []string
	poll       time.Duration
	// started is when the watch began; nothing that closed earlier is reported.
	started time.Time
	// since is the close time the next poll reads from, before the lag is taken off.
	since time.Time
	// fired holds the runs already reported, with their close time, until they fall out of the poll's window.
	fired map[string]time.Time
}

func newFailureWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*failureWatch, error) {
	namespace, _ := params["namespace"].(string)
	if !namespacePattern.MatchString(namespace) {
		return nil, status.Error(codes.InvalidArgument, "namespace: name the namespace to watch")
	}
	types, _ := params["workflow_types"].([]string)
	if len(types) == 0 {
		return nil, status.Error(codes.InvalidArgument, "workflow_types: name at least one workflow type to watch")
	}
	conditions, _ := params["conditions"].([]string)
	if len(conditions) == 0 {
		conditions = []string{conditionFailed, conditionTimedOut}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now().UTC().Truncate(time.Second)
	return &failureWatch{
		emit: emit, now: now, namespace: namespace, types: types, conditions: conditions,
		poll: time.Duration(pollSeconds) * time.Second, started: start, since: start, fired: map[string]time.Time{},
	}, nil
}

func (w *failureWatch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll after the first is logged and retried on the next tick: Temporal being briefly unreachable should not end the watch.
			log.Warn().Err(err).Str("trigger", triggerWorkflowFailed).Msg("Polling Temporal failed")
		}
	}
}

// query selects executions of the watched types that closed in a watched condition since from.
func (w *failureWatch) query(from time.Time) string {
	types := make([]string, len(w.types))
	for i, t := range w.types {
		types[i] = quote(t)
	}
	statuses := make([]string, 0, len(w.conditions))
	for _, c := range w.conditions {
		statuses = append(statuses, quote(conditionStatus[c]))
	}
	return fmt.Sprintf("WorkflowType IN (%s) AND ExecutionStatus IN (%s) AND CloseTime >= '%s'",
		strings.Join(types, ", "), strings.Join(statuses, ", "), from.UTC().Format(time.RFC3339))
}

func (w *failureWatch) pollOnce(ctx context.Context) error {
	pollStart := w.now().UTC()
	from := w.since.Add(-visibilityLag)
	if from.Before(w.started) {
		from = w.started
	}
	var token []byte
	read := 0
	for read < maxPerPoll {
		cctx, cancel := w.c.call(ctx, w.namespace)
		resp, err := w.c.wf.ListWorkflowExecutions(cctx, &workflowservice.ListWorkflowExecutionsRequest{
			Namespace: w.namespace, PageSize: 100, NextPageToken: token, Query: w.query(from),
		})
		cancel()
		if err != nil {
			return describeErr("listing failed workflow executions in namespace "+w.namespace, err)
		}
		for _, x := range resp.GetExecutions() {
			read++
			if err := w.report(x); err != nil {
				return err
			}
		}
		if token = resp.GetNextPageToken(); len(token) == 0 {
			break
		}
	}
	w.since = pollStart
	// Forget runs that closed before the next window opens.
	for k, t := range w.fired {
		if t.Before(w.since.Add(-2 * visibilityLag)) {
			delete(w.fired, k)
		}
	}
	return nil
}

func (w *failureWatch) report(x *workflowpb.WorkflowExecutionInfo) error {
	runID := x.GetExecution().GetRunId()
	if _, done := w.fired[runID]; done {
		return nil
	}
	condition := ""
	switch x.GetStatus() {
	case enumspb.WORKFLOW_EXECUTION_STATUS_FAILED:
		condition = conditionFailed
	case enumspb.WORKFLOW_EXECUTION_STATUS_TIMED_OUT:
		condition = conditionTimedOut
	case enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED:
		condition = conditionTerminated
	default:
		return nil
	}
	closed := x.GetCloseTime().AsTime()
	w.fired[runID] = closed
	workflowID := x.GetExecution().GetWorkflowId()
	// A target name must be printable ASCII without spaces; a workflow ID that is not is named by its run ID, and travels as a fact only when it fits one.
	name := workflowID
	if !stampable(name) {
		name = runID
	}
	facts := map[string]any{
		"condition":      condition,
		"namespace":      w.namespace,
		"workflow_type":  x.GetType().GetName(),
		"run_id":         runID,
		"task_queue":     x.GetTaskQueue(),
		"history_length": x.GetHistoryLength(),
	}
	if len(workflowID) <= pluginsdk.MaxTriggerFactLength {
		facts["workflow_id"] = workflowID
	}
	for k, v := range facts {
		if s, ok := v.(string); ok && (len(s) > pluginsdk.MaxTriggerFactLength || s == "") {
			delete(facts, k)
		}
	}
	ev := pluginsdk.TriggerEvent{
		Trigger:     triggerWorkflowFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindWorkflow, Namespace: w.namespace, Name: name},
		Facts:       facts,
		ObservedAt:  closed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerWorkflowFailed, w.namespace, workflowID, runID),
	}
	if ev.ObservedAt.IsZero() || ev.ObservedAt.Unix() <= 0 {
		ev.ObservedAt = w.now()
	}
	if err := w.emit(ev); err != nil {
		return fmt.Errorf("reporting workflow %s run %s: %w", workflowID, runID, err)
	}
	return nil
}

// stampable reports whether s is printable ASCII without spaces and short enough to name a trigger target.
func stampable(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}
