package kafkaconnect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the write tools may change, on top of what the Connect credentials may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Connectors []string `json:"connectors,omitempty" label:"Connectors" description:"Names of the connectors the write tools may pause, resume and restart, or glob patterns such as orders-*. Empty allows none"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.Connectors {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("tools.connectors: an entry is empty")
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.connectors: %q is not a connector name or glob pattern: %w", e, err)
		}
	}
	return nil
}

// writable reports whether tools.connectors lets the write tools act on a connector.
func writable(allowed []string, name string) bool {
	for _, e := range allowed {
		if ok, _ := path.Match(e, name); ok {
			return true
		}
	}
	return false
}

func errNotAllowed(name string) error {
	return status.Errorf(codes.PermissionDenied, "tools.connectors does not let tools change Kafka Connect connector %s", name)
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindConnector pluginsdk.TargetKind = "kafkaconnect/connector"
	kindTask      pluginsdk.TargetKind = "kafkaconnect/task"
)

// Tool names.
const (
	toolGetConnectorStatus = "get_connector_status"
	toolPauseConnector     = "pause_connector"
	toolResumeConnector    = "resume_connector"
	toolRestartConnector   = "restart_connector"
	toolRestartTask        = "restart_task"
)

// Connector and task states, as Connect reports them.
const (
	stateRunning = "RUNNING"
	statePaused  = "PAUSED"
	stateStopped = "STOPPED"
	stateFailed  = "FAILED"
)

const maxTaskID = 10000

var (
	// Connect accepts almost any connector name; control characters are refused by the SDK and the name is escaped into the URL path.
	connectorParam = pluginsdk.ToolParam{
		Name: "connector", Description: "Name of the Kafka Connect connector, as its Pipeline asset is named", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 249, Pattern: `\S(?:.*\S)?`,
	}
	taskParam = pluginsdk.ToolParam{
		Name: "task", Description: "Id of the task within the connector, as its Task asset's task_id shows", Type: pluginsdk.ParamInt,
		Required: true, Min: 0, Max: maxTaskID,
	}
)

// ToolSpecs is the plugin's tool manifest. The read returns a connector's state and its tasks' states. Each write changes only the runtime state of one connector or task through one fixed Connect call: none creates, edits or deletes a connector, and none reads or returns a connector's config.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolGetConnectorStatus, Version: 1,
			Title:         "Read a connector's status",
			Description:   "Returns a Kafka Connect connector's type and state, the worker running it, and each task's id, state and worker. It never returns the connector's config or failure traces.",
			Targets:       []pluginsdk.TargetKind{kindConnector},
			Params:        []pluginsdk.ToolParam{connectorParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolPauseConnector, Version: 1,
			Title:         "Pause a connector",
			Description:   "Pauses a Kafka Connect connector and its tasks, so it stops moving records and keeps its place. Refused when the connector is already paused or stopped. Undone by resuming it.",
			Targets:       []pluginsdk.TargetKind{kindConnector},
			Params:        []pluginsdk.ToolParam{connectorParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolResumeConnector,
		},
		{
			Name: toolResumeConnector, Version: 1,
			Title:         "Resume a connector",
			Description:   "Resumes a paused Kafka Connect connector and its tasks, which carry on from where they stopped. Refused unless the connector is paused. Undone by pausing it.",
			Targets:       []pluginsdk.TargetKind{kindConnector},
			Params:        []pluginsdk.ToolParam{connectorParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPauseConnector,
		},
		{
			Name: toolRestartConnector, Version: 1,
			Title:       "Restart a connector",
			Description: "Restarts a Kafka Connect connector instance and, when asked, its tasks or only the ones that failed. Restarted tasks carry on from their committed offsets. Refused while the connector is paused or stopped, and when only failed instances are asked for and none has failed.",
			Targets:     []pluginsdk.TargetKind{kindConnector},
			Params: []pluginsdk.ToolParam{
				connectorParam,
				{Name: "include_tasks", Description: "Also restart the connector's tasks. Defaults to false, which restarts the connector instance alone", Type: pluginsdk.ParamBool},
				{Name: "only_failed", Description: "Only restart the connector instance and tasks that have failed. Defaults to false", Type: pluginsdk.ParamBool},
			},
			// A restart disturbs the connector, which returns to running from its committed offsets by itself.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolRestartTask, Version: 1,
			Title:         "Restart a task",
			Description:   "Restarts one task of a Kafka Connect connector, which carries on from its committed offsets. Refused while the task is paused.",
			Targets:       []pluginsdk.TargetKind{kindTask},
			Params:        []pluginsdk.ToolParam{connectorParam, taskParam},
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// errRefused is a tool that cannot run against the connector as it is, such as resuming one that is not paused.
var errRefused = errors.New("refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// errStale is returned when the connector has moved on since its tool was planned.
var errStale = errors.New("the connector has changed since the tool was planned; plan it again")

// toolEnv is what a tool call needs: a client for the configured worker, the config for naming, and the allow-list.
type toolEnv struct {
	c        *client
	config   *Config
	writable []string
}

func newToolEnv(rawConfig pluginsdk.RawConfig) (*toolEnv, error) {
	s := &Source{}
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	cfg := s.config
	return &toolEnv{c: newClient(cfg.Host, cfg.Username, cfg.Password, cfg.VerifySSL), config: cfg, writable: cfg.Tools.Connectors}, nil
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	env, err := newToolEnv(rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := env.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs the read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	env, err := newToolEnv(rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := env.execute(ctx, req)
	return result, wireError(err)
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var ae *apiError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusConflict:
		// Connect answers 409 while the workers rebalance; the same call works once they settle.
		return status.Error(codes.Unavailable, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusBadRequest:
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

func (e *toolEnv) connectorTarget(name string) string {
	return e.config.AssetMRN("Pipeline", provider, name)
}

func (e *toolEnv) taskTarget(name string, id int) string {
	return e.config.AssetMRN("Task", provider, name, fmt.Sprintf("task-%d", id))
}

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on.
func precondition(state any) string {
	sum := sha256.Sum256(raw(state))
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

// taskStates maps each task's id to its state, the only part of a task the tools depend on.
func taskStates(s *connectorStatus) map[string]string {
	out := make(map[string]string, len(s.Tasks))
	for _, t := range s.Tasks {
		out[strconv.Itoa(t.ID)] = t.State
	}
	return out
}

func label(name string) string { return "Kafka Connect connector " + name }

// writableStatus reads a connector's status for a write, after checking the allow-list.
func (e *toolEnv) writableStatus(ctx context.Context, name string) (*connectorStatus, error) {
	if !writable(e.writable, name) {
		return nil, errNotAllowed(name)
	}
	s, err := e.c.connectorStatus(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading the status of %s: %w", label(name), err)
	}
	return s, nil
}

func (e *toolEnv) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolPauseConnector, toolResumeConnector:
		return e.planPause(ctx, req)
	case toolRestartConnector:
		return e.planRestartConnector(ctx, req)
	case toolRestartTask:
		return e.planRestartTask(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *toolEnv) planPause(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("connector")
	s, err := e.writableStatus(ctx, name)
	if err != nil {
		return nil, err
	}
	pause := req.Tool == toolPauseConnector
	state := s.Connector.State
	switch {
	case pause && state == statePaused:
		return nil, refuse("%s is already paused", label(name))
	case pause && state == stateStopped:
		return nil, refuse("%s is stopped", label(name))
	case !pause && state != statePaused:
		return nil, refuse("%s is %s, not paused", label(name), strings.ToLower(state))
	}
	want, undo := statePaused, toolResumeConnector
	summary := "Pause " + label(name) + " and its tasks"
	if !pause {
		want, undo = stateRunning, toolPauseConnector
		summary = "Resume " + label(name) + " and its tasks"
	}
	target := e.connectorTarget(name)
	before, after := raw(map[string]any{"state": state}), raw(map[string]any{"state": want})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindConnector,
			Summary: summary, Before: before, After: after,
			Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", state, want),
			Precondition: precondition(map[string]any{"state": state}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			call := e.c.resumeConnector
			if pause {
				call = e.c.pauseConnector
			}
			if err := call(ctx, name); err != nil {
				return nil, fmt.Errorf("changing %s: %w", label(name), err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindConnector,
				Summary: summary, Before: before, After: after,
				Undo: &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"connector": name}},
			}, nil
		},
	}, nil
}

func (e *toolEnv) planRestartConnector(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("connector")
	includeTasks, onlyFailed := req.BoolParam("include_tasks"), req.BoolParam("only_failed")
	s, err := e.writableStatus(ctx, name)
	if err != nil {
		return nil, err
	}
	state := s.Connector.State
	if state == statePaused || state == stateStopped {
		return nil, refuse("%s is %s; resume it first", label(name), strings.ToLower(state))
	}

	// What Connect will restart, by the rules of KIP-745.
	restarting := map[string]any{}
	if !onlyFailed || state == stateFailed {
		restarting["connector"] = state
	}
	var tasks []string
	if includeTasks {
		states := map[string]any{}
		for _, t := range s.Tasks {
			if !onlyFailed || t.State == stateFailed {
				states[strconv.Itoa(t.ID)] = t.State
				tasks = append(tasks, strconv.Itoa(t.ID))
			}
		}
		if len(states) > 0 {
			restarting["tasks"] = states
		}
	}
	if len(restarting) == 0 {
		if includeTasks {
			return nil, refuse("neither %s nor any of its tasks has failed", label(name))
		}
		return nil, refuse("%s has not failed", label(name))
	}

	what := "the connector instance"
	if _, ok := restarting["connector"]; !ok {
		what = ""
	}
	if len(tasks) > 0 {
		sort.Slice(tasks, func(i, j int) bool { a, _ := strconv.Atoi(tasks[i]); b, _ := strconv.Atoi(tasks[j]); return a < b })
		taskText := "task " + tasks[0]
		if len(tasks) > 1 {
			taskText = "tasks " + strings.Join(tasks, ", ")
		}
		if what != "" {
			what += " and " + taskText
		} else {
			what = taskText
		}
	}
	summary := fmt.Sprintf("Restart %s of %s", what, label(name))
	target := e.connectorTarget(name)
	before := raw(restarting)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindConnector,
			Summary: summary, Before: before,
			Precondition: precondition(map[string]any{"state": state, "tasks": taskStates(s), "include_tasks": includeTasks, "only_failed": onlyFailed}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			after, honoured, err := e.c.restartConnector(ctx, name, includeTasks, onlyFailed)
			if err != nil {
				return nil, fmt.Errorf("restarting %s: %w", label(name), err)
			}
			result := &pluginsdk.ToolResult{Target: target, TargetKind: kindConnector, Summary: summary, Before: before}
			if after != nil {
				result.After = raw(map[string]any{"connector": after.Connector.State, "tasks": taskStates(after)})
			}
			if !honoured {
				result.Warnings = append(result.Warnings, "the worker predates Kafka 3.0, so it restarted the connector instance alone and no task")
			}
			return result, nil
		},
	}, nil
}

func (e *toolEnv) planRestartTask(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("connector")
	id64, _ := req.IntParam("task")
	id := int(id64)
	s, err := e.writableStatus(ctx, name)
	if err != nil {
		return nil, err
	}
	var task *taskStatus
	for i := range s.Tasks {
		if s.Tasks[i].ID == id {
			task = &s.Tasks[i]
		}
	}
	if task == nil {
		return nil, status.Errorf(codes.NotFound, "%s has no task %d", label(name), id)
	}
	if task.State == statePaused {
		return nil, refuse("task %d of %s is paused; resume the connector first", id, label(name))
	}
	summary := fmt.Sprintf("Restart task %d of %s", id, label(name))
	target := e.taskTarget(name, id)
	before := raw(map[string]any{"state": task.State})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindTask,
			Summary: summary, Before: before,
			Precondition: precondition(map[string]any{"task": id, "state": task.State, "worker_id": task.WorkerID}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.restartTask(ctx, name, id); err != nil {
				return nil, fmt.Errorf("restarting task %d of %s: %w", id, label(name), err)
			}
			return &pluginsdk.ToolResult{Target: target, TargetKind: kindTask, Summary: summary, Before: before}, nil
		},
	}, nil
}

func (e *toolEnv) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolGetConnectorStatus {
		return e.readStatus(ctx, req.StringParam("connector"))
	}

	// A write: plan again against the connector as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Connect has nowhere to record who asked for a change, so the runner's log carries the task run and the actor.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Kafka Connect tool")
	return p.apply(ctx)
}

func (e *toolEnv) readStatus(ctx context.Context, name string) (*pluginsdk.ToolResult, error) {
	s, err := e.c.connectorStatus(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading the status of %s: %w", label(name), err)
	}
	tasks := make([]map[string]any, 0, len(s.Tasks))
	for _, t := range s.Tasks {
		tasks = append(tasks, map[string]any{"id": t.ID, "state": t.State, "worker_id": t.WorkerID})
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i]["id"].(int) < tasks[j]["id"].(int) })
	// Names and states only: the config can hold credentials and a trace can quote it.
	out := raw(map[string]any{
		"connector": name,
		"type":      strings.ToLower(s.Type),
		"state":     s.Connector.State,
		"worker_id": s.Connector.WorkerID,
		"tasks":     tasks,
	})
	return &pluginsdk.ToolResult{
		Target: e.connectorTarget(name), TargetKind: kindConnector,
		Summary: fmt.Sprintf("%s is %s with %d tasks", label(name), s.Connector.State, len(tasks)),
		Output:  out,
		// Connector names and worker ids are set by whoever runs Connect.
		Untrusted: true,
	}, nil
}
