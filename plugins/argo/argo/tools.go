package argo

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

// ToolsConfig bounds what the plugin's tools may change, on top of what the tokens may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	WorkflowTemplates  []string `json:"workflow_templates,omitempty" label:"Workflow templates" description:"Templates workflows may be submitted from, as namespace/name, or the name alone for a cluster workflow template. Empty allows none."`
	WorkflowNamespaces []string `json:"workflow_namespaces,omitempty" label:"Workflow namespaces" description:"Namespaces whose workflows may be suspended, resumed, stopped, terminated and resubmitted. Empty allows none."`
	CronWorkflows      []string `json:"cron_workflows,omitempty" label:"Cron workflows" description:"Cron workflows that may be suspended and resumed, as namespace/name. Empty allows none."`
	Applications       []string `json:"applications,omitempty" label:"Argo CD applications" description:"Applications that may be synced and refreshed, by name or as namespace/name. Empty allows none."`
}

const (
	namePattern = `[a-z0-9]([-a-z0-9.]*[a-z0-9])?`
	nsPattern   = `[a-z0-9]([-a-z0-9]*[a-z0-9])?`
)

var (
	nameRegexp = regexp.MustCompile(`^` + namePattern + `$`)
	nsRegexp   = regexp.MustCompile(`^` + nsPattern + `$`)
)

// validObjectKey checks "name" or, when namespaced is allowed, "namespace/name".
func validObjectKey(key string, needNamespace bool) bool {
	ns, name, found := strings.Cut(key, "/")
	if !found {
		return !needNamespace && nameRegexp.MatchString(key) && len(key) <= 253
	}
	return nsRegexp.MatchString(ns) && len(ns) <= 63 && nameRegexp.MatchString(name) && len(name) <= 253
}

func (c *ToolsConfig) validate() error {
	for _, k := range c.WorkflowTemplates {
		if !validObjectKey(k, false) {
			return fmt.Errorf("tools.workflow_templates: %q is not namespace/name or a cluster template name", k)
		}
	}
	for _, ns := range c.WorkflowNamespaces {
		if !nsRegexp.MatchString(ns) || len(ns) > 63 {
			return fmt.Errorf("tools.workflow_namespaces: %q is not a namespace", ns)
		}
	}
	for _, k := range c.CronWorkflows {
		if !validObjectKey(k, true) {
			return fmt.Errorf("tools.cron_workflows: %q is not namespace/name", k)
		}
	}
	for _, k := range c.Applications {
		if !validObjectKey(k, false) {
			return fmt.Errorf("tools.applications: %q is not a name or namespace/name", k)
		}
	}
	return nil
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindWorkflow         pluginsdk.TargetKind = "argo/workflow"
	kindWorkflowTemplate pluginsdk.TargetKind = "argo/workflowtemplate"
	kindCronWorkflow     pluginsdk.TargetKind = "argo/cronworkflow"
	kindApplication      pluginsdk.TargetKind = "argocd/application"
)

// Tool names.
const (
	toolGetWorkflow          = "get_workflow"
	toolListTemplateRuns     = "list_template_workflows"
	toolGetApplication       = "get_application_status"
	toolApplicationHistory   = "list_application_history"
	toolSubmitWorkflow       = "submit_workflow"
	toolSuspendWorkflow      = "suspend_workflow"
	toolResumeWorkflow       = "resume_workflow"
	toolStopWorkflow         = "stop_workflow"
	toolTerminateWorkflow    = "terminate_workflow"
	toolResubmitWorkflow     = "resubmit_workflow"
	toolSuspendCronWorkflow  = "suspend_cron_workflow"
	toolResumeCronWorkflow   = "resume_cron_workflow"
	toolSyncApplication      = "sync_application"
	toolRefreshApplication   = "refresh_application"
	defaultListLimit         = 10
	maxListLimit             = 50
	maxSubmittedParameters   = 32
	maxParameterValueLength  = 4096
	maxParametersParamLength = 16384
	maxFailedNodes           = 20
	maxResourcesShown        = 50
	// runLabel marks a workflow with the task run, template and parameters that submitted it, so the same plan executed twice submits once.
	runLabel = "marmotdata.io/task-run"
)

