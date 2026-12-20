package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"go.yaml.in/yaml/v3"
)

// The Actions tools look at workflow runs, rerun a failed run's failed jobs, cancel a run and start a workflow that declares workflow_dispatch. The writes act only in the repositories of tools.repos and on the workflow files of tools.workflows, since a run can deploy with the repository's secrets.

// Actions tool names.
const (
	toolListWorkflowRuns = "list_workflow_runs"
	toolGetWorkflowRun   = "get_workflow_run"
)

const (
	// maxListWorkflowRuns bounds list_workflow_runs.
	maxListWorkflowRuns = 50
	// maxRunJobs bounds the jobs get_workflow_run returns.
	maxRunJobs = 50
	// maxDispatchInputs is GitHub's limit on a workflow_dispatch's inputs.
	maxDispatchInputs = 25
	// maxDispatchInputsJSON bounds dispatch_workflow's inputs parameter.
	maxDispatchInputsJSON = 8 << 10
	// workflowsDir is where GitHub reads workflow files from.
	workflowsDir = ".github/workflows/"
)

var workflowFilePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}\.ya?ml$`)

var (
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "ID of the workflow run, the number after /actions/runs/ in its URL", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1,
	}
	workflowParam = pluginsdk.ToolParam{
		Name: "workflow", Description: "File name of the workflow under .github/workflows, such as ci.yml", Type: pluginsdk.ParamString, Required: true, MaxLength: 105, Pattern: `[A-Za-z0-9._-]+\.ya?ml`,
	}
)

func isActionsTool(tool string) bool {
	return tool == toolListWorkflowRuns || tool == toolGetWorkflowRun || isActionsWrite(tool)
}

func isActionsWrite(tool string) bool {
	return tool == toolRerunFailedJobs || tool == toolCancelWorkflowRun || tool == toolDispatchWorkflow
}

func actionsReadSpecs() []pluginsdk.ToolSpec {
	optionalWorkflow := workflowParam
	optionalWorkflow.Required = false
	optionalWorkflow.Description = "Only runs of this workflow, by its file name under .github/workflows such as ci.yml. Defaults to every workflow"
	return []pluginsdk.ToolSpec{
		{
			Name:        toolListWorkflowRuns,
			Version:     1,
			Title:       "List workflow runs",
			Description: "Returns a repository's most recent GitHub Actions workflow runs, at most 50, newest first, with their workflow file, branch, head commit, event, status, conclusion and attempt. Run titles come from commit messages and pull request titles, so they are marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowRun},
			Params: []pluginsdk.ToolParam{
				repoParam,
				optionalWorkflow,
				{Name: "branch", Description: "Only runs on this branch. Defaults to every branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "status", Description: "Only runs with this status or conclusion. Defaults to every run", Type: pluginsdk.ParamEnum, Enum: []string{"queued", "in_progress", "completed", "success", "failure", "cancelled", "timed_out"}},
				{Name: "limit", Description: "How many runs to return", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxListWorkflowRuns},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolGetWorkflowRun,
			Version:     1,
			Title:       "Read a workflow run",
			Description: "Returns one GitHub Actions workflow run with the jobs of its latest attempt, at most 50, each with its status, conclusion and the steps that failed. Logs are not read. Job, step and run names come from the workflow file and commit messages, so they are marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindWorkflowRun},
			Params:      []pluginsdk.ToolParam{repoParam, runIDParam},
			// Read only: it never reruns or cancels anything.
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

func actionsWriteSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolRerunFailedJobs,
			Version: 1,
			Title:   "Rerun a workflow run's failed jobs",
			Description: "Starts a new attempt of a completed workflow run that failed, timed out or was cancelled, rerunning only its failed and cancelled jobs and the jobs that depend on them. The workflow file must be in the runner's tools.workflows. " +
				"The jobs run again with the repository's secrets, so whatever they deploy is deployed again; it cannot be undone.",
			Targets:       []pluginsdk.TargetKind{kindWorkflowRun},
			Params:        []pluginsdk.ToolParam{repoParam, runIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:    toolCancelWorkflowRun,
			Version: 1,
			Title:   "Cancel a workflow run",
			Description: "Cancels a queued, waiting or in-progress workflow run. The workflow file must be in the runner's tools.workflows. " +
				"A cancelled run cannot be resumed, and steps already done stay done; rerunning it starts its jobs again from the beginning.",
			Targets:       []pluginsdk.TargetKind{kindWorkflowRun},
			Params:        []pluginsdk.ToolParam{repoParam, runIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:    toolDispatchWorkflow,
			Version: 1,
			Title:   "Start a workflow",
			Description: "Starts a workflow that declares workflow_dispatch on a branch, with inputs checked against the inputs the workflow file declares on that branch: undeclared inputs, missing required ones, a choice not in its options and booleans or numbers that are not one are refused. " +
				"The workflow file must be in the runner's tools.workflows. The run has the repository's secrets, so whatever it deploys cannot be undone.",
			Targets: []pluginsdk.TargetKind{kindWorkflow},
			Params: []pluginsdk.ToolParam{
				repoParam,
				workflowParam,
				{Name: "branch", Description: "Branch to run the workflow on, and to read its file from. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "inputs", Description: `Inputs as a JSON object of strings, numbers and booleans, such as {"environment": "staging", "dry_run": true}. Defaults to none, which leaves every input at its default`, Type: pluginsdk.ParamString, MaxLength: maxDispatchInputsJSON},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
	}
}

type workflowRun struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	Path         string    `json:"path"`
	RunNumber    int64     `json:"run_number"`
	RunAttempt   int64     `json:"run_attempt"`
	Event        string    `json:"event"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"`
	DisplayTitle string    `json:"display_title"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type workflowRunPage struct {
	WorkflowRuns []workflowRun `json:"workflow_runs"`
}

type workflowJob struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	HTMLURL     string     `json:"html_url"`
	Steps       []struct {
		Name       string `json:"name"`
		Number     int    `json:"number"`
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

type workflowInfo struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}

// workflowFile is the file name of a run's workflow under .github/workflows, or "" for a workflow GitHub runs from elsewhere, such as code scanning's.
func workflowFile(path string) string {
	if i := strings.Index(path, "@"); i >= 0 {
		path = path[:i]
	}
	name, ok := strings.CutPrefix(path, workflowsDir)
	if !ok || strings.Contains(name, "/") {
		return ""
	}
	return name
}

// runSummary is one run as the reads return it.
type runSummary struct {
	ID         int64  `json:"id"`
	Workflow   string `json:"workflow"`
	Name       string `json:"name"`
	Title      string `json:"title"`
	RunNumber  int64  `json:"run_number"`
	RunAttempt int64  `json:"run_attempt"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	Branch     string `json:"branch"`
	HeadSHA    string `json:"head_sha"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	URL        string `json:"url"`
}

func summarizeRun(run *workflowRun) runSummary {
	return runSummary{
		ID: run.ID, Workflow: run.Path, Name: capText(stripControl(run.Name), maxTitle), Title: capText(stripControl(run.DisplayTitle), maxTitle),
		RunNumber: run.RunNumber, RunAttempt: run.RunAttempt, Event: run.Event, Status: run.Status, Conclusion: run.Conclusion,
		Branch: run.HeadBranch, HeadSHA: run.HeadSHA, CreatedAt: run.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: run.UpdatedAt.UTC().Format(time.RFC3339), URL: run.HTMLURL,
	}
}

type workflowRunList struct {
	Runs []runSummary `json:"runs"`
}

func (e *engine) listWorkflowRuns(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*workflowRunList, error) {
	limit, _ := req.IntParam("limit")
	path := repoPath(e.config.Owner, r.Name) + "/actions/runs"
	if wf := req.StringParam("workflow"); wf != "" {
		if !workflowFilePattern.MatchString(wf) {
			return nil, fmt.Errorf("%q is not a workflow file name such as ci.yml", wf)
		}
		path = repoPath(e.config.Owner, r.Name) + "/actions/workflows/" + url.PathEscape(wf) + "/runs"
	}
	query := url.Values{"per_page": {strconv.FormatInt(limit, 10)}}
	if b := req.StringParam("branch"); b != "" {
		if err := checkRef(b); err != nil {
			return nil, err
		}
		query.Set("branch", b)
	}
	if s := req.StringParam("status"); s != "" {
		query.Set("status", s)
	}
	var page workflowRunPage
	if err := e.client.do(ctx, "GET", path, query, nil, &page); err != nil {
		return nil, fmt.Errorf("listing the workflow runs of %s: %w", r.FullName, err)
	}
	out := &workflowRunList{Runs: []runSummary{}}
	for i := range page.WorkflowRuns {
		if int64(len(out.Runs)) == limit {
			break
		}
		out.Runs = append(out.Runs, summarizeRun(&page.WorkflowRuns[i]))
	}
	return out, nil
}

type jobSummary struct {
	Name        string       `json:"name"`
	Status      string       `json:"status"`
	Conclusion  string       `json:"conclusion,omitempty"`
	StartedAt   string       `json:"started_at,omitempty"`
	CompletedAt string       `json:"completed_at,omitempty"`
	URL         string       `json:"url"`
	FailedSteps []stepResult `json:"failed_steps,omitempty"`
}

type stepResult struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

type workflowRunDetail struct {
	runSummary
	Jobs      []jobSummary `json:"jobs"`
	TotalJobs int          `json:"total_jobs"`
}

func formatTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (e *engine) getRun(ctx context.Context, r *repository, id int64) (*workflowRun, error) {
	var run workflowRun
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/actions/runs/"+strconv.FormatInt(id, 10), nil, nil, &run); err != nil {
		return nil, fmt.Errorf("reading workflow run %d of %s: %w", id, r.FullName, err)
	}
	return &run, nil
}

func (e *engine) getWorkflowRunDetail(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*workflowRunDetail, error) {
	id, _ := req.IntParam("run_id")
	run, err := e.getRun(ctx, r, id)
	if err != nil {
		return nil, err
	}
	var page struct {
		TotalCount int           `json:"total_count"`
		Jobs       []workflowJob `json:"jobs"`
	}
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/actions/runs/"+strconv.FormatInt(id, 10)+"/jobs",
		url.Values{"filter": {"latest"}, "per_page": {strconv.Itoa(maxRunJobs)}}, nil, &page); err != nil {
		return nil, fmt.Errorf("listing the jobs of workflow run %d: %w", id, err)
	}
	out := &workflowRunDetail{runSummary: summarizeRun(run), Jobs: []jobSummary{}, TotalJobs: max(page.TotalCount, len(page.Jobs))}
	for _, j := range page.Jobs {
		if len(out.Jobs) == maxRunJobs {
			break
		}
		js := jobSummary{Name: capText(stripControl(j.Name), maxTitle), Status: j.Status, Conclusion: j.Conclusion,
			StartedAt: formatTime(j.StartedAt), CompletedAt: formatTime(j.CompletedAt), URL: j.HTMLURL}
		for _, s := range j.Steps {
			if s.Conclusion == "failure" || s.Conclusion == "timed_out" || s.Conclusion == "cancelled" {
				js.FailedSteps = append(js.FailedSteps, stepResult{Number: s.Number, Name: capText(stripControl(s.Name), maxTitle), Conclusion: s.Conclusion})
			}
		}
		out.Jobs = append(out.Jobs, js)
	}
	return out, nil
}

// allowedWorkflow refuses a workflow file the runner's tools.workflows does not list.
func (e *engine) allowedWorkflow(file, what string) error {
	if len(e.config.Tools.Workflows) == 0 {
		return fmt.Errorf("%s is %w: no workflow is allowed in tools.workflows", what, ErrOutOfScope)
	}
	if file == "" || !slices.Contains(e.config.Tools.Workflows, file) {
		return fmt.Errorf("%s is %w: its workflow %q is not in tools.workflows", what, ErrOutOfScope, file)
	}
	return nil
}

// runPrecondition changes with any new attempt or status of a run.
func runPrecondition(run *workflowRun) string {
	return fmt.Sprintf("attempt%d:%s:%s@%s", run.RunAttempt, run.Status, run.Conclusion, run.UpdatedAt.UTC().Format(time.RFC3339))
}

// runForWrite reads the run a write names and holds it to tools.workflows.
func (e *engine) runForWrite(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*workflowRun, string, error) {
	id, _ := req.IntParam("run_id")
	target := fmt.Sprintf("%s/%s run %d", e.config.Owner, r.Name, id)
	if len(e.config.Tools.Workflows) == 0 {
		return nil, "", e.allowedWorkflow("", target)
	}
	run, err := e.getRun(ctx, r, id)
	if err != nil {
		return nil, "", err
	}
	if err := e.allowedWorkflow(workflowFile(run.Path), target); err != nil {
		return nil, "", err
	}
	return run, target, nil
}

func runState(run *workflowRun) map[string]any {
	return map[string]any{"run_id": run.ID, "workflow": run.Path, "run_attempt": run.RunAttempt, "status": run.Status, "conclusion": run.Conclusion, "branch": run.HeadBranch, "head_sha": run.HeadSHA}
}

func (e *engine) rerunFailedJobs(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	run, target, err := e.runForWrite(ctx, r, req)
	if err != nil {
		return nil, err
	}
	if run.Status != "completed" {
		return nil, fmt.Errorf("%s is %s; only a completed run can be rerun", target, run.Status)
	}
	if run.Conclusion != "failure" && run.Conclusion != "timed_out" && run.Conclusion != "cancelled" {
		return nil, fmt.Errorf("%s ended %s, so it has no failed jobs to rerun", target, run.Conclusion)
	}
	before := runState(run)
	after := runState(run)
	after["run_attempt"], after["status"], after["conclusion"] = run.RunAttempt+1, "queued", ""
	return &prepared{
		target:       target,
		kind:         kindWorkflowRun,
		summary:      fmt.Sprintf("Rerun the failed jobs of %s (%s, attempt %d, %s on %s)", target, run.Path, run.RunAttempt, run.Conclusion, run.HeadBranch),
		before:       before,
		after:        after,
		diff:         fmt.Sprintf("- attempt %d: %s\n+ attempt %d: queued\n", run.RunAttempt, run.Conclusion, run.RunAttempt+1),
		precondition: runPrecondition(run),
		warnings:     []string{"the jobs run again with the repository's secrets, and anything they deploy is deployed again"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/actions/runs/"+strconv.FormatInt(run.ID, 10)+"/rerun-failed-jobs", nil, nil, nil); err != nil {
				return nil, nil, fmt.Errorf("rerunning the failed jobs of %s: %w", target, err)
			}
			return after, nil, nil
		},
	}, nil
}

func (e *engine) cancelWorkflowRun(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	run, target, err := e.runForWrite(ctx, r, req)
	if err != nil {
		return nil, err
	}
	switch run.Status {
	case "queued", "in_progress", "waiting", "requested", "pending":
	default:
		return nil, fmt.Errorf("%s is %s; only a queued, waiting or in-progress run can be cancelled", target, run.Status)
	}
	before := runState(run)
	after := runState(run)
	after["status"], after["conclusion"] = "completed", "cancelled"
	return &prepared{
		target:       target,
		kind:         kindWorkflowRun,
		summary:      fmt.Sprintf("Cancel %s (%s, attempt %d, %s on %s)", target, run.Path, run.RunAttempt, run.Status, run.HeadBranch),
		before:       before,
		after:        after,
		diff:         fmt.Sprintf("- status: %s\n+ status: cancelled\n", run.Status),
		precondition: runPrecondition(run),
		warnings:     []string{"a cancelled run cannot be resumed, and steps it already ran stay done"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/actions/runs/"+strconv.FormatInt(run.ID, 10)+"/cancel", nil, nil, nil); err != nil {
				return nil, nil, fmt.Errorf("cancelling %s: %w", target, err)
			}
			return after, nil, nil
		},
	}, nil
}

// dispatchInput is one input a workflow_dispatch declares.
type dispatchInput struct {
	Type     string   `yaml:"type"`
	Required bool     `yaml:"required"`
	Default  any      `yaml:"default"`
	Options  []string `yaml:"options"`
}

var errNoDispatch = errors.New("the workflow does not declare workflow_dispatch")

// dispatchInputs reads the inputs a workflow file's workflow_dispatch declares, refusing a file without one.
func dispatchInputs(content []byte) (map[string]dispatchInput, error) {
	var doc struct {
		On yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("reading the workflow file: %w", err)
	}
	on := &doc.On
	switch on.Kind {
	case yaml.ScalarNode:
		if on.Value == "workflow_dispatch" {
			return map[string]dispatchInput{}, nil
		}
	case yaml.SequenceNode:
		for _, n := range on.Content {
			if n.Kind == yaml.ScalarNode && n.Value == "workflow_dispatch" {
				return map[string]dispatchInput{}, nil
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			if on.Content[i].Value != "workflow_dispatch" {
				continue
			}
			var wd struct {
				Inputs map[string]dispatchInput `yaml:"inputs"`
			}
			if v := on.Content[i+1]; v.Kind == yaml.MappingNode {
				if err := v.Decode(&wd); err != nil {
					return nil, fmt.Errorf("reading the inputs of workflow_dispatch: %w", err)
				}
			}
			if wd.Inputs == nil {
				wd.Inputs = map[string]dispatchInput{}
			}
			return wd.Inputs, nil
		}
	}
	return nil, errNoDispatch
}

// checkDispatchInputs parses inputs, a JSON object of scalars, and checks it against what the workflow declares, returning the values as GitHub takes them: strings.
func checkDispatchInputs(raw string, declared map[string]dispatchInput) (map[string]string, error) {
	given := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&given); err != nil {
			return nil, fmt.Errorf("inputs is not a JSON object: %w", err)
		}
		if dec.More() {
			return nil, fmt.Errorf("inputs holds more than one JSON object")
		}
	}
	if len(given) > maxDispatchInputs {
		return nil, fmt.Errorf("%d inputs is above GitHub's limit of %d", len(given), maxDispatchInputs)
	}
	out := make(map[string]string, len(given))
	names := make([]string, 0, len(given))
	for k := range given {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		in, ok := declared[k]
		if !ok {
			return nil, fmt.Errorf("the workflow declares no input %q", k)
		}
		var s string
		switch v := given[k].(type) {
		case string:
			s = v
		case bool:
			s = strconv.FormatBool(v)
		case json.Number:
			s = v.String()
		default:
			return nil, fmt.Errorf("input %q must be a string, a number or a boolean", k)
		}
		switch in.Type {
		case "boolean":
			if s != "true" && s != "false" {
				return nil, fmt.Errorf("input %q is a boolean, not %q", k, s)
			}
		case "number":
			if _, err := strconv.ParseFloat(s, 64); err != nil {
				return nil, fmt.Errorf("input %q is a number, not %q", k, s)
			}
		case "choice":
			if !slices.Contains(in.Options, s) {
				return nil, fmt.Errorf("input %q must be one of %s, not %q", k, strings.Join(in.Options, ", "), s)
			}
		}
		out[k] = s
	}
	for k, in := range declared {
		if _, ok := out[k]; !ok && in.Required && in.Default == nil {
			return nil, fmt.Errorf("the workflow requires the input %q, which has no default", k)
		}
	}
	return out, nil
}

func (e *engine) dispatchWorkflow(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	file := req.StringParam("workflow")
	target := fmt.Sprintf("%s/%s %s%s", e.config.Owner, r.Name, workflowsDir, file)
	if !workflowFilePattern.MatchString(file) {
		return nil, fmt.Errorf("%q is not a workflow file name such as ci.yml", file)
	}
	if err := e.allowedWorkflow(file, target); err != nil {
		return nil, err
	}
	branch := req.StringParam("branch")
	if branch == "" {
		branch = r.DefaultBranch
	}
	if err := checkRef(branch); err != nil {
		return nil, err
	}
	repo := repoPath(e.config.Owner, r.Name)
	var wf workflowInfo
	if err := e.client.do(ctx, "GET", repo+"/actions/workflows/"+url.PathEscape(file), nil, nil, &wf); err != nil {
		return nil, fmt.Errorf("reading workflow %s: %w", file, err)
	}
	if wf.Path != workflowsDir+file {
		return nil, fmt.Errorf("%s is not a workflow file of %s", file, r.FullName)
	}
	if wf.State != "active" {
		return nil, fmt.Errorf("%s is %s, not active", target, wf.State)
	}
	var ref gitRef
	if err := e.client.do(ctx, "GET", repo+"/git/ref/heads/"+escapePath(branch), nil, nil, &ref); err != nil {
		return nil, fmt.Errorf("reading branch %s: %w", branch, err)
	}
	head := ref.Object.SHA
	var content contentFile
	if err := e.client.do(ctx, "GET", repo+"/contents/"+escapePath(wf.Path), url.Values{"ref": {head}}, nil, &content); err != nil {
		return nil, fmt.Errorf("reading %s at %s: %w", wf.Path, shortSHA(head), err)
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(content.Content, "\n", ""))
	if err != nil || content.Type != "file" {
		return nil, fmt.Errorf("reading %s at %s: not a file", wf.Path, shortSHA(head))
	}
	declared, err := dispatchInputs(data)
	if err != nil {
		return nil, fmt.Errorf("%s on %s: %w", target, branch, err)
	}
	inputs, err := checkDispatchInputs(req.StringParam("inputs"), declared)
	if err != nil {
		return nil, err
	}
	var diff bytes.Buffer
	fmt.Fprintf(&diff, "+ run: %s on %s at %s\n", wf.Path, branch, shortSHA(head))
	names := make([]string, 0, len(inputs))
	for k := range inputs {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&diff, "+ input %s: %s\n", k, strconv.Quote(inputs[k]))
	}
	warnings := []string{"the workflow runs with the repository's secrets, and anything it deploys cannot be undone by Marmot"}
	if branch != r.DefaultBranch {
		warnings = append(warnings, fmt.Sprintf("the workflow runs on %s, not the default branch %s", branch, r.DefaultBranch))
	}
	after := map[string]any{"workflow": wf.Path, "branch": branch, "head_sha": head, "inputs": inputs}
	return &prepared{
		target:  target,
		kind:    kindWorkflow,
		summary: fmt.Sprintf("Start %s on %s of %s at %s with %d input(s)", wf.Path, branch, r.FullName, shortSHA(head), len(inputs)),
		before:  map[string]any{"workflow": wf.Path, "branch": branch, "head_sha": head},
		after:   after,
		diff:    diff.String(),
		// A push to the branch, or a change to the workflow's state, changes what would run.
		precondition: wf.State + "@" + head,
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if err := e.client.do(ctx, "POST", repo+"/actions/workflows/"+url.PathEscape(file)+"/dispatches", nil, map[string]any{"ref": branch, "inputs": inputs}, nil); err != nil {
				return nil, nil, fmt.Errorf("starting %s: %w", target, err)
			}
			return after, nil, nil
		},
	}, nil
}
