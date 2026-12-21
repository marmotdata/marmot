package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The pipeline tools read a pipeline, start one on a branch or tag and
// cancel one. The writes act only in the projects of tools.projects and on
// the refs of tools.pipeline_refs, since a pipeline can deploy with the
// project's CI/CD variables.

const (
	// maxVariablesJSON bounds trigger_pipeline's variables parameter.
	maxVariablesJSON = 8 << 10
	// maxVariables bounds how many variables one pipeline is given.
	maxVariables = 50
	// maxPipelineJobs bounds the jobs get_pipeline returns.
	maxPipelineJobs = 50
)

// unfinished are the pipeline statuses cancel_pipeline acts on.
var unfinished = []string{"created", "waiting_for_resource", "preparing", "waiting_for_callback", "pending", "running", "scheduled"}

type pipeline struct {
	ID         int64  `json:"id"`
	IID        int64  `json:"iid"`
	ProjectID  int64  `json:"project_id"`
	Name       string `json:"name"`
	Ref        string `json:"ref"`
	Tag        bool   `json:"tag"`
	SHA        string `json:"sha"`
	Status     string `json:"status"`
	Source     string `json:"source"`
	WebURL     string `json:"web_url"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	Duration   *int64 `json:"duration"`
}

type pipelineJob struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Stage         string `json:"stage"`
	Status        string `json:"status"`
	FailureReason string `json:"failure_reason"`
	AllowFailure  bool   `json:"allow_failure"`
	WebURL        string `json:"web_url"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at"`
}

// pipelineSummary is a pipeline as get_pipeline returns it.
type pipelineSummary struct {
	ID         int64  `json:"id"`
	IID        int64  `json:"iid"`
	Name       string `json:"name,omitempty"`
	Ref        string `json:"ref"`
	SHA        string `json:"sha"`
	Status     string `json:"status"`
	Source     string `json:"source"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Duration   *int64 `json:"duration_seconds,omitempty"`
	URL        string `json:"url"`
}

type jobSummary struct {
	Name          string `json:"name"`
	Stage         string `json:"stage"`
	Status        string `json:"status"`
	FailureReason string `json:"failure_reason,omitempty"`
	AllowFailure  bool   `json:"allow_failure,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	FinishedAt    string `json:"finished_at,omitempty"`
	URL           string `json:"url"`
}

type pipelineDetail struct {
	pipelineSummary
	Jobs []jobSummary `json:"jobs"`
}

func untrusted(s string) string { return capText(oneLine(s), maxTitle) }

func summarizePipeline(pl *pipeline) pipelineSummary {
	return pipelineSummary{
		ID: pl.ID, IID: pl.IID, Name: untrusted(pl.Name), Ref: untrusted(pl.Ref), SHA: pl.SHA, Status: pl.Status, Source: pl.Source,
		CreatedAt: pl.CreatedAt, UpdatedAt: pl.UpdatedAt, StartedAt: pl.StartedAt, FinishedAt: pl.FinishedAt, Duration: pl.Duration, URL: pl.WebURL,
	}
}

func (e *engine) getPipeline(ctx context.Context, p *project, id int64) (*pipeline, error) {
	var pl pipeline
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/pipelines/"+strconv.FormatInt(id, 10), nil, nil, &pl); err != nil {
		return nil, fmt.Errorf("reading pipeline %d of %s: %w", id, p.PathWithNamespace, err)
	}
	return &pl, nil
}

func (e *engine) getPipelineDetail(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*pipelineDetail, error) {
	id, _ := req.IntParam("pipeline_id")
	pl, err := e.getPipeline(ctx, p, id)
	if err != nil {
		return nil, err
	}
	var jobs []pipelineJob
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/pipelines/"+strconv.FormatInt(id, 10)+"/jobs",
		url.Values{"per_page": {strconv.Itoa(maxPipelineJobs)}}, nil, &jobs); err != nil {
		return nil, fmt.Errorf("listing the jobs of pipeline %d: %w", id, err)
	}
	out := &pipelineDetail{pipelineSummary: summarizePipeline(pl), Jobs: []jobSummary{}}
	for _, j := range jobs {
		if len(out.Jobs) == maxPipelineJobs {
			break
		}
		out.Jobs = append(out.Jobs, jobSummary{
			Name: untrusted(j.Name), Stage: untrusted(j.Stage), Status: j.Status, FailureReason: j.FailureReason, AllowFailure: j.AllowFailure,
			StartedAt: j.StartedAt, FinishedAt: j.FinishedAt, URL: j.WebURL,
		})
	}
	return out, nil
}

// allowedRef refuses a ref the runner's tools.pipeline_refs does not list.
func (e *engine) allowedRef(ref, what string) error {
	if len(e.config.Tools.PipelineRefs) == 0 {
		return fmt.Errorf("%s is %w: no ref is allowed in tools.pipeline_refs", what, ErrOutOfScope)
	}
	if !slices.Contains(e.config.Tools.PipelineRefs, ref) {
		return fmt.Errorf("%s is %w: its ref %q is not in tools.pipeline_refs", what, ErrOutOfScope, ref)
	}
	return nil
}

