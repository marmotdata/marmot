package jenkins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the Jenkins user may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Jobs []string `json:"jobs,omitempty" label:"Jobs" description:"Full names of the jobs tools may build, abort, enable and disable, such as data/orders-etl. Empty allows none."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for i, j := range c.Jobs {
		j = strings.Trim(strings.TrimSpace(j), "/")
		if err := checkFullName(j); err != nil {
			return fmt.Errorf("tools.jobs: %w", err)
		}
		c.Jobs[i] = j
	}
	return nil
}

func (c ToolsConfig) allows(job string) bool { return slices.Contains(c.Jobs, job) }

// Target kinds, for policy to scope tools by what they touch.
const (
	kindJob   pluginsdk.TargetKind = "jenkins/job"
	kindBuild pluginsdk.TargetKind = "jenkins/build"
)

// Tool names.
const (
	toolGetBuild       = "get_build"
	toolListBuilds     = "list_builds"
	toolConsoleTail    = "get_console_tail"
	toolTriggerBuild   = "trigger_build"
	toolAbortBuild     = "abort_build"
	toolDisableJob     = "disable_job"
	toolEnableJob      = "enable_job"
	maxBuildParams     = 5
	maxParamValue      = 1024
	defaultBuildsLimit = 10
	maxBuildsLimit     = 25
	defaultTailBytes   = 16 << 10
	maxTailBytes       = 64 << 10
	minTailBytes       = 1 << 10
)

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("the job has changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a job the runner's tools config does not allow.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrRefused is returned when the job is not in a state the tool acts on, or a parameter does not fit the job.
	ErrRefused = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

const paramNamePattern = `[A-Za-z_][A-Za-z0-9_.\-]{0,127}`

var paramNameRegexp = regexp.MustCompile(`^` + paramNamePattern + `$`)

var (
	jobParam = pluginsdk.ToolParam{
		Name: "job", Description: "Full name of the job, with its folders, as the job's full_name metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 512,
	}
	buildParam         = pluginsdk.ToolParam{Name: "build", Description: "Build number", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1 << 40}
	optionalBuildParam = pluginsdk.ToolParam{Name: "build", Description: "Build number. Defaults to the last build", Type: pluginsdk.ParamInt, Min: 1, Max: 1 << 40}
)

// buildParamSlots are the name and value pairs trigger_build takes: a tool's parameters are scalars, so a build's parameters come as numbered pairs, each checked against the job's own parameter definitions.
func buildParamSlots() []pluginsdk.ToolParam {
	var out []pluginsdk.ToolParam
	for i := 1; i <= maxBuildParams; i++ {
		out = append(out,
			pluginsdk.ToolParam{Name: fmt.Sprintf("param_%d_name", i), Description: fmt.Sprintf("Name of build parameter %d, as the job's parameters metadata shows", i), Type: pluginsdk.ParamString, MaxLength: 128, Pattern: paramNamePattern},
			pluginsdk.ToolParam{Name: fmt.Sprintf("param_%d_value", i), Description: fmt.Sprintf("Value of build parameter %d: one of its choices, true or false for a boolean, or text for a string", i), Type: pluginsdk.ParamString, MaxLength: maxParamValue},
		)
	}
	return out
}

// ToolSpecs is the plugin's tool manifest. The reads return builds and the end of a console log. Each write acts on one job the runner's tools config names, through one fixed Jenkins call: none edits a job's configuration, replays a build with a new script or deletes anything.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolGetBuild, Version: 1, Title: "Read a build",
			Description:   "Returns one build of a job, or its last build: its result, whether it is still running, its duration, causes and parameters, with secret parameter values left out.",
			Targets:       []pluginsdk.TargetKind{kindBuild},
			Params:        []pluginsdk.ToolParam{jobParam, optionalBuildParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListBuilds, Version: 1, Title: "List a job's recent builds",
			Description: "Returns a job's most recent builds, newest first, with their results, durations and start times.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{jobParam,
				{Name: "limit", Description: "Builds to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxBuildsLimit}},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolConsoleTail, Version: 1, Title: "Read the end of a build's console log",
			Description: "Returns the last bytes of a build's console log. The log is text the build wrote and is returned as untrusted data.",
			Targets:     []pluginsdk.TargetKind{kindBuild},
			Params: []pluginsdk.ToolParam{jobParam, optionalBuildParam,
				{Name: "max_bytes", Description: "Bytes to return from the end of the log, from 1024 to 65536. Defaults to 16384", Type: pluginsdk.ParamInt, Min: minTailBytes, Max: maxTailBytes}},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolTriggerBuild, Version: 1, Title: "Start a build",
			Description: "Queues a build of an allow-listed job. Each parameter given must be one the job declares: a choice takes one of its choices, a boolean true or false, a string or text parameter a single line. Password, credentials and file parameters are refused, and parameters left out take the job's defaults. Refused for a disabled job or one already queued.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params:      append([]pluginsdk.ToolParam{jobParam}, buildParamSlots()...),
			// A build cannot be taken back once it has run its steps, which may deploy or write data.
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolAbortBuild, Version: 1, Title: "Abort a running build",
			Description:   "Aborts a running build of an allow-listed job. Work the build already did stays done, and the build cannot be resumed.",
			Targets:       []pluginsdk.TargetKind{kindBuild},
			Params:        []pluginsdk.ToolParam{jobParam, buildParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolDisableJob, Version: 1, Title: "Disable a job",
			Description:   "Disables an allow-listed job so that no trigger or user can build it until it is enabled. Undone by enabling it.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{jobParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolEnableJob,
		},
		{
			Name: toolEnableJob, Version: 1, Title: "Enable a job",
			Description:   "Enables a disabled allow-listed job so its triggers build it again. Undone by disabling it.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{jobParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDisableJob,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

func isReadTool(name string) bool {
	specs := ToolSpecs()
	i := slices.IndexFunc(specs, func(s pluginsdk.ToolSpec) bool { return s.Name == name })
	return i >= 0 && specs[i].ReadOnly()
}

type toolEngine struct {
	client *client
	tools  ToolsConfig
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig) (*toolEngine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	return &toolEngine{client: newConfiguredClient(ctx, config), tools: config.Tools}, nil
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := e.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	var result *pluginsdk.ToolResult
	if isReadTool(req.Tool) {
		result, err = e.read(ctx, req)
	} else {
		result, err = e.execute(ctx, req)
	}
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusConflict || ae.Status == http.StatusBadRequest):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// jobName reads and checks the job parameter.
func jobName(req pluginsdk.ToolRequest) (string, error) {
	job := strings.Trim(strings.TrimSpace(req.StringParam("job")), "/")
	if err := checkFullName(job); err != nil {
		return "", refuse("%v", err)
	}
	return job, nil
}

// --- reads ---

func (e *toolEngine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	job, err := jobName(req)
	if err != nil {
		return nil, err
	}
	number, _ := req.IntParam("build")
	switch req.Tool {
	case toolGetBuild:
		b, err := e.client.getBuild(ctx, job, number)
		if err != nil {
			return nil, fmt.Errorf("reading a build of Jenkins job %s: %w", job, err)
		}
		out, err := jsonOutput(buildOutput(job, b))
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: buildTarget(job, b.Number), TargetKind: kindBuild,
			Summary: fmt.Sprintf("Build %d of Jenkins job %s", b.Number, job),
			Output:  out,
			// Descriptions, causes and parameter values are text people and other systems write.
			Untrusted: true,
		}, nil

	case toolListBuilds:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultBuildsLimit
		}
		builds, err := e.client.listBuilds(ctx, job, int(limit))
		if err != nil {
			return nil, fmt.Errorf("listing the builds of Jenkins job %s: %w", job, err)
		}
		if len(builds) > int(limit) {
			builds = builds[:limit]
		}
		list := []map[string]any{}
		for _, b := range builds {
			list = append(list, map[string]any{
				"number": b.Number, "result": b.Result, "building": b.Building,
				"duration_ms": b.Duration, "started_at": millisTime(b.Timestamp),
			})
		}
		out, err := jsonOutput(map[string]any{"job": job, "builds": list})
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{Target: jobTarget(job), TargetKind: kindJob, Summary: fmt.Sprintf("Last %d builds of Jenkins job %s", len(list), job), Output: out}, nil

	case toolConsoleTail:
		max, ok := req.IntParam("max_bytes")
		if !ok {
			max = defaultTailBytes
		}
		if number == 0 {
			b, err := e.client.getBuild(ctx, job, 0)
			if err != nil {
				return nil, fmt.Errorf("reading the last build of Jenkins job %s: %w", job, err)
			}
			number = b.Number
		}
		tail, total, err := e.client.consoleTail(ctx, job, number, int(max))
		if err != nil {
			return nil, fmt.Errorf("reading the console log of build %d of Jenkins job %s: %w", number, job, err)
		}
		text := strings.ToValidUTF8(string(trimToRune(tail)), "\uFFFD")
		out, err := jsonOutput(map[string]any{
			"job": job, "build": number, "log_tail": text,
			"bytes_read": total, "truncated": total > int64(len(tail)),
		})
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: buildTarget(job, number), TargetKind: kindBuild,
			Summary: fmt.Sprintf("Last %d bytes of the console log of build %d of Jenkins job %s", len(tail), number, job),
			Output:  out, Untrusted: true,
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// trimToRune drops a partial UTF-8 sequence left at the start of a tail cut mid-character.
func trimToRune(b []byte) []byte {
	for i := 0; i < len(b) && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(b[i]) {
			return b[i:]
		}
	}
	return b
}

func millisTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func buildOutput(job string, b *build) map[string]any {
	causes := []string{}
	params := []map[string]any{}
	for _, a := range b.Actions {
		for _, c := range a.Causes {
			if c.ShortDescription != "" {
				causes = append(causes, c.ShortDescription)
			}
		}
		for _, p := range a.Parameters {
			entry := map[string]any{"name": p.Name}
			if !secretParam(paramDef{Class: p.Class}) {
				entry["value"] = p.Value
			}
			params = append(params, entry)
		}
	}
	return map[string]any{
		"job": job, "number": b.Number, "display_name": b.DisplayName, "description": b.Description,
		"result": b.Result, "building": b.Building, "duration_ms": b.Duration, "started_at": millisTime(b.Timestamp),
		"causes": causes, "parameters": params,
	}
}

// --- writes ---

type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

func jobTarget(job string) string { return "job/" + job }

func buildTarget(job string, number int64) string { return fmt.Sprintf("build/%s/%d", job, number) }

// precondition binds an execution to the state a plan saw. Jenkins keeps no version on a job, so it is a digest of the fields the tool depends on.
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

func (e *toolEngine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	if isReadTool(req.Tool) {
		return nil, fmt.Errorf("%s only reads and has no plan", req.Tool)
	}
	job, err := jobName(req)
	if err != nil {
		return nil, err
	}
	if !e.tools.allows(job) {
		return nil, fmt.Errorf("%w: Jenkins job %s is not in tools.jobs", ErrOutOfScope, job)
	}
	switch req.Tool {
	case toolTriggerBuild:
		return e.planTrigger(ctx, req, job)
	case toolAbortBuild:
		return e.planAbort(ctx, req, job)
	case toolDisableJob, toolEnableJob:
		return e.planToggle(ctx, req, job)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// buildValue is one parameter trigger_build sends.
type buildValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// checkBuildParams pairs the numbered parameters and checks each against the job's definitions.
func checkBuildParams(req pluginsdk.ToolRequest, defs []paramDef) ([]buildValue, error) {
	byName := map[string]paramDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	var out []buildValue
	seen := map[string]bool{}
	for i := 1; i <= maxBuildParams; i++ {
		name := req.StringParam(fmt.Sprintf("param_%d_name", i))
		_, hasValue := req.Params[fmt.Sprintf("param_%d_value", i)]
		value := req.StringParam(fmt.Sprintf("param_%d_value", i))
		if name == "" {
			if hasValue {
				return nil, refuse("param_%d_value is given without param_%d_name", i, i)
			}
			continue
		}
		if !paramNameRegexp.MatchString(name) {
			return nil, refuse("param_%d_name %q is not a parameter name", i, name)
		}
		if !hasValue {
			return nil, refuse("param_%d_name %q is given without param_%d_value", i, name, i)
		}
		if seen[name] {
			return nil, refuse("parameter %s is given twice", name)
		}
		seen[name] = true
		if len(defs) == 0 {
			return nil, refuse("the job takes no parameters")
		}
		def, ok := byName[name]
		if !ok {
			return nil, refuse("the job has no parameter %s", name)
		}
		if len(value) > maxParamValue || strings.ContainsAny(value, "\r\n\x00") {
			return nil, refuse("the value of %s must be one line of at most %d bytes", name, maxParamValue)
		}
		switch def.Type {
		case "StringParameterDefinition", "TextParameterDefinition":
		case "BooleanParameterDefinition":
			if value != "true" && value != "false" {
				return nil, refuse("%s is a boolean and takes true or false", name)
			}
		case "ChoiceParameterDefinition":
			if !slices.Contains(def.Choices, value) {
				return nil, refuse("%s takes one of %s", name, strings.Join(def.Choices, ", "))
			}
		default:
			return nil, refuse("%s is a %s, which a tool cannot set", name, def.Type)
		}
		out = append(out, buildValue{Name: name, Value: value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func paramShapes(defs []paramDef) []map[string]any {
	out := []map[string]any{}
	for _, d := range defs {
		out = append(out, map[string]any{"name": d.Name, "type": d.Type, "choices": d.Choices})
	}
	return out
}

func (e *toolEngine) planTrigger(ctx context.Context, req pluginsdk.ToolRequest, job string) (*toolPlan, error) {
	st, err := e.client.getJobState(ctx, job)
	if err != nil {
		return nil, fmt.Errorf("reading Jenkins job %s: %w", job, err)
	}
	if st.Jobs != nil {
		return nil, refuse("%s is a folder, not a job", job)
	}
	if st.Buildable == nil || !*st.Buildable {
		return nil, refuse("Jenkins job %s cannot be built now; it may be disabled", job)
	}
	if st.InQueue {
		return nil, refuse("Jenkins job %s already has a build waiting in the queue", job)
	}
	defs := st.params()
	values, err := checkBuildParams(req, defs)
	if err != nil {
		return nil, err
	}
	state := map[string]any{"buildable": true, "in_queue": false, "parameters": paramShapes(defs)}
	var parts []string
	for _, v := range values {
		parts = append(parts, v.Name+"="+v.Value)
	}
	summary := fmt.Sprintf("Queue build %d of Jenkins job %s", st.NextBuild, job)
	if len(parts) > 0 {
		summary += " with " + strings.Join(parts, ", ")
	}
	var warnings []string
	if len(defs) > len(values) {
		warnings = append(warnings, "parameters not given take the job's defaults")
	}
	parameterized := len(defs) > 0
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: jobTarget(job), TargetKind: kindJob, Summary: summary,
			Before:       raw(map[string]any{"in_queue": false}),
			After:        raw(map[string]any{"in_queue": true, "parameters": nonNil(values)}),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			path := jobPath(job) + "/build"
			var form url.Values
			if parameterized {
				path = jobPath(job) + "/buildWithParameters"
				form = url.Values{}
				for _, v := range values {
					form.Set(v.Name, v.Value)
				}
			}
			location, err := e.client.post(ctx, path, form)
			if err != nil {
				return nil, fmt.Errorf("queueing a build of Jenkins job %s: %w", job, err)
			}
			after := map[string]any{"in_queue": true}
			if id := queueID(location); id != "" {
				after["queue_item"] = id
			}
			return &pluginsdk.ToolResult{Target: jobTarget(job), TargetKind: kindJob, Summary: summary, Before: raw(map[string]any{"in_queue": false}), After: raw(after), Warnings: warnings}, nil
		},
	}, nil
}

var queueItemPath = regexp.MustCompile(`/queue/item/(\d+)/?$`)

// queueID is the queue item number from the Location Jenkins answers a build request with.
func queueID(location string) string {
	if m := queueItemPath.FindStringSubmatch(location); m != nil {
		return m[1]
	}
	return ""
}

func (e *toolEngine) planAbort(ctx context.Context, req pluginsdk.ToolRequest, job string) (*toolPlan, error) {
	number, _ := req.IntParam("build")
	b, err := e.client.getBuild(ctx, job, number)
	if err != nil {
		return nil, fmt.Errorf("reading build %d of Jenkins job %s: %w", number, job, err)
	}
	if !b.Building {
		return nil, refuse("build %d of Jenkins job %s is not running; it ended %s", number, job, b.Result)
	}
	target := buildTarget(job, number)
	summary := fmt.Sprintf("Abort running build %d of Jenkins job %s", number, job)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindBuild, Summary: summary,
			Before:       raw(map[string]any{"building": true}),
			After:        raw(map[string]any{"building": false, "result": "ABORTED"}),
			Precondition: precondition(map[string]any{"number": number, "building": true}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if _, err := e.client.post(ctx, buildPath(job, number)+"/stop", nil); err != nil {
				return nil, fmt.Errorf("aborting build %d of Jenkins job %s: %w", number, job, err)
			}
			return &pluginsdk.ToolResult{Target: target, TargetKind: kindBuild, Summary: summary, Before: raw(map[string]any{"building": true}), After: raw(map[string]any{"abort_requested": true})}, nil
		},
	}, nil
}

func (e *toolEngine) planToggle(ctx context.Context, req pluginsdk.ToolRequest, job string) (*toolPlan, error) {
	disable := req.Tool == toolDisableJob
	st, err := e.client.getJobState(ctx, job)
	if err != nil {
		return nil, fmt.Errorf("reading Jenkins job %s: %w", job, err)
	}
	if st.Disabled == nil {
		return nil, refuse("Jenkins job %s cannot be enabled or disabled", job)
	}
	if *st.Disabled == disable {
		word := "enabled"
		if disable {
			word = "disabled"
		}
		return nil, refuse("Jenkins job %s is already %s", job, word)
	}
	undo, action, summary := toolEnableJob, "/disable", fmt.Sprintf("Disable Jenkins job %s so nothing builds it", job)
	if !disable {
		undo, action, summary = toolDisableJob, "/enable", fmt.Sprintf("Enable Jenkins job %s", job)
	}
	var warnings []string
	if !disable {
		warnings = []string{"a timer or SCM trigger may start a build soon after the job is enabled"}
	}
	before := raw(map[string]any{"disabled": !disable})
	after := raw(map[string]any{"disabled": disable})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: jobTarget(job), TargetKind: kindJob, Summary: summary,
			Before: before, After: after,
			Diff:         fmt.Sprintf("- disabled: %t\n+ disabled: %t\n", !disable, disable),
			Precondition: precondition(map[string]any{"disabled": *st.Disabled}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if _, err := e.client.post(ctx, jobPath(job)+action, nil); err != nil {
				return nil, fmt.Errorf("changing Jenkins job %s: %w", job, err)
			}
			return &pluginsdk.ToolResult{
				Target: jobTarget(job), TargetKind: kindJob, Summary: summary, Before: before, After: after, Warnings: warnings,
				Undo: &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"job": job}},
			}, nil
		},
	}, nil
}

func (e *toolEngine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	// Plan again against the job as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, ErrRefused) {
			return nil, fmt.Errorf("%w: %v", ErrStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, ErrStale
	}
	// Jenkins records the API user as the actor; the task run and identity go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Jenkins tool")
	return p.apply(ctx)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
