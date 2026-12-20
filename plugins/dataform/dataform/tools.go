package dataform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the credentials may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	WorkflowConfigs []string `json:"workflow_configs,omitempty" label:"Workflow configs" description:"Workflow configs that tools may run, and whose invocations they may cancel, as <repository>/<workflow config>. Empty allows none."`
}

var allowEntryRegexp = regexp.MustCompile(`^` + idPattern + `/` + idPattern + `$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.WorkflowConfigs {
		if !allowEntryRegexp.MatchString(e) {
			return fmt.Errorf("tools.workflow_configs: %q is not <repository>/<workflow config>", e)
		}
	}
	return nil
}

func (c *ToolsConfig) allows(repo, workflow string) bool {
	return slices.Contains(c.WorkflowConfigs, repo+"/"+workflow)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindWorkflowConfig     pluginsdk.TargetKind = "dataform/workflowconfig"
	kindWorkflowInvocation pluginsdk.TargetKind = "dataform/workflowinvocation"
)

// Tool names.
const (
	toolGetInvocation     = "get_workflow_invocation"
	toolListInvocations   = "list_workflow_invocations"
	toolInvocationActions = "get_invocation_actions"
	toolRunWorkflow       = "run_workflow_config"
	toolCancelInvocation  = "cancel_workflow_invocation"
)

const (
	defaultListLimit = 10
	maxListLimit     = 50
	maxFailedActions = 20
)

var (
	// errStale is returned when the target changed after it was planned.
	errStale = errors.New("the target changed since the tool was planned; plan it again")
	// errOutOfScope is returned for a workflow config the runner's tools config does not name.
	errOutOfScope = errors.New("outside the tools scope")
	// errWrongState is returned when the target is not in a state the tool acts on.
	errWrongState = errors.New("not in a state this tool acts on")
)

var (
	repositoryParam = pluginsdk.ToolParam{Name: "repository", Description: "The Dataform repository's ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: idPattern}
	workflowParam   = pluginsdk.ToolParam{Name: "workflow_config", Description: "The workflow config's ID, as its workflow_config_id metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: idPattern}
	invocationParam = pluginsdk.ToolParam{Name: "invocation", Description: "The workflow invocation's ID, the last part of its name", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: idPattern}
)

// ToolSpecs is the plugin's tool manifest. The reads return workflow invocations and their actions. The writes run one workflow config the runner's tools config names, or cancel one of its invocations, through one fixed Dataform call each: none edits, compiles or deletes anything.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolGetInvocation, Version: 1, Title: "Get a workflow invocation",
			Description: "Returns a Dataform workflow invocation's state, timing, workflow config and compilation result.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowInvocation}, Params: []pluginsdk.ToolParam{repositoryParam, invocationParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListInvocations, Version: 1, Title: "List a workflow config's recent invocations",
			Description: "Returns a workflow config's most recent invocations, newest first, with their states and times.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowConfig},
			Params: []pluginsdk.ToolParam{
				repositoryParam, workflowParam,
				{Name: "limit", Description: "Invocations to return, from 1 to 50. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolInvocationActions, Version: 1, Title: "Summarize a workflow invocation's actions",
			Description: "Returns how many of a workflow invocation's actions are in each state, and each failed action with Dataform's failure reason and its BigQuery job.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowInvocation}, Params: []pluginsdk.ToolParam{repositoryParam, invocationParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolRunWorkflow, Version: 1, Title: "Run a workflow config now",
			Description: "Starts an invocation of a workflow config with its saved settings on its release config's current compilation, as Run now does in the console. Refused while an invocation of it is running or its release has no compilation.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowConfig}, Params: []pluginsdk.ToolParam{repositoryParam, workflowParam},
			// A run writes tables, which cannot be taken back, and spends BigQuery compute.
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolCancelInvocation, Version: 1, Title: "Cancel a workflow invocation",
			Description: "Cancels a running workflow invocation of a workflow config. Actions that already finished keep what they wrote.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowInvocation}, Params: []pluginsdk.ToolParam{repositoryParam, invocationParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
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

// toolEngine plans and runs tools against one project and location.
type toolEngine struct {
	c      *dataformClient
	config ToolsConfig
}

func (s *Source) toolEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, write bool) (*toolEngine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	scope := cloudPlatformReadOnly
	if write {
		scope = cloudPlatform
	}
	c, err := s.dataform(ctx, config, scope)
	if err != nil {
		return nil, err
	}
	return &toolEngine{c: c, config: config.Tools}, nil
}

// PlanTool previews a write: it reads the target, checks the tool applies to it and returns a precondition naming the state it saw.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.toolEngine(ctx, rawConfig, false)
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
	read := isReadTool(req.Tool)
	e, err := s.toolEngine(ctx, rawConfig, !read)
	if err != nil {
		return nil, err
	}
	var result *pluginsdk.ToolResult
	if read {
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
	switch {
	case errors.Is(err, errStale), errors.Is(err, errWrongState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusForbidden, http.StatusUnauthorized:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusConflict, http.StatusBadRequest, http.StatusPreconditionFailed:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// precondition binds an execution to the state a plan saw: Dataform has no etag on these resources, so it is a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

type planned struct {
	pluginsdk.ToolPlan
	repo string
	name string
}

func (e *toolEngine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*planned, error) {
	repoID := req.StringParam("repository")
	repo := e.c.repoName(repoID)
	switch req.Tool {
	case toolRunWorkflow:
		wcID := req.StringParam("workflow_config")
		if !e.config.allows(repoID, wcID) {
			return nil, fmt.Errorf("%w: workflow config %s/%s is not in tools.workflow_configs", errOutOfScope, repoID, wcID)
		}
		wcName := repo + "/workflowConfigs/" + wcID
		wc, err := e.c.getWorkflowConfig(ctx, wcName)
		if err != nil {
			return nil, fmt.Errorf("reading workflow config %s/%s: %w", repoID, wcID, err)
		}
		rc, err := e.c.getReleaseConfig(ctx, wc.ReleaseConfig)
		if err != nil {
			return nil, fmt.Errorf("reading release config %s of workflow config %s/%s: %w", wc.ReleaseConfig, repoID, wcID, err)
		}
		if rc.ReleaseCompilationResult == "" {
			return nil, fmt.Errorf("%w: release config %s has no compilation to run", errWrongState, lastSegment(rc.Name))
		}
		invs, err := e.c.listInvocations(ctx, repo)
		if err != nil {
			return nil, fmt.Errorf("listing the invocations of repository %s: %w", repoID, err)
		}
		for _, inv := range invs {
			if inv.WorkflowConfig == wcName && (inv.State == "RUNNING" || inv.State == "CANCELING") {
				return nil, fmt.Errorf("%w: invocation %s of workflow config %s/%s is still %s", errWrongState, lastSegment(inv.Name), repoID, wcID, strings.ToLower(inv.State))
			}
		}
		state := map[string]any{"compilation_result": rc.ReleaseCompilationResult, "invocation_config": wc.InvocationConfig, "running": false}
		var warnings []string
		if wc.InvocationConfig != nil && wc.InvocationConfig.FullyRefreshIncrementalTablesEnabled {
			warnings = append(warnings, "this workflow config rebuilds its incremental tables in full")
		}
		return &planned{
			ToolPlan: pluginsdk.ToolPlan{
				Target: "workflowconfig/" + repoID + "/" + wcID, TargetKind: kindWorkflowConfig,
				Summary:      fmt.Sprintf("Run workflow config %s of repository %s now, on compilation result %s", wcID, repoID, lastSegment(rc.ReleaseCompilationResult)),
				After:        mustJSON(map[string]any{"state": "RUNNING", "compilation_result": lastSegment(rc.ReleaseCompilationResult)}),
				Precondition: precondition(state),
				Warnings:     warnings,
			},
			repo: repo, name: wcName,
		}, nil

	case toolCancelInvocation:
		invID := req.StringParam("invocation")
		name := repo + "/workflowInvocations/" + invID
		inv, err := e.c.getInvocation(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("reading workflow invocation %s/%s: %w", repoID, invID, err)
		}
		if inv.WorkflowConfig == "" || !e.config.allows(repoID, lastSegment(inv.WorkflowConfig)) {
			return nil, fmt.Errorf("%w: invocation %s/%s is not of a workflow config in tools.workflow_configs", errOutOfScope, repoID, invID)
		}
		if inv.State != "RUNNING" {
			return nil, fmt.Errorf("%w: invocation %s/%s is %s, not running", errWrongState, repoID, invID, strings.ToLower(inv.State))
		}
		return &planned{
			ToolPlan: pluginsdk.ToolPlan{
				Target: "workflowinvocation/" + repoID + "/" + invID, TargetKind: kindWorkflowInvocation,
				Summary:      fmt.Sprintf("Cancel invocation %s of workflow config %s in repository %s", invID, lastSegment(inv.WorkflowConfig), repoID),
				Before:       mustJSON(map[string]any{"state": inv.State}),
				After:        mustJSON(map[string]any{"state": "CANCELING"}),
				Diff:         fmt.Sprintf("- state: %s\n+ state: CANCELING\n", inv.State),
				Precondition: precondition(map[string]any{"name": inv.Name, "state": inv.State, "workflow_config": inv.WorkflowConfig}),
				Warnings:     []string{"actions that already finished keep what they wrote"},
			},
			repo: repo, name: name,
		}, nil
	}
	return nil, fmt.Errorf("%s is not a tool that changes anything", req.Tool)
}

func (e *toolEngine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	// Plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errWrongState) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Dataform has nowhere to record who started or cancelled a run, so the task run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Dataform tool")
	result := &pluginsdk.ToolResult{Target: p.Target, TargetKind: p.TargetKind, Before: p.Before, After: p.After, Warnings: p.Warnings}
	switch req.Tool {
	case toolRunWorkflow:
		inv, err := e.c.createInvocation(ctx, p.repo, workflowInvocation{WorkflowConfig: p.name})
		if err != nil {
			return nil, err
		}
		result.After = mustJSON(map[string]any{"invocation": lastSegment(inv.Name), "state": inv.State, "compilation_result": lastSegment(inv.ResolvedCompilationResult)})
		result.Summary = fmt.Sprintf("Started invocation %s of workflow config %s", lastSegment(inv.Name), lastSegment(p.name))
	case toolCancelInvocation:
		if err := e.c.cancelInvocation(ctx, p.name); err != nil {
			return nil, err
		}
		result.Summary = fmt.Sprintf("Asked Dataform to cancel invocation %s", lastSegment(p.name))
	}
	return result, nil
}

func (e *toolEngine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	repoID := req.StringParam("repository")
	repo := e.c.repoName(repoID)
	switch req.Tool {
	case toolGetInvocation:
		invID := req.StringParam("invocation")
		inv, err := e.c.getInvocation(ctx, repo+"/workflowInvocations/"+invID)
		if err != nil {
			return nil, fmt.Errorf("reading workflow invocation %s/%s: %w", repoID, invID, err)
		}
		out, err := jsonOutput(invocationSummary(*inv))
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: "workflowinvocation/" + repoID + "/" + invID, TargetKind: kindWorkflowInvocation,
			Summary: fmt.Sprintf("Invocation %s is %s", invID, strings.ToLower(inv.State)), Output: out,
		}, nil

	case toolListInvocations:
		wcID := req.StringParam("workflow_config")
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultListLimit
		}
		invs, err := e.c.listInvocations(ctx, repo)
		if err != nil {
			return nil, fmt.Errorf("listing the invocations of repository %s: %w", repoID, err)
		}
		wcName := repo + "/workflowConfigs/" + wcID
		var mine []workflowInvocation
		for _, inv := range invs {
			if inv.WorkflowConfig == wcName {
				mine = append(mine, inv)
			}
		}
		sort.SliceStable(mine, func(i, j int) bool { return mine[i].startTime() > mine[j].startTime() })
		if len(mine) > int(limit) {
			mine = mine[:limit]
		}
		items := make([]map[string]any, 0, len(mine))
		for _, inv := range mine {
			items = append(items, invocationSummary(inv))
		}
		out, err := jsonOutput(map[string]any{"repository": repoID, "workflow_config": wcID, "invocations": items})
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: "workflowconfig/" + repoID + "/" + wcID, TargetKind: kindWorkflowConfig,
			Summary: fmt.Sprintf("Last %d invocations of workflow config %s", len(items), wcID), Output: out,
		}, nil

	case toolInvocationActions:
		invID := req.StringParam("invocation")
		actions, more, err := e.c.invocationActions(ctx, repo+"/workflowInvocations/"+invID)
		if err != nil {
			return nil, fmt.Errorf("reading the actions of workflow invocation %s/%s: %w", repoID, invID, err)
		}
		counts := map[string]int{}
		failed := []map[string]any{}
		for _, a := range actions {
			counts[a.State]++
			if a.State == "FAILED" && len(failed) < maxFailedActions {
				f := map[string]any{"target": a.Target.String(), "failure_reason": a.FailureReason}
				if a.BigqueryAction != nil && a.BigqueryAction.JobID != "" {
					f["bigquery_job_id"] = a.BigqueryAction.JobID
				}
				failed = append(failed, f)
			}
		}
		out, err := jsonOutput(map[string]any{"invocation": invID, "actions": len(actions), "by_state": counts, "failed": failed, "truncated": more})
		if err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{
			Target: "workflowinvocation/" + repoID + "/" + invID, TargetKind: kindWorkflowInvocation,
			Summary: fmt.Sprintf("%d actions of invocation %s, %d failed", len(actions), invID, counts["FAILED"]), Output: out,
			// Failure reasons quote BigQuery errors, which can carry text from the data.
			Untrusted: true,
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func invocationSummary(inv workflowInvocation) map[string]any {
	m := map[string]any{"invocation": lastSegment(inv.Name), "state": inv.State}
	setString(m, "workflow_config", lastSegment(inv.WorkflowConfig))
	setString(m, "start_time", inv.startTime())
	setString(m, "end_time", inv.endTime())
	cr := inv.ResolvedCompilationResult
	if cr == "" {
		cr = inv.CompilationResult
	}
	setString(m, "compilation_result", lastSegment(cr))
	return m
}
