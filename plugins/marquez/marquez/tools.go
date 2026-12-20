package marquez

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The plugin's tools only read: a job's recent runs and a dataset's version history. None changes anything in Marquez.

// Target kinds, for policy to scope tools by what they read.
const (
	kindJob     pluginsdk.TargetKind = "marquez/job"
	kindDataset pluginsdk.TargetKind = "marquez/dataset"
)

// Tool names.
const (
	toolJobRuns         = "list_job_runs"
	toolDatasetVersions = "list_dataset_versions"
)

const (
	defaultHistoryLimit = 10
	maxHistoryLimit     = 50
	// maxNameLength bounds a namespace, job or dataset name.
	maxNameLength = 1024
)

var (
	namespaceParam = pluginsdk.ToolParam{
		Name: "namespace", Description: "Marquez namespace, as the asset's namespace metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: maxNameLength,
	}
	limitParam = pluginsdk.ToolParam{
		Name: "limit", Description: "How many to return, newest first. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxHistoryLimit,
	}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolJobRuns, Version: 1,
			Title:       "Read a job's recent runs",
			Description: "Returns a Marquez job's most recent runs, newest first, with each run's state, start and end times, the dataset versions it read and wrote and its error message when it failed.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{namespaceParam, {
				Name: "job", Description: "Marquez job name, as the job asset's marquez_name metadata shows, or its job_name metadata when it has no marquez_name", Type: pluginsdk.ParamString,
				Required: true, MaxLength: maxNameLength,
			}, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolDatasetVersions, Version: 1,
			Title:       "Read a dataset's version history",
			Description: "Returns a Marquez dataset's most recent versions, newest first, with each version's schema, lifecycle state and the run that wrote it.",
			Targets:     []pluginsdk.TargetKind{kindDataset},
			Params: []pluginsdk.ToolParam{namespaceParam, {
				Name: "dataset", Description: "Marquez dataset name, as the asset's openlineage_name metadata shows", Type: pluginsdk.ParamString,
				Required: true, MaxLength: maxNameLength,
			}, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool refuses: every tool reads, and reads are executed directly.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Errorf(codes.InvalidArgument, "%s only reads: execute it directly", req.Tool)
}

// ExecuteTool runs a read.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newClientFor(ctx, config)
	limit := defaultHistoryLimit
	if n, ok := req.IntParam("limit"); ok {
		limit = int(n)
	}
	ns := req.StringParam("namespace")
	var result *pluginsdk.ToolResult
	switch req.Tool {
	case toolJobRuns:
		result, err = readRuns(ctx, c, ns, req.StringParam("job"), limit)
	case toolDatasetVersions:
		result, err = readVersions(ctx, c, ns, req.StringParam("dataset"), limit)
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unknown tool %q", req.Tool)
	}
	return result, wireError(err)
}

// errInvalidName is a name that cannot be a single path segment.
var errInvalidName = errors.New("invalid name")

// checkNames refuses the names . and .., which a server could read as a path step rather than a name.
func checkNames(names ...string) error {
	for _, n := range names {
		if n == "" || n == "." || n == ".." {
			return fmt.Errorf("%w: %q", errInvalidName, n)
		}
	}
	return nil
}

func readRuns(ctx context.Context, c *client, ns, jobName string, limit int) (*pluginsdk.ToolResult, error) {
	if err := checkNames(ns, jobName); err != nil {
		return nil, err
	}
	runs, err := c.listRuns(ctx, ns, jobName, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the runs of Marquez job %s in %s: %w", jobName, ns, err)
	}
	if len(runs) > limit {
		runs = runs[:limit]
	}
	list := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		list = append(list, runSummary(r))
	}
	out, err := json.Marshal(map[string]any{"namespace": ns, "job": jobName, "runs": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "job/" + ns + "/" + jobName, TargetKind: kindJob,
		Summary: fmt.Sprintf("Last %d runs of Marquez job %s", len(list), jobName),
		Output:  out,
		// Error messages and dataset names are text the producers sent.
		Untrusted: true,
	}, nil
}

func runSummary(r run) map[string]any {
	m := map[string]any{"run_id": r.ID, "state": r.State, "created_at": r.CreatedAt}
	if r.StartedAt != nil {
		m["started_at"] = *r.StartedAt
	}
	if r.EndedAt != nil {
		m["ended_at"] = *r.EndedAt
	}
	if r.DurationMs != nil {
		m["duration_ms"] = *r.DurationMs
	}
	m["inputs"] = versionRefs(r.InputDatasetVersions)
	m["outputs"] = versionRefs(r.OutputDatasetVersions)
	if e := facetMap(r.Facets, "errorMessage"); e != nil {
		if msg, _ := e["message"].(string); msg != "" {
			m["error_message"] = msg
		}
	}
	return m
}

func versionRefs(refs []datasetVersionRef) []map[string]string {
	out := make([]map[string]string, 0, len(refs))
	for _, r := range refs {
		id := r.DatasetVersionID
		out = append(out, map[string]string{"namespace": id.Namespace, "name": id.Name, "version": id.Version})
	}
	return out
}

func readVersions(ctx context.Context, c *client, ns, name string, limit int) (*pluginsdk.ToolResult, error) {
	if err := checkNames(ns, name); err != nil {
		return nil, err
	}
	versions, err := c.listVersions(ctx, ns, name, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the versions of Marquez dataset %s in %s: %w", name, ns, err)
	}
	if len(versions) > limit {
		versions = versions[:limit]
	}
	list := make([]map[string]any, 0, len(versions))
	for _, v := range versions {
		m := map[string]any{"version": v.Version, "created_at": v.CreatedAt, "columns": columns(v.Fields)}
		setString(m, "lifecycle_state", v.LifecycleState)
		if v.CreatedByRun != nil {
			m["created_by_run"] = map[string]any{"run_id": v.CreatedByRun.ID, "state": v.CreatedByRun.State}
		}
		list = append(list, m)
	}
	out, err := json.Marshal(map[string]any{"namespace": ns, "dataset": name, "versions": list})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "dataset/" + ns + "/" + name, TargetKind: kindDataset,
		Summary: fmt.Sprintf("Last %d versions of Marquez dataset %s", len(list), name),
		Output:  out,
		// Column names and descriptions are text the producers sent.
		Untrusted: true,
	}, nil
}

// wireError gives a failure the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	var ae *apiError
	switch {
	case errors.Is(err, errInvalidName):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