// checkVariables parses variables, a JSON object of scalars, and holds it
// to tools.pipeline_variables, returning the values as GitLab takes them:
// strings.
func (e *engine) checkVariables(raw string) (map[string]string, error) {
	given := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&given); err != nil {
			return nil, fmt.Errorf("variables is not a JSON object: %w", err)
		}
		if dec.More() {
			return nil, fmt.Errorf("variables holds more than one JSON object")
		}
	}
	if len(given) > maxVariables {
		return nil, fmt.Errorf("%d variables is above the limit of %d", len(given), maxVariables)
	}
	out := make(map[string]string, len(given))
	for k, v := range given {
		if !variableNamePattern.MatchString(k) {
			return nil, fmt.Errorf("%q is not a CI/CD variable name", k)
		}
		if !slices.Contains(e.config.Tools.PipelineVariables, k) {
			return nil, fmt.Errorf("variable %s is %w: it is not in tools.pipeline_variables", k, ErrOutOfScope)
		}
		switch x := v.(type) {
		case string:
			out[k] = x
		case bool:
			out[k] = strconv.FormatBool(x)
		case json.Number:
			out[k] = x.String()
		default:
			return nil, fmt.Errorf("variable %s must be a string, a number or a boolean", k)
		}
	}
	return out, nil
}

// refHead resolves a branch, or else a tag, to the commit it points at.
func (e *engine) refHead(ctx context.Context, p *project, ref string) (string, string, error) {
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/repository/branches/"+url.PathEscape(ref), nil, nil, &b)
	if err == nil {
		return "branch", b.Commit.ID, nil
	}
	if !isNotFound(err) {
		return "", "", fmt.Errorf("reading branch %s: %w", ref, err)
	}
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/repository/tags/"+url.PathEscape(ref), nil, nil, &b); err != nil {
		return "", "", fmt.Errorf("reading %s as a branch or tag of %s: %w", ref, p.PathWithNamespace, err)
	}
	return "tag", b.Commit.ID, nil
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func (e *engine) triggerPipeline(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	ref := req.StringParam("ref")
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s pipeline on %s", p.PathWithNamespace, ref)
	if err := e.allowedRef(ref, target); err != nil {
		return nil, err
	}
	vars, err := e.checkVariables(req.StringParam("variables"))
	if err != nil {
		return nil, err
	}
	kind, head, err := e.refHead(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)
	var diff bytes.Buffer
	fmt.Fprintf(&diff, "+ pipeline: %s %s at %s\n", kind, ref, shortSHA(head))
	payload := make([]map[string]string, 0, len(names))
	for _, k := range names {
		fmt.Fprintf(&diff, "+ variable %s: %s\n", k, strconv.Quote(vars[k]))
		payload = append(payload, map[string]string{"key": k, "value": vars[k], "variable_type": "env_var"})
	}
	warnings := []string{"the pipeline runs with the project's CI/CD variables, and anything it deploys cannot be undone by Marmot"}
	if ref != p.DefaultBranch {
		warnings = append(warnings, fmt.Sprintf("the pipeline runs on %s, not the default branch %s", ref, p.DefaultBranch))
	}
	before := map[string]any{"ref": ref, "sha": head}
	return &prepared{
		target:  target,
		kind:    kindPipeline,
		summary: fmt.Sprintf("Start a pipeline on %s %s of %s at %s with %d variable(s)", kind, ref, p.PathWithNamespace, shortSHA(head), len(vars)),
		before:  before,
		after:   map[string]any{"ref": ref, "sha": head, "variables": vars},
		diff:    diff.String(),
		// A push to the ref changes what would run.
		precondition: kind + "@" + head,
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var pl pipeline
			if err := e.client.do(ctx, http.MethodPost, projectPath(p)+"/pipeline", nil, map[string]any{"ref": ref, "variables": payload}, &pl); err != nil {
				return nil, nil, fmt.Errorf("starting %s: %w", target, err)
			}
			return map[string]any{"pipeline_id": pl.ID, "ref": pl.Ref, "sha": pl.SHA, "status": pl.Status, "url": pl.WebURL}, nil, nil
		},
	}, nil
}

func (e *engine) cancelPipeline(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	id, _ := req.IntParam("pipeline_id")
	target := fmt.Sprintf("%s pipeline %d", p.PathWithNamespace, id)
	if len(e.config.Tools.PipelineRefs) == 0 {
		return nil, e.allowedRef("", target)
	}
	pl, err := e.getPipeline(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if err := e.allowedRef(pl.Ref, target); err != nil {
		return nil, err
	}
	if !slices.Contains(unfinished, pl.Status) {
		return nil, fmt.Errorf("%s is %s; only a pipeline that has not finished can be cancelled", target, pl.Status)
	}
	state := func(status string) map[string]any {
		return map[string]any{"pipeline_id": pl.ID, "ref": pl.Ref, "sha": pl.SHA, "status": status}
	}
	return &prepared{
		target:       target,
		kind:         kindPipeline,
		summary:      fmt.Sprintf("Cancel %s (%s on %s)", target, pl.Status, pl.Ref),
		before:       state(pl.Status),
		after:        state("canceled"),
		diff:         fmt.Sprintf("- status: %s\n+ status: canceled\n", pl.Status),
		precondition: pl.Status + "@" + pl.UpdatedAt,
		warnings:     []string{"a cancelled pipeline cannot be resumed, and jobs it already ran stay done"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var done pipeline
			if err := e.client.do(ctx, http.MethodPost, projectPath(p)+"/pipelines/"+strconv.FormatInt(id, 10)+"/cancel", nil, nil, &done); err != nil {
				return nil, nil, fmt.Errorf("cancelling %s: %w", target, err)
			}
			return state(done.Status), nil, nil
		},
	}, nil
}
