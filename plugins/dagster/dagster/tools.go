package dagster

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the write tools may change, on top of what the Dagster account may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Jobs []string `json:"jobs,omitempty" label:"Jobs" description:"Job names the write tools may act on, or glob patterns such as orders_*. A job's entry also covers its runs and the schedules and sensors that launch it. Empty allows none"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.Jobs {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("tools.jobs: an entry is empty")
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.jobs: %q is not a job name or glob pattern: %w", e, err)
		}
	}
	return nil
}

// writable reports whether tools.jobs lets the write tools act on a job.
func writable(allowed []string, job string) bool {
	for _, e := range allowed {
		if ok, _ := path.Match(e, job); ok {
			return true
		}
	}
	return false
}

func errNotAllowed(job string) error {
	return status.Errorf(codes.PermissionDenied, "tools.jobs does not let tools change Dagster job %s, its runs, schedules or sensors", job)
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindJob      pluginsdk.TargetKind = "dagster/job"
	kindRun      pluginsdk.TargetKind = "dagster/run"
	kindSchedule pluginsdk.TargetKind = "dagster/schedule"
	kindSensor   pluginsdk.TargetKind = "dagster/sensor"
	kindAsset    pluginsdk.TargetKind = "dagster/asset"
)

// Tool names.
const (
	toolListRuns                 = "list_runs"
	toolGetRunLogs               = "get_run_logs"
	toolGetAssetMaterializations = "get_asset_materializations"
	toolLaunchRun                = "launch_run"
	toolReexecuteFailed          = "reexecute_failed"
	toolTerminateRun             = "terminate_run"
	toolStartSchedule            = "start_schedule"
	toolStopSchedule             = "stop_schedule"
	toolStartSensor              = "start_sensor"
	toolStopSensor               = "stop_sensor"
)

const (
	defaultRunLimit             = 10
	maxRunLimit                 = 50
	defaultLogEvents            = 200
	maxLogEvents                = 1000
	logPageSize                 = 1000
	maxLogPages                 = 20
	maxLogLine                  = 1000
	defaultMaterializationLimit = 10
	maxMaterializationLimit     = 50
	maxConfigKeys               = 100
	maxTagValue                 = 200
	// maxLogOutput keeps a log read well under the SDK's read output cap.
	maxLogOutput = 200 << 10
	// maxRunConfigLength bounds the run config a run is launched with.
	maxRunConfigLength = 16 << 10
	maxTagLength       = 250
)

var runStatuses = []string{"QUEUED", "NOT_STARTED", "STARTING", "STARTED", "SUCCESS", "FAILURE", "CANCELING", "CANCELED"}

var (
	// Dagster names jobs, schedules and sensors with letters, digits and underscores only.
	jobParam = pluginsdk.ToolParam{
		Name: "job", Description: "Name of the Dagster job, as the job's Pipeline asset in Marmot names it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: `[A-Za-z0-9_]+`,
	}
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "ID of the Dagster run, a UUID such as 3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b, as list_runs returns it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 36, Pattern: `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`,
	}
	codeLocationParam = pluginsdk.ToolParam{
		Name: "code_location", Description: "Code location the object is defined in. Needed only when more than one code location defines an object of that name", Type: pluginsdk.ParamString,
		MaxLength: 250, Pattern: `[A-Za-z0-9_][A-Za-z0-9_.-]*`,
	}
	scheduleParam = pluginsdk.ToolParam{
		Name: "schedule", Description: "Name of the Dagster schedule, as the schedules metadata of its job's Pipeline asset lists it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: `[A-Za-z0-9_]+`,
	}
	sensorParam = pluginsdk.ToolParam{
		Name: "sensor", Description: "Name of the Dagster sensor, as the sensors metadata of its job's Pipeline asset lists it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 250, Pattern: `[A-Za-z0-9_]+`,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return runs, a run's event log and an asset's materializations. Each write acts on one job, run, schedule or sensor through one fixed Dagster mutation: none edits or deletes a definition or a run.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolListRuns, Version: 1,
			Title:       "List a job's recent runs",
			Description: "Returns a Dagster job's most recent runs, newest first, with each run's status, times, tags, failed steps and the paths of the run config keys it was launched with but not their values.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				jobParam,
				{Name: "status", Description: "Only return runs with this status", Type: pluginsdk.ParamEnum, Enum: runStatuses},
				{Name: "limit", Description: "How many runs to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxRunLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolGetRunLogs, Version: 1,
			Title:       "Read a run's event log",
			Description: "Returns the last events of one Dagster run's event log, with each event's type, time, level, step and message, and the error of a failed step with the exception that caused it, each cut to 1,000 characters. Messages are written by the run's code and are returned as data.",
			Targets:     []pluginsdk.TargetKind{kindRun},
			Params: []pluginsdk.ToolParam{
				runIDParam,
				{Name: "events", Description: "How many events from the end of the log to return. Defaults to 200", Type: pluginsdk.ParamInt, Min: 1, Max: maxLogEvents},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolGetAssetMaterializations, Version: 1,
			Title:       "List an asset's recent materializations",
			Description: "Returns the most recent materializations of one Dagster software-defined asset, newest first, with the run, step, partition and time of each and the labels of the metadata it recorded but not their values.",
			Targets:     []pluginsdk.TargetKind{kindAsset},
			Params: []pluginsdk.ToolParam{
				{Name: "asset_key", Description: "Asset key with its parts joined by /, such as analytics/orders_clean, as the asset_key metadata of its Dataset asset shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 500, Pattern: `[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*`},
				{Name: "limit", Description: "How many materializations to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxMaterializationLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolLaunchRun, Version: 1,
			Title:       "Launch a job run",
			Description: "Launches a new run of a Dagster job with a run config that Dagster has checked against the job's config schema while planning. Refused if the config does not match the schema, and refused if another run of the job started after the plan.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				jobParam,
				codeLocationParam,
				{Name: "run_config", Description: "The run's config as a JSON object, such as {\"ops\": {\"load\": {\"config\": {\"limit\": 10}}}}. Leave it out to launch with the job's defaults", Type: pluginsdk.ParamString, MaxLength: maxRunConfigLength},
			},
			// The run does whatever the job does, which nothing can take back.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolReexecuteFailed, Version: 1,
			Title:       "Re-execute a failed run",
			Description: "Launches a new run of a failed Dagster run's job, with the same config, that runs the steps that failed or never ran and reuses the outputs of the steps that succeeded. The plan lists the failed steps. Refused if another run of the job started after the plan.",
			Targets:     []pluginsdk.TargetKind{kindRun},
			Params:      []pluginsdk.ToolParam{runIDParam},
			// The re-run steps do their work again.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolTerminateRun, Version: 1,
			Title:       "Terminate a run",
			Description: "Asks Dagster to stop a queued or running Dagster run. A queued run is cancelled before it starts; a running one is interrupted, and steps it already finished keep their effects.",
			Targets:     []pluginsdk.TargetKind{kindRun},
			Params:      []pluginsdk.ToolParam{runIDParam},
			// A cancelled run cannot be resumed, only launched again.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolStartSchedule, Version: 1,
			Title:         "Start a schedule",
			Description:   "Starts a stopped Dagster schedule so the daemon launches its job on the schedule's cron. Undone by stopping it.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{scheduleParam, codeLocationParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStopSchedule,
		},
		{
			Name: toolStopSchedule, Version: 1,
			Title:         "Stop a schedule",
			Description:   "Stops a running Dagster schedule so it launches no new runs. Runs already going carry on. Undone by starting it.",
			Targets:       []pluginsdk.TargetKind{kindSchedule},
			Params:        []pluginsdk.ToolParam{scheduleParam, codeLocationParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStartSchedule,
		},
		{
			Name: toolStartSensor, Version: 1,
			Title:         "Start a sensor",
			Description:   "Starts a stopped Dagster sensor so the daemon evaluates it and launches the runs it requests. Allowed only for a sensor whose target jobs are all in tools.jobs. Undone by stopping it.",
			Targets:       []pluginsdk.TargetKind{kindSensor},
			Params:        []pluginsdk.ToolParam{sensorParam, codeLocationParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStopSensor,
		},
		{
			Name: toolStopSensor, Version: 1,
			Title:         "Stop a sensor",
			Description:   "Stops a running Dagster sensor so it launches no new runs. Runs already going carry on. Allowed only for a sensor whose target jobs are all in tools.jobs. Undone by starting it.",
			Targets:       []pluginsdk.TargetKind{kindSensor},
			Params:        []pluginsdk.ToolParam{sensorParam, codeLocationParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStartSensor,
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

// errRefused is a tool that cannot run against the object as it is, such as starting a schedule that is already running.
var errRefused = errors.New("refused")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// errStale is returned when the object has moved on since its tool was planned.
var errStale = errors.New("the object has changed since the tool was planned; plan it again")

// toolEnv is what a tool call needs: a client for the configured Dagster, the config for naming and code locations, and the allow-list.
type toolEnv struct {
	c        *Client
	config   *Config
	writable []string
}

func newToolEnv(rawConfig pluginsdk.RawConfig) (*toolEnv, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &toolEnv{c: clientFor(config), config: config, writable: config.Tools.Jobs}, nil
}

func clientFor(config *Config) *Client {
	return NewClient(ClientConfig{Host: config.Host, Token: config.Token, VerifySSL: config.VerifySSL})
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

// ExecuteTool runs a read, or a write against the state its plan saw.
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
	var ge *gqlError
	var he *httpError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ge) && ge.notFound():
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ge) && ge.Typename == "UnauthorizedError":
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ge) && ge.Typename == "RunConflict":
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ge) && ge.Typename == "RunConfigValidationInvalid":
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.As(err, &he) && he.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &he) && (he.Status == http.StatusForbidden || he.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

func (e *toolEnv) jobTarget(name string) string {
	return e.config.AssetMRN("Pipeline", provider, name)
}

func runTarget(job, runID string) string { return "run/" + job + "/" + runID }

func instigatorTarget(kind, location, name string) string { return kind + "/" + location + "/" + name }

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}

// locationAllowed reports whether code_locations lets the tools reach a code location. An empty list allows every one, as it does for discovery.
func (e *toolEnv) locationAllowed(location string) bool {
	return len(e.config.CodeLocations) == 0 || slices.Contains(e.config.CodeLocations, location)
}

// repositories lists the repositories the tools may reach, narrowed to one code location when the caller names it.
func (e *toolEnv) repositories(ctx context.Context, location string) ([]Repository, error) {
	repos, err := e.c.ListRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Dagster repositories: %w", err)
	}
	var out []Repository
	for _, r := range repos {
		if !e.locationAllowed(r.Location.Name) || (location != "" && r.Location.Name != location) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// findJob resolves a job name to the one repository that defines it, and returns the job's Pipeline asset name.
func (e *toolEnv) findJob(ctx context.Context, job, location string) (Repository, string, error) {
	all, err := e.repositories(ctx, "")
	if err != nil {
		return Repository{}, "", err
	}
	var found []Repository
	for _, r := range all {
		if location != "" && r.Location.Name != location {
			continue
		}
		for _, j := range r.Jobs {
			if j.Name == job {
				found = append(found, r)
			}
		}
	}
	switch len(found) {
	case 0:
		return Repository{}, "", status.Errorf(codes.NotFound, "no code location the plugin reads defines Dagster job %s", job)
	case 1:
		name := pipelineNames(all)[jobKey(found[0], job)]
		if name == "" {
			name = job
		}
		return found[0], name, nil
	}
	return Repository{}, "", refuse("more than one code location defines Dagster job %s (%s); name one in code_location", job, locationNames(found))
}

func locationNames(repos []Repository) string {
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.Location.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// checkRun refuses a run from a code location the plugin does not read, or of a job tools.jobs leaves out.
func (e *toolEnv) checkRun(r *runInfo) error {
	if r.RepositoryOrigin != nil && !e.locationAllowed(r.RepositoryOrigin.RepositoryLocationName) {
		return status.Errorf(codes.PermissionDenied, "run %s comes from code location %s, which code_locations leaves out", r.RunID, r.RepositoryOrigin.RepositoryLocationName)
	}
	if !writable(e.writable, r.JobName) {
		return errNotAllowed(r.JobName)
	}
	return nil
}

// runTags marks a run with the task run and the actor that launched it, so it can be traced back from Dagster.
func runTags(req pluginsdk.ToolRequest) []Tag {
	tags := []Tag{{Key: "marmot/origin", Value: clip(req.Origin, maxTagLength)}}
	if req.Identity != "" {
		tags = append(tags, Tag{Key: "marmot/identity", Value: clip(req.Identity, maxTagLength)})
	}
	return tags
}

func (e *toolEnv) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolLaunchRun:
		return e.planLaunch(ctx, req)
	case toolReexecuteFailed:
		return e.planReexecute(ctx, req)
	case toolTerminateRun:
		return e.planTerminate(ctx, req)
	case toolStartSchedule, toolStopSchedule, toolStartSensor, toolStopSensor:
		return e.planInstigator(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *toolEnv) planLaunch(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	job := req.StringParam("job")
	if !writable(e.writable, job) {
		return nil, errNotAllowed(job)
	}
	runConfig, err := parseRunConfig(req.StringParam("run_config"))
	if err != nil {
		return nil, err
	}
	repo, name, err := e.findJob(ctx, job, req.StringParam("code_location"))
	if err != nil {
		return nil, err
	}
	label := fmt.Sprintf("Dagster job %s in code location %s", job, repo.Location.Name)
	sel := PipelineSelector{PipelineName: job, RepositoryName: repo.Name, RepositoryLocationName: repo.Location.Name}
	// Dagster's own check of the config against the job's schema, so the plan is the server's answer.
	problems, err := e.c.configErrors(ctx, sel, runConfig)
	if err != nil {
		return nil, fmt.Errorf("checking the run config of %s: %w", label, err)
	}
	if len(problems) > 0 {
		if len(problems) > 3 {
			problems = append(problems[:3], fmt.Sprintf("and %d more", len(problems)-3))
		}
		return nil, refuse("the run config does not match the config schema of %s: %s", label, strings.Join(problems, "; "))
	}
	latest, err := e.c.latestRunID(ctx, job)
	if err != nil {
		return nil, fmt.Errorf("reading the runs of %s: %w", label, err)
	}
	tags := runTags(req)
	target := e.jobTarget(name)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindJob,
			Summary:      "Launch a run of " + label,
			After:        raw(map[string]any{"run_config": runConfig}),
			Precondition: precondition(map[string]any{"location": repo.Location.Name, "latest_run_id": latest, "run_config": runConfig}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			r, err := e.c.launchRun(ctx, sel, runConfig, tags)
			if err != nil {
				return nil, fmt.Errorf("launching %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindJob,
				Summary: fmt.Sprintf("Launched run %s of %s", r.RunID, label),
				After:   raw(map[string]any{"run_id": r.RunID, "status": r.Status}),
			}, nil
		},
	}, nil
}

// parseRunConfig reads a run config: one JSON object, whose shape Dagster then checks against the job's schema.
func parseRunConfig(text string) (map[string]any, error) {
	runConfig := map[string]any{}
	if strings.TrimSpace(text) == "" {
		return runConfig, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&runConfig); err != nil || runConfig == nil {
		return nil, refuse("run_config must be a JSON object")
	}
	if dec.More() {
		return nil, refuse("run_config must be one JSON object")
	}
	return runConfig, nil
}

func failedSteps(r *runInfo) []string {
	var steps []string
	for _, s := range r.StepStats {
		if s.Status == "FAILURE" {
			steps = append(steps, s.StepKey)
		}
	}
	sort.Strings(steps)
	return steps
}

func (e *toolEnv) planReexecute(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	runID := req.StringParam("run_id")
	r, err := e.c.getRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("reading Dagster run %s: %w", runID, err)
	}
	if err := e.checkRun(r); err != nil {
		return nil, err
	}
	label := fmt.Sprintf("run %s of Dagster job %s", runID, r.JobName)
	if r.Status != "FAILURE" {
		return nil, refuse("%s is %s, and only a failed run is re-executed from failure", label, r.Status)
	}
	steps := failedSteps(r)
	latest, err := e.c.latestRunID(ctx, r.JobName)
	if err != nil {
		return nil, fmt.Errorf("reading the runs of Dagster job %s: %w", r.JobName, err)
	}
	summary := "Re-execute " + label + " from failure"
	if len(steps) > 0 {
		summary += fmt.Sprintf(": failed steps %s and the steps after them", strings.Join(steps, ", "))
	}
	tags := runTags(req)
	target := runTarget(r.JobName, runID)
	before := raw(map[string]any{"status": r.Status, "failed_steps": steps})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindRun,
			Summary: summary, Before: before,
			Precondition: precondition(map[string]any{"status": r.Status, "failed_steps": steps, "latest_run_id": latest}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			n, err := e.c.reexecuteFromFailure(ctx, runID, tags)
			if err != nil {
				return nil, fmt.Errorf("re-executing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindRun,
				Summary: fmt.Sprintf("Launched run %s re-executing %s from failure", n.RunID, label),
				Before:  before,
				After:   raw(map[string]any{"run_id": n.RunID, "status": n.Status}),
			}, nil
		},
	}, nil
}

func (e *toolEnv) planTerminate(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	runID := req.StringParam("run_id")
	r, err := e.c.getRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("reading Dagster run %s: %w", runID, err)
	}
	if err := e.checkRun(r); err != nil {
		return nil, err
	}
	label := fmt.Sprintf("run %s of Dagster job %s", runID, r.JobName)
	// Dagster's own answer to whether the run can still be stopped.
	if !r.CanTerminate {
		return nil, refuse("%s is %s and cannot be terminated", label, r.Status)
	}
	target := runTarget(r.JobName, runID)
	before := raw(map[string]any{"status": r.Status})
	summary := "Terminate " + label + ", which is " + r.Status
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindRun,
			Summary: summary, Before: before,
			After:        raw(map[string]any{"status": "CANCELED"}),
			Precondition: precondition(map[string]any{"status": r.Status}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.terminateRun(ctx, runID); err != nil {
				return nil, fmt.Errorf("terminating %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindRun,
				Summary: "Asked Dagster to terminate " + label,
				Before:  before,
			}, nil
		},
	}, nil
}

// instigatorTool describes one of the schedule and sensor tools.
type instigatorTool struct {
	noun    string
	kind    pluginsdk.TargetKind
	param   string
	start   bool
	inverse string
}

var instigatorTools = map[string]instigatorTool{
	toolStartSchedule: {noun: "schedule", kind: kindSchedule, param: "schedule", start: true, inverse: toolStopSchedule},
	toolStopSchedule:  {noun: "schedule", kind: kindSchedule, param: "schedule", inverse: toolStartSchedule},
	toolStartSensor:   {noun: "sensor", kind: kindSensor, param: "sensor", start: true, inverse: toolStopSensor},
	toolStopSensor:    {noun: "sensor", kind: kindSensor, param: "sensor", inverse: toolStartSensor},
}

// findInstigator resolves a schedule or sensor name to the one repository that defines it.
func (e *toolEnv) findInstigator(ctx context.Context, t instigatorTool, name, location string) (Repository, *instigator, error) {
	repos, err := e.repositories(ctx, location)
	if err != nil {
		return Repository{}, nil, err
	}
	var foundRepos []Repository
	var found []*instigator
	for _, r := range repos {
		var in *instigator
		if t.noun == "schedule" {
			in, err = e.c.getSchedule(ctx, r.Selector(), name)
		} else {
			in, err = e.c.getSensor(ctx, r.Selector(), name)
		}
		var ge *gqlError
		if errors.As(err, &ge) && ge.notFound() {
			continue
		}
		if err != nil {
			return Repository{}, nil, fmt.Errorf("reading Dagster %s %s in code location %s: %w", t.noun, name, r.Location.Name, err)
		}
		foundRepos = append(foundRepos, r)
		found = append(found, in)
	}
	switch len(found) {
	case 0:
		return Repository{}, nil, status.Errorf(codes.NotFound, "no code location the plugin reads defines Dagster %s %s", t.noun, name)
	case 1:
		return foundRepos[0], found[0], nil
	}
	return Repository{}, nil, refuse("more than one code location defines Dagster %s %s (%s); name one in code_location", t.noun, name, locationNames(foundRepos))
}

func (e *toolEnv) planInstigator(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	t := instigatorTools[req.Tool]
	name, location := req.StringParam(t.param), req.StringParam("code_location")
	repo, in, err := e.findInstigator(ctx, t, name, location)
	if err != nil {
		return nil, err
	}
	label := fmt.Sprintf("Dagster %s %s in code location %s", t.noun, name, repo.Location.Name)
	if len(in.Jobs) == 0 {
		return nil, status.Errorf(codes.PermissionDenied, "%s targets no job, so tools.jobs cannot allow changing it", label)
	}
	for _, job := range in.Jobs {
		if !writable(e.writable, job) {
			return nil, errNotAllowed(job)
		}
	}
	want := "STOPPED"
	if t.start {
		want = "RUNNING"
	}
	if in.Status == want {
		return nil, refuse("%s is already %s", label, strings.ToLower(want))
	}
	verb := "Stop "
	if t.start {
		verb = "Start "
	}
	summary := verb + label
	target := instigatorTarget(t.noun, repo.Location.Name, name)
	before, after := raw(map[string]any{"status": in.Status}), raw(map[string]any{"status": want})
	undoParams := map[string]any{t.param: name, "code_location": repo.Location.Name}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: t.kind,
			Summary: summary, Before: before, After: after,
			Diff:         fmt.Sprintf("- status: %s\n+ status: %s\n", in.Status, want),
			Precondition: precondition(map[string]any{"status": in.Status, "jobs": in.Jobs}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var err error
			if t.noun == "schedule" {
				err = e.c.setScheduleRunning(ctx, repo.Selector(), in, t.start)
			} else {
				err = e.c.setSensorRunning(ctx, repo.Selector(), in, t.start)
			}
			if err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: t.kind,
				Summary: summary, Before: before, After: after,
				Undo: &pluginsdk.ToolRequest{Tool: t.inverse, Params: undoParams},
			}, nil
		},
	}, nil
}

func (e *toolEnv) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolListRuns:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultRunLimit
		}
		return e.readRuns(ctx, req.StringParam("job"), req.StringParam("status"), int(limit))
	case toolGetRunLogs:
		want, ok := req.IntParam("events")
		if !ok {
			want = defaultLogEvents
		}
		return e.readLogs(ctx, req.StringParam("run_id"), int(want))
	case toolGetAssetMaterializations:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultMaterializationLimit
		}
		return e.readMaterializations(ctx, req.StringParam("asset_key"), int(limit))
	}

	// A write: plan again against the object as it is now, and refuse if that is not the state the caller approved.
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
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Dagster tool")
	return p.apply(ctx)
}

func (e *toolEnv) readRuns(ctx context.Context, job, runStatus string, limit int) (*pluginsdk.ToolResult, error) {
	f := runFilter{Job: job}
	if runStatus != "" {
		f.Statuses = []string{runStatus}
	}
	runs, err := e.c.listRuns(ctx, f, limit)
	if err != nil {
		return nil, fmt.Errorf("listing the runs of Dagster job %s: %w", job, err)
	}
	list := []map[string]any{}
	for i := range runs {
		r := &runs[i]
		// A server that ignores a filter is filtered here too, and runs from code locations the plugin does not read are left out.
		if r.JobName != job || (runStatus != "" && r.Status != runStatus) {
			continue
		}
		if r.RepositoryOrigin != nil && !e.locationAllowed(r.RepositoryOrigin.RepositoryLocationName) {
			continue
		}
		list = append(list, runSummaryItem(r))
		if len(list) == limit {
			break
		}
	}
	out, err := jsonOutput(map[string]any{"job": job, "runs": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: e.jobTarget(job), TargetKind: kindJob,
		Summary: fmt.Sprintf("Last %d runs of Dagster job %s", len(list), job),
		Output:  out,
		// Tags are written by Dagster users and their code.
		Untrusted: true,
	}, nil
}

func runSummaryItem(r *runInfo) map[string]any {
	item := map[string]any{
		"run_id": r.RunID, "status": r.Status,
		"created_at": epochSeconds(&r.CreationTime),
		// Run config values can hold anything a user typed, so only the paths of their keys are returned.
		"run_config_keys": configKeys(r.RunConfig),
	}
	for k, v := range map[string]*float64{"start_time": r.StartTime, "end_time": r.EndTime, "updated_at": r.UpdateTime} {
		if s := epochSeconds(v); s != "" {
			item[k] = s
		}
	}
	if r.ParentRunID != nil {
		item["parent_run_id"] = *r.ParentRunID
	}
	if r.RepositoryOrigin != nil {
		item["code_location"] = r.RepositoryOrigin.RepositoryLocationName
	}
	if steps := failedSteps(r); len(steps) > 0 {
		item["failed_steps"] = steps
	}
	tags := map[string]string{}
	for _, t := range r.Tags {
		tags[t.Key] = clip(t.Value, maxTagValue)
	}
	item["tags"] = tags
	return item
}

// configKeys lists the dotted paths of a run config's leaves, such as ops.load.config.limit, without their values.
func configKeys(data json.RawMessage) []string {
	keys := []string{}
	var cfg map[string]any
	if len(data) == 0 || json.Unmarshal(data, &cfg) != nil {
		return keys
	}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok || len(m) == 0 {
			if prefix != "" {
				keys = append(keys, prefix)
			}
			return
		}
		for k, child := range m {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			walk(p, child)
		}
	}
	walk("", cfg)
	sort.Strings(keys)
	if len(keys) > maxConfigKeys {
		keys = keys[:maxConfigKeys]
	}
	return keys
}

func epochSeconds(v *float64) string {
	t, ok := secondsToTime(v)
	if !ok {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func epochMillis(v string) string {
	t, ok := millisToTime(v)
	if !ok {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (e *toolEnv) readLogs(ctx context.Context, runID string, want int) (*pluginsdk.ToolResult, error) {
	r, err := e.c.getRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("reading Dagster run %s: %w", runID, err)
	}
	if r.RepositoryOrigin != nil && !e.locationAllowed(r.RepositoryOrigin.RepositoryLocationName) {
		return nil, status.Errorf(codes.PermissionDenied, "run %s comes from code location %s, which code_locations leaves out", runID, r.RepositoryOrigin.RepositoryLocationName)
	}
	label := fmt.Sprintf("run %s of Dagster job %s", runID, r.JobName)
	// Dagster pages the log from its start, so the tail is what is left after paging through it.
	var tail []runEvent
	cursor, more, total := "", true, 0
	for page := 0; more && page < maxLogPages; page++ {
		var events []runEvent
		events, cursor, more, err = e.c.runLogPage(ctx, runID, cursor, logPageSize)
		if err != nil {
			return nil, fmt.Errorf("reading the event log of %s: %w", label, err)
		}
		total += len(events)
		tail = append(tail, events...)
		if len(tail) > want {
			tail = tail[len(tail)-want:]
		}
		if len(events) == 0 {
			break
		}
	}
	kept, cut := eventLines(tail)
	out, err := jsonOutput(map[string]any{
		"run_id": runID, "job": r.JobName, "status": r.Status, "events": kept,
		"truncated": cut || total > len(kept),
		// The log was longer than the plugin reads, so these are not its last events.
		"complete": !more,
	})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: runTarget(r.JobName, runID), TargetKind: kindRun,
		Summary:   fmt.Sprintf("Last %d events of %s", len(kept), label),
		Output:    out,
		Untrusted: true,
	}, nil
}

// eventLines turns events into output items, newest kept first within maxLogOutput bytes, and says whether any were left out.
func eventLines(events []runEvent) ([]map[string]any, bool) {
	size := 0
	cut := false
	var kept []map[string]any
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		item := map[string]any{"type": ev.Typename, "time": epochMillis(ev.Timestamp), "level": ev.Level, "message": clip(ev.Message, maxLogLine)}
		if ev.StepKey != nil {
			item["step_key"] = *ev.StepKey
		}
		if ev.Error != nil {
			item["error"] = clip(ev.Error.Message, maxLogLine)
			if ev.Error.ClassName != nil {
				item["error_class"] = *ev.Error.ClassName
			}
			if c := ev.Error.Cause; c != nil {
				item["error_cause"] = clip(c.Message, maxLogLine)
				if c.ClassName != nil {
					item["error_cause_class"] = *c.ClassName
				}
			}
		}
		encoded := len(raw(item)) + 1
		if size+encoded > maxLogOutput {
			cut = true
			break
		}
		size += encoded
		kept = append(kept, item)
	}
	slices.Reverse(kept)
	if kept == nil {
		kept = []map[string]any{}
	}
	return kept, cut
}

func (e *toolEnv) readMaterializations(ctx context.Context, assetKey string, limit int) (*pluginsdk.ToolResult, error) {
	parts := strings.Split(assetKey, "/")
	mats, known, err := e.c.assetMaterializations(ctx, parts, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the materializations of Dagster asset %s: %w", assetKey, err)
	}
	if !known {
		return nil, status.Errorf(codes.NotFound, "Dagster has no asset %s", assetKey)
	}
	list := []map[string]any{}
	for _, m := range mats {
		labels := []string{}
		for _, entry := range m.MetadataEntries {
			labels = append(labels, entry.Label)
		}
		sort.Strings(labels)
		item := map[string]any{"run_id": m.RunID, "time": epochMillis(m.Timestamp), "metadata_keys": labels}
		if m.Partition != nil {
			item["partition"] = *m.Partition
		}
		if m.StepKey != nil {
			item["step_key"] = *m.StepKey
		}
		list = append(list, item)
		if len(list) == limit {
			break
		}
	}
	out, err := jsonOutput(map[string]any{"asset_key": assetKey, "materializations": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: e.config.AssetMRN("Dataset", provider, parts...), TargetKind: kindAsset,
		Summary: fmt.Sprintf("Last %d materializations of Dagster asset %s", len(list), assetKey),
		Output:  out,
		// Metadata labels and partition keys are written by the asset's code.
		Untrusted: true,
	}, nil
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}

// formatSeconds renders an epoch-seconds time for a fingerprint, exactly as Dagster sent it.
func formatSeconds(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}