var (
	namespaceParam = pluginsdk.ToolParam{Name: "namespace", Description: "Kubernetes namespace of the workflow", Type: pluginsdk.ParamString, Required: true, MaxLength: 63, Pattern: nsPattern}
	workflowParam  = pluginsdk.ToolParam{Name: "name", Description: "Name of the workflow", Type: pluginsdk.ParamString, Required: true, MaxLength: 253, Pattern: namePattern}
	templateParam  = pluginsdk.ToolParam{Name: "template", Description: "Name of the workflow template, or of the cluster workflow template when cluster_scope is set", Type: pluginsdk.ParamString, Required: true, MaxLength: 253, Pattern: namePattern}
	clusterParam   = pluginsdk.ToolParam{Name: "cluster_scope", Description: "Whether template names a cluster workflow template", Type: pluginsdk.ParamBool}
	cronNsParam    = pluginsdk.ToolParam{Name: "namespace", Description: "Kubernetes namespace of the cron workflow", Type: pluginsdk.ParamString, Required: true, MaxLength: 63, Pattern: nsPattern}
	cronNameParam  = pluginsdk.ToolParam{Name: "name", Description: "Name of the cron workflow", Type: pluginsdk.ParamString, Required: true, MaxLength: 253, Pattern: namePattern}
	appParam       = pluginsdk.ToolParam{Name: "application", Description: "Name of the Argo CD application", Type: pluginsdk.ParamString, Required: true, MaxLength: 253, Pattern: namePattern}
	appNsParam     = pluginsdk.ToolParam{Name: "app_namespace", Description: "Namespace of the Application resource, for applications outside Argo CD's own namespace", Type: pluginsdk.ParamString, MaxLength: 63, Pattern: nsPattern}
	limitParam     = pluginsdk.ToolParam{Name: "limit", Description: "How many to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit}
	parametersParm = pluginsdk.ToolParam{
		Name: "parameters", Description: "Workflow parameters, one name=value per line. Each name must be a parameter the template declares, and a value must be one of its enum when it has one",
		Type: pluginsdk.ParamString, MaxLength: maxParametersParamLength, Multiline: true,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return workflow and application status. Each write acts on one object the runner's tools config names through one fixed API call: none creates or edits a template, deletes anything, or syncs an application to a revision other than the one it is configured with.
func ToolSpecs() []pluginsdk.ToolSpec {
	workflowTargets := []pluginsdk.TargetKind{kindWorkflow}
	return []pluginsdk.ToolSpec{
		{
			Name: toolGetWorkflow, Version: 1, Title: "Read a workflow's status",
			Description: "Returns an Argo workflow's phase, progress, start and finish times, message and its failed steps.",
			Targets:     workflowTargets, Params: []pluginsdk.ToolParam{namespaceParam, workflowParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListTemplateRuns, Version: 1, Title: "Read a template's recent workflows",
			Description: "Returns the most recent workflows started from a workflow template, newest first, with how each ended.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowTemplate}, Params: []pluginsdk.ToolParam{namespaceParam, templateParam, clusterParam, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolGetApplication, Version: 1, Title: "Read an application's status",
			Description: "Returns an Argo CD application's sync status, health, last operation and the resources that are not synced or healthy.",
			Targets:     []pluginsdk.TargetKind{kindApplication}, Params: []pluginsdk.ToolParam{appParam, appNsParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolApplicationHistory, Version: 1, Title: "Read an application's sync history",
			Description: "Returns an Argo CD application's most recent deployments, newest first, with the revision each deployed.",
			Targets:     []pluginsdk.TargetKind{kindApplication}, Params: []pluginsdk.ToolParam{appParam, appNsParam, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolSubmitWorkflow, Version: 1, Title: "Submit a workflow from a template",
			Description: "Starts one workflow from an allowed workflow template, with parameters checked against the ones the template declares. Executing the same plan again from the same task run starts no second workflow.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowTemplate}, Params: []pluginsdk.ToolParam{namespaceParam, templateParam, clusterParam, parametersParm},
			// A workflow's work cannot be taken back once it has run, and it uses the cluster.
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolSuspendWorkflow, Version: 1, Title: "Suspend a workflow",
			Description: "Suspends a running workflow so it starts no new steps until resumed. Steps already running carry on. Undone by resuming it.",
			Targets:     workflowTargets, Params: []pluginsdk.ToolParam{namespaceParam, workflowParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolResumeWorkflow,
		},
		{
			Name: toolResumeWorkflow, Version: 1, Title: "Resume a workflow",
			Description: "Resumes a suspended workflow. Undone by suspending it.",
			Targets:     workflowTargets, Params: []pluginsdk.ToolParam{namespaceParam, workflowParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolSuspendWorkflow,
		},
		{
			Name: toolStopWorkflow, Version: 1, Title: "Stop a workflow",
			Description: "Stops a running workflow: its running steps are stopped and its exit handlers still run. The workflow cannot be continued.",
			Targets:     workflowTargets, Params: []pluginsdk.ToolParam{namespaceParam, workflowParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolTerminateWorkflow, Version: 1, Title: "Terminate a workflow",
			Description: "Terminates a running workflow at once, without running its exit handlers, which may leave cleanup undone. The workflow cannot be continued.",
			Targets:     workflowTargets, Params: []pluginsdk.ToolParam{namespaceParam, workflowParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskDestructive,
		},
		{
			Name: toolResubmitWorkflow, Version: 1, Title: "Resubmit a failed workflow",
			Description: "Starts a new workflow with the spec and parameters of a failed one. Refused when the workflow has already been resubmitted.",
			Targets:     workflowTargets, Params: []pluginsdk.ToolParam{namespaceParam, workflowParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolSuspendCronWorkflow, Version: 1, Title: "Suspend a cron workflow",
			Description: "Suspends a cron workflow's schedule so it starts no workflows until resumed. Undone by resuming it.",
			Targets:     []pluginsdk.TargetKind{kindCronWorkflow}, Params: []pluginsdk.ToolParam{cronNsParam, cronNameParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolResumeCronWorkflow,
		},
		{
			Name: toolResumeCronWorkflow, Version: 1, Title: "Resume a cron workflow",
			Description: "Resumes a suspended cron workflow's schedule. Undone by suspending it.",
			Targets:     []pluginsdk.TargetKind{kindCronWorkflow}, Params: []pluginsdk.ToolParam{cronNsParam, cronNameParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolSuspendCronWorkflow,
		},
		{
			Name: toolSyncApplication, Version: 1, Title: "Sync an application",
			Description: "Syncs an Argo CD application to the target revision it is configured with, without pruning. Refused while another operation is running.",
			Targets:     []pluginsdk.TargetKind{kindApplication}, Params: []pluginsdk.ToolParam{appParam, appNsParam},
			// A sync changes the cluster, and the previous state is not restored by any tool.
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolRefreshApplication, Version: 1, Title: "Refresh an application",
			Description: "Asks Argo CD to compare an application with Git again now, as Refresh does in its UI. Nothing in the cluster changes.",
			Targets:     []pluginsdk.TargetKind{kindApplication}, Params: []pluginsdk.ToolParam{appParam, appNsParam},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errStale is returned when the target changed after it was planned.
	errStale = errors.New("the target has changed since the tool was planned; plan it again")
	// errOutOfScope is returned for a target the runner's config does not allow.
	errOutOfScope = errors.New("outside the tools scope")
	// errRefused is a tool that cannot run against the target as it is, such as suspending a finished workflow.
	errRefused = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

func outOfScope(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOutOfScope, fmt.Sprintf(format, args...))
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
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae):
		switch ae.Status {
		case http.StatusNotFound:
			return status.Error(codes.NotFound, err.Error())
		case http.StatusForbidden, http.StatusUnauthorized:
			return status.Error(codes.PermissionDenied, err.Error())
		case http.StatusConflict:
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// toolEngine plans and runs tools against the configured servers.
type toolEngine struct {
	config *Config
	ctx    context.Context
	wf     *client
	cd     *client
}

func (e *toolEngine) workflows() (*client, error) {
	if e.wf == nil {
		c, err := workflowsClient(e.ctx, e.config)
		if err != nil {
			return nil, err
		}
		e.wf = c
	}
	return e.wf, nil
}

func (e *toolEngine) argoCD() (*client, error) {
	if e.cd == nil {
		c, err := argoCDClient(e.ctx, e.config)
		if err != nil {
			return nil, err
		}
		e.cd = c
	}
	return e.cd, nil
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig) (*toolEngine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	return &toolEngine{config: config, ctx: ctx}, nil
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
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on, since a running workflow's resourceVersion moves with every status update.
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

func (e *toolEngine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolGetWorkflow:
		return e.readWorkflow(ctx, req)
	case toolListTemplateRuns:
		return e.readTemplateRuns(ctx, req)
	case toolGetApplication:
		return e.readApplication(ctx, req)
	case toolApplicationHistory:
		return e.readHistory(ctx, req)
	}

	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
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
	// Argo has nowhere to record who asked for a change, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Argo tool")
	return p.apply(ctx)
}

func (e *toolEngine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolSubmitWorkflow:
		return e.planSubmit(ctx, req)
	case toolSuspendWorkflow, toolResumeWorkflow, toolStopWorkflow, toolTerminateWorkflow, toolResubmitWorkflow:
		return e.planWorkflow(ctx, req)
	case toolSuspendCronWorkflow, toolResumeCronWorkflow:
		return e.planCron(ctx, req)
	case toolSyncApplication, toolRefreshApplication:
		return e.planApplication(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// readableNamespace keeps reads to the namespaces discovery is configured to read, when it is limited.
func (e *toolEngine) readableNamespace(ns string) error {
	if len(e.config.Namespaces) > 0 && !slices.Contains(e.config.Namespaces, ns) {
		return outOfScope("namespace %s is not in the configured namespaces", ns)
	}
	return nil
}

// parseParameters reads name=value lines and checks them against the parameters a template declares.
func parseParameters(text string, declared []parameter) ([]string, error) {
	byName := map[string]parameter{}
	for _, p := range declared {
		byName[p.Name] = p
	}
	given := map[string]string{}
	var order []string
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, refuse("parameters line %d is not name=value", i+1)
		}
		p, ok := byName[name]
		if !ok {
			return nil, refuse("the template declares no parameter %q", name)
		}
		if _, dup := given[name]; dup {
			return nil, refuse("parameter %q is given twice", name)
		}
		if len(value) > maxParameterValueLength {
			return nil, refuse("the value of parameter %q is longer than %d bytes", name, maxParameterValueLength)
		}
		if len(p.Enum) > 0 && !slices.Contains(p.Enum, value) {
			return nil, refuse("parameter %q must be one of %s", name, strings.Join(p.Enum, ", "))
		}
		given[name] = value
		order = append(order, name)
	}
	if len(order) > maxSubmittedParameters {
		return nil, refuse("at most %d parameters may be given", maxSubmittedParameters)
	}
	for _, p := range declared {
		if _, ok := given[p.Name]; !ok && p.Value == nil && p.Default == nil && p.ValueFrom == nil {
			return nil, refuse("parameter %q has no value in the template and must be given", p.Name)
		}
	}
	sort.Strings(order)
	out := make([]string, 0, len(order))
	for _, name := range order {
		out = append(out, name+"="+given[name])
	}
	return out, nil
}

// runLabelValue is the label value that marks one task run's submission of one template with one set of parameters.
func runLabelValue(origin, key string, params []string) string {
	sum := sha256.Sum256([]byte(origin + "\x00" + key + "\x00" + strings.Join(params, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func (e *toolEngine) planSubmit(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, name, cluster := req.StringParam("namespace"), req.StringParam("template"), req.BoolParam("cluster_scope")
	key := templateKey(ns, name, cluster)
	if !slices.Contains(e.config.Tools.WorkflowTemplates, key) {
		return nil, outOfScope("tools.workflow_templates does not allow %s", key)
	}
	if err := e.readableNamespace(ns); err != nil {
		return nil, err
	}
	c, err := e.workflows()
	if err != nil {
		return nil, err
	}
	wt, err := c.getWorkflowTemplate(ctx, ns, name, cluster)
	if err != nil {
		return nil, fmt.Errorf("reading workflow template %s: %w", key, err)
	}
	params, err := parseParameters(req.StringParam("parameters"), wt.Spec.Arguments.Parameters)
	if err != nil {
		return nil, err
	}
	kind, label, target := "WorkflowTemplate", labelWorkflowTemplate, "workflowtemplate/"+key
	if cluster {
		kind, label, target = "ClusterWorkflowTemplate", labelClusterWorkflowTemplate, "clusterworkflowtemplate/"+name
	}
	mark := runLabelValue(req.Origin, key, params)
	summary := fmt.Sprintf("Submit a workflow from %s %s in namespace %s", kind, name, ns)
	after := map[string]any{"namespace": ns, "template": name, "parameters": params}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindWorkflowTemplate,
			Summary:      summary,
			After:        raw(after),
			Precondition: precondition(map[string]any{"uid": wt.Metadata.UID, "resource_version": wt.Metadata.ResourceVersion, "parameters": params}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			selector := runLabel + "=" + mark + "," + label + "=" + name
			existing, err := c.listWorkflows(ctx, ns, selector, 1)
			if err != nil {
				return nil, fmt.Errorf("checking for an earlier submission: %w", err)
			}
			if len(existing) > 0 {
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindWorkflowTemplate,
					Summary:  fmt.Sprintf("The same request already submitted workflow %s from %s; no second workflow was started", existing[0].Metadata.Name, name),
					After:    raw(map[string]any{"workflow": existing[0].Metadata.Name, "phase": existing[0].Status.Phase}),
					Warnings: []string{"the same plan was executed before"},
				}, nil
			}
			wf, err := c.submitWorkflow(ctx, ns, kind, name, params, runLabel+"="+mark)
			if err != nil {
				return nil, fmt.Errorf("submitting a workflow from %s: %w", key, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindWorkflowTemplate,
				Summary: fmt.Sprintf("Submitted workflow %s from %s", wf.Metadata.Name, name),
				After:   raw(map[string]any{"workflow": wf.Metadata.Name, "namespace": ns, "parameters": params}),
			}, nil
		},
	}, nil
}

func suspended(wf *workflow) bool {
	return wf.Spec.Suspend != nil && *wf.Spec.Suspend
}

func (e *toolEngine) planWorkflow(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, name := req.StringParam("namespace"), req.StringParam("name")
	if !slices.Contains(e.config.Tools.WorkflowNamespaces, ns) {
		return nil, outOfScope("tools.workflow_namespaces does not allow namespace %s", ns)
	}
	c, err := e.workflows()
	if err != nil {
		return nil, err
	}
	wf, err := c.getWorkflow(ctx, ns, name)
	if err != nil {
		return nil, fmt.Errorf("reading workflow %s/%s: %w", ns, name, err)
	}
	label := fmt.Sprintf("workflow %s/%s", ns, name)
	target := "workflow/" + ns + "/" + name
	state := map[string]any{"uid": wf.Metadata.UID, "phase": wf.Status.Phase, "suspend": suspended(wf), "shutdown": wf.Spec.Shutdown}
	running := wf.Status.Phase == "Running" || wf.Status.Phase == "Pending" || wf.Status.Phase == ""
	before := map[string]any{"phase": wf.Status.Phase, "suspended": suspended(wf)}
	body := map[string]any{"namespace": ns, "name": name}
	result := func(summary string, after map[string]any, undo *pluginsdk.ToolRequest, action string, body map[string]any) func(context.Context) (*pluginsdk.ToolResult, error) {
		return func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			updated, err := c.workflowAction(ctx, ns, name, action, body)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", action, label, err)
			}
			if after == nil {
				after = map[string]any{"workflow": updated.Metadata.Name, "phase": updated.Status.Phase}
			}
			return &pluginsdk.ToolResult{Target: target, TargetKind: kindWorkflow, Summary: summary, Before: raw(before), After: raw(after), Undo: undo}, nil
		}
	}

	switch req.Tool {
	case toolSuspendWorkflow, toolResumeWorkflow:
		suspend := req.Tool == toolSuspendWorkflow
		if !running || wf.Spec.Shutdown != "" {
			return nil, refuse("%s is %s, not running", label, orUnknown(wf.Status.Phase))
		}
		if suspended(wf) == suspend {
			word := "running"
			if suspend {
				word = "suspended"
			}
			return nil, refuse("%s is already %s", label, word)
		}
		action, undo, summary := "suspend", toolResumeWorkflow, fmt.Sprintf("Suspend %s so it starts no new steps", label)
		if !suspend {
			action, undo, summary = "resume", toolSuspendWorkflow, fmt.Sprintf("Resume %s", label)
		}
		after := map[string]any{"phase": wf.Status.Phase, "suspended": suspend}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindWorkflow, Summary: summary,
				Before: raw(before), After: raw(after),
				Diff:         fmt.Sprintf("- suspended: %t\n+ suspended: %t\n", !suspend, suspend),
				Precondition: precondition(state),
			},
			apply: result(summary, after, &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"namespace": ns, "name": name}}, action, body),
		}, nil

	case toolStopWorkflow, toolTerminateWorkflow:
		if !running || wf.Spec.Shutdown != "" {
			return nil, refuse("%s is %s and has nothing to stop", label, orUnknown(wf.Status.Phase))
		}
		action, summary := "stop", fmt.Sprintf("Stop %s; its exit handlers still run", label)
		var warnings []string
		if req.Tool == toolTerminateWorkflow {
			action, summary = "terminate", fmt.Sprintf("Terminate %s without running its exit handlers", label)
			warnings = []string{"exit handlers do not run, so any cleanup they do is skipped"}
		}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindWorkflow, Summary: summary,
				Before: raw(before), After: raw(map[string]any{"phase": "Failed"}),
				Precondition: precondition(state), Warnings: warnings,
			},
			apply: result(summary, nil, nil, action, body),
		}, nil

	case toolResubmitWorkflow:
		if wf.Status.Phase != "Failed" && wf.Status.Phase != "Error" {
			return nil, refuse("%s is %s; only a failed workflow is resubmitted", label, orUnknown(wf.Status.Phase))
		}
		again, err := c.listWorkflows(ctx, ns, labelResubmittedFrom+"="+name, 1)
		if err != nil {
			return nil, fmt.Errorf("checking whether %s was resubmitted: %w", label, err)
		}
		if len(again) > 0 {
			return nil, refuse("%s was already resubmitted as %s", label, again[0].Metadata.Name)
		}
		state["finished_at"] = wf.Status.FinishedAt
		summary := fmt.Sprintf("Start a new workflow with the spec and parameters of failed %s", label)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindWorkflow, Summary: summary,
				Before: raw(before), After: raw(map[string]any{"resubmitted": true}),
				Precondition: precondition(state),
			},
			apply: result(summary, nil, nil, "resubmit", map[string]any{"namespace": ns, "name": name, "memoized": false}),
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *toolEngine) planCron(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, name := req.StringParam("namespace"), req.StringParam("name")
	key := ns + "/" + name
	if !slices.Contains(e.config.Tools.CronWorkflows, key) {
		return nil, outOfScope("tools.cron_workflows does not allow %s", key)
	}
	c, err := e.workflows()
	if err != nil {
		return nil, err
	}
	cw, err := c.getCronWorkflow(ctx, ns, name)
	if err != nil {
		return nil, fmt.Errorf("reading cron workflow %s: %w", key, err)
	}
	suspend := req.Tool == toolSuspendCronWorkflow
	label := "cron workflow " + key
	if cw.Spec.Suspend == suspend {
		word := "running"
		if suspend {
			word = "suspended"
		}
		return nil, refuse("%s is already %s", label, word)
	}
	action, undo, summary := "suspend", toolResumeCronWorkflow, fmt.Sprintf("Suspend %s so its schedule starts no workflows", label)
	var warnings []string
	if !suspend {
		action, undo, summary = "resume", toolSuspendCronWorkflow, fmt.Sprintf("Resume the schedule of %s", label)
		warnings = []string{"a run missed while suspended may start straight away if the cron workflow's starting deadline allows it"}
	}
	target := "cronworkflow/" + key
	before, after := map[string]any{"suspended": cw.Spec.Suspend}, map[string]any{"suspended": suspend}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindCronWorkflow, Summary: summary,
			Before: raw(before), After: raw(after),
			Diff:         fmt.Sprintf("- suspended: %t\n+ suspended: %t\n", cw.Spec.Suspend, suspend),
			Precondition: precondition(map[string]any{"uid": cw.Metadata.UID, "suspend": cw.Spec.Suspend}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			updated, err := c.cronAction(ctx, ns, name, action)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", action, label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindCronWorkflow, Summary: summary,
				Before: raw(before), After: raw(map[string]any{"suspended": updated.Spec.Suspend}),
				Undo:     &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"namespace": ns, "name": name}},
				Warnings: warnings,
			}, nil
		},
	}, nil
}

// appAllowed reports whether tools.applications names an application, by name or as namespace/name.
func (e *toolEngine) appAllowed(name, appNamespace, actualNamespace string) bool {
	for _, k := range e.config.Tools.Applications {
		ns, n, found := strings.Cut(k, "/")
		if !found && k == name {
			return true
		}
		if found && n == name && (ns == appNamespace || ns == actualNamespace) {
			return true
		}
	}
	return false
}

// readableApp keeps reads to the configured projects, when they are limited.
func (e *toolEngine) readableApp(app *application) error {
	if len(e.config.Projects) > 0 && !slices.Contains(e.config.Projects, app.Spec.Project) {
		return outOfScope("application %s is in project %s, which is not in the configured projects", app.Metadata.Name, app.Spec.Project)
	}
	return nil
}

func sourceSummary(a *application) []map[string]string {
	var out []map[string]string
	for _, s := range a.sources() {
		out = append(out, map[string]string{"repo_url": cleanAddress(s.RepoURL, true), "path": s.Path, "chart": s.Chart, "target_revision": s.TargetRevision})
	}
	return out
}

func (e *toolEngine) planApplication(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name, appNs := req.StringParam("application"), req.StringParam("app_namespace")
	c, err := e.argoCD()
	if err != nil {
		return nil, err
	}
	app, err := c.getApplication(ctx, name, appNs, "")
	if err != nil {
		return nil, fmt.Errorf("reading Argo CD application %s: %w", name, err)
	}
	if !e.appAllowed(name, appNs, app.Metadata.Namespace) {
		return nil, outOfScope("tools.applications does not allow %s", name)
	}
	if err := e.readableApp(app); err != nil {
		return nil, err
	}
	label := "Argo CD application " + name
	target := "application/" + app.Metadata.Namespace + "/" + name
	before := map[string]any{"sync_status": app.Status.Sync.Status, "health": app.Status.Health.Status, "revision": app.Status.Sync.Revision}

	if req.Tool == toolRefreshApplication {
		summary := fmt.Sprintf("Compare %s with Git again now", label)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindApplication, Summary: summary,
				Before: raw(before), Precondition: precondition(map[string]any{"uid": app.Metadata.UID}),
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				updated, err := c.getApplication(ctx, name, appNs, "normal")
				if err != nil {
					return nil, fmt.Errorf("refreshing %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindApplication, Summary: summary, Before: raw(before),
					After: raw(map[string]any{"sync_status": updated.Status.Sync.Status, "health": updated.Status.Health.Status, "revision": updated.Status.Sync.Revision}),
				}, nil
			},
		}, nil
	}

	if app.operationRunning() {
		return nil, refuse("%s has an operation running; wait for it to finish", label)
	}
	srcs := sourceSummary(app)
	revisions := make([]string, 0, len(srcs))
	for _, s := range srcs {
		revisions = append(revisions, orDefault(s["target_revision"], "HEAD"))
	}
	state := map[string]any{
		"uid": app.Metadata.UID, "sources": srcs, "destination": app.Spec.Destination,
		"sync_status": app.Status.Sync.Status, "revision": app.Status.Sync.Revision, "revisions": app.Status.Sync.Revisions,
	}
	summary := fmt.Sprintf("Sync %s to its target revision %s, without pruning", label, strings.Join(revisions, ", "))
	var warnings []string
	if app.Status.Sync.Status == "Synced" {
		warnings = append(warnings, "the application is already synced, so the sync re-applies the same manifests")
	}
	if app.autoSync() {
		warnings = append(warnings, "the application syncs automatically as well")
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindApplication, Summary: summary,
			Before: raw(before), After: raw(map[string]any{"sync_status": "Synced", "target_revision": revisions}),
			Precondition: precondition(state), Warnings: warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			updated, err := c.syncApplication(ctx, name, appNs)
			if err != nil {
				return nil, fmt.Errorf("syncing %s: %w", label, err)
			}
			after := map[string]any{"target_revision": revisions}
			if op := updated.Status.OperationState; op != nil {
				after["operation"] = op.Phase
			}
			return &pluginsdk.ToolResult{Target: target, TargetKind: kindApplication, Summary: summary, Before: raw(before), After: raw(after), Warnings: warnings}, nil
		},
	}, nil
}

func (e *toolEngine) readWorkflow(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ns, name := req.StringParam("namespace"), req.StringParam("name")
	if err := e.readableNamespace(ns); err != nil {
		return nil, err
	}
	c, err := e.workflows()
	if err != nil {
		return nil, err
	}
	wf, err := c.getWorkflow(ctx, ns, name)
	if err != nil {
		return nil, fmt.Errorf("reading workflow %s/%s: %w", ns, name, err)
	}
	var failed []map[string]string
	for _, id := range sortedKeys(wf.Status.Nodes) {
		n := wf.Status.Nodes[id]
		if (n.Phase == "Failed" || n.Phase == "Error") && n.Type != "DAG" && n.Type != "Steps" && n.Type != "StepGroup" && n.Type != "TaskGroup" {
			failed = append(failed, map[string]string{"name": n.DisplayName, "template": n.TemplateName, "phase": n.Phase, "message": n.Message, "finished_at": n.FinishedAt})
		}
	}
	sort.SliceStable(failed, func(i, j int) bool { return failed[i]["finished_at"] < failed[j]["finished_at"] })
	if len(failed) > maxFailedNodes {
		failed = failed[:maxFailedNodes]
	}
	out, err := jsonOutput(map[string]any{
		"namespace": ns, "name": name,
		"phase": wf.Status.Phase, "progress": wf.Status.Progress, "message": wf.Status.Message,
		"started_at": wf.Status.StartedAt, "finished_at": wf.Status.FinishedAt,
		"suspended": suspended(wf), "workflow_template": wf.Metadata.Labels[labelWorkflowTemplate],
		"cluster_workflow_template": wf.Metadata.Labels[labelClusterWorkflowTemplate], "cron_workflow": wf.Metadata.Labels[labelCronWorkflow],
		"failed_steps": nonNil(failed),
	})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "workflow/" + ns + "/" + name, TargetKind: kindWorkflow,
		Summary: fmt.Sprintf("Status of workflow %s/%s", ns, name), Output: out,
		// Messages come from the workflow's own containers.
		Untrusted: true,
	}, nil
}

func listLimit(req pluginsdk.ToolRequest) int {
	if n, ok := req.IntParam("limit"); ok {
		return int(n)
	}
	return defaultListLimit
}

// recentWorkflowScan is how many workflows are read to find a template's newest ones, since the API does not sort by time.
const recentWorkflowScan = 200

func (e *toolEngine) readTemplateRuns(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ns, name, cluster := req.StringParam("namespace"), req.StringParam("template"), req.BoolParam("cluster_scope")
	if err := e.readableNamespace(ns); err != nil {
		return nil, err
	}
	c, err := e.workflows()
	if err != nil {
		return nil, err
	}
	label := labelWorkflowTemplate
	if cluster {
		label = labelClusterWorkflowTemplate
	}
	wfs, err := c.listWorkflows(ctx, ns, label+"="+name, recentWorkflowScan)
	if err != nil {
		return nil, fmt.Errorf("listing workflows of template %s: %w", name, err)
	}
	sort.SliceStable(wfs, func(i, j int) bool {
		if wfs[i].Metadata.CreationTimestamp != wfs[j].Metadata.CreationTimestamp {
			return wfs[i].Metadata.CreationTimestamp > wfs[j].Metadata.CreationTimestamp
		}
		return wfs[i].Metadata.Name > wfs[j].Metadata.Name
	})
	limit := listLimit(req)
	if len(wfs) > limit {
		wfs = wfs[:limit]
	}
	runs := make([]map[string]string, 0, len(wfs))
	for _, wf := range wfs {
		runs = append(runs, map[string]string{"name": wf.Metadata.Name, "phase": wf.Status.Phase, "started_at": wf.Status.StartedAt, "finished_at": wf.Status.FinishedAt, "message": wf.Status.Message})
	}
	key := templateKey(ns, name, cluster)
	out, err := jsonOutput(map[string]any{"template": key, "namespace": ns, "workflows": runs})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "workflowtemplate/" + key, TargetKind: kindWorkflowTemplate,
		Summary: fmt.Sprintf("Last %d workflows of template %s", len(runs), key), Output: out, Untrusted: true,
	}, nil
}

func (e *toolEngine) readApp(ctx context.Context, req pluginsdk.ToolRequest) (*application, error) {
	name, appNs := req.StringParam("application"), req.StringParam("app_namespace")
	c, err := e.argoCD()
	if err != nil {
		return nil, err
	}
	app, err := c.getApplication(ctx, name, appNs, "")
	if err != nil {
		return nil, fmt.Errorf("reading Argo CD application %s: %w", name, err)
	}
	if err := e.readableApp(app); err != nil {
		return nil, err
	}
	return app, nil
}

func (e *toolEngine) readApplication(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	app, err := e.readApp(ctx, req)
	if err != nil {
		return nil, err
	}
	var unhealthy []map[string]string
	for _, r := range app.Status.Resources {
		health := ""
		if r.Health != nil {
			health = r.Health.Status
		}
		if r.Status == "Synced" && (health == "" || health == "Healthy") {
			continue
		}
		entry := map[string]string{"kind": r.Kind, "namespace": r.Namespace, "name": r.Name, "sync_status": r.Status, "health": health}
		if r.Health != nil && r.Health.Message != "" {
			entry["message"] = r.Health.Message
		}
		unhealthy = append(unhealthy, entry)
		if len(unhealthy) == maxResourcesShown {
			break
		}
	}
	conditions := make([]map[string]string, 0, len(app.Status.Conditions))
	for _, cnd := range app.Status.Conditions {
		conditions = append(conditions, map[string]string{"type": cnd.Type, "message": cnd.Message})
	}
	result := map[string]any{
		"application": app.Metadata.Name, "namespace": app.Metadata.Namespace, "project": app.Spec.Project,
		"sync_status": app.Status.Sync.Status, "revision": app.Status.Sync.Revision,
		"health": app.Status.Health.Status, "health_message": app.Status.Health.Message,
		"reconciled_at": app.Status.ReconciledAt, "sources": sourceSummary(app),
		"conditions": conditions, "resources_needing_attention": nonNil(unhealthy),
	}
	if op := app.Status.OperationState; op != nil {
		result["operation"] = map[string]string{"phase": op.Phase, "message": op.Message, "started_at": op.StartedAt, "finished_at": op.FinishedAt}
	}
	out, err := jsonOutput(result)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "application/" + app.Metadata.Namespace + "/" + app.Metadata.Name, TargetKind: kindApplication,
		Summary: fmt.Sprintf("Status of Argo CD application %s", app.Metadata.Name), Output: out,
		// Health messages come from the cluster's objects.
		Untrusted: true,
	}, nil
}

func (e *toolEngine) readHistory(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	app, err := e.readApp(ctx, req)
	if err != nil {
		return nil, err
	}
	history := slices.Clone(app.Status.History)
	sort.SliceStable(history, func(i, j int) bool { return history[i].ID > history[j].ID })
	if limit := listLimit(req); len(history) > limit {
		history = history[:limit]
	}
	entries := make([]map[string]any, 0, len(history))
	for _, h := range history {
		entry := map[string]any{"id": h.ID, "deployed_at": h.DeployedAt, "deploy_started_at": h.DeployStartedAt}
		if h.Revision != "" {
			entry["revision"] = h.Revision
		}
		if len(h.Revisions) > 0 {
			entry["revisions"] = h.Revisions
		}
		if h.InitiatedBy != nil {
			entry["initiated_by"] = h.InitiatedBy.Username
			entry["automated"] = h.InitiatedBy.Automated
		}
		entries = append(entries, entry)
	}
	out, err := jsonOutput(map[string]any{"application": app.Metadata.Name, "namespace": app.Metadata.Namespace, "history": entries})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "application/" + app.Metadata.Namespace + "/" + app.Metadata.Name, TargetKind: kindApplication,
		Summary: fmt.Sprintf("Last %d deployments of Argo CD application %s", len(entries), app.Metadata.Name), Output: out,
		Untrusted: true,
	}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func orUnknown(phase string) string { return orDefault(phase, "in an unknown phase") }
