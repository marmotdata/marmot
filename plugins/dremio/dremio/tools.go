package dremio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tools act through fixed REST calls and fixed statements: every parameter is a dataset path, reflection ID or job ID the manifest holds to a plain shape, and a name is always quoted as given, so no request can change what a call does. A change is planned first: the plan reads the target, and its precondition is a digest of what it read, which the execution reads again and refuses on any difference.

// ToolsConfig bounds what the plugin's tools may change, on top of what the Dremio user may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Datasets []string `json:"datasets,omitempty" label:"Datasets" description:"Paths of the datasets tools may change, such as analytics.orders. A source, space or folder covers everything in it. Empty allows none"`
}

func (t *ToolsConfig) validate() error {
	for _, d := range t.Datasets {
		if _, ok := splitDotted(d); !ok {
			return invalid("tools.datasets", fmt.Sprintf("%q is not a Dremio path", d))
		}
	}
	return nil
}

// allows reports whether a dataset is inside one of the configured paths.
func (t *ToolsConfig) allows(path []string) bool {
	for _, d := range t.Datasets {
		if prefix, ok := splitDotted(d); ok && hasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

const (
	toolJobStatus          = "job_status"
	toolRecentJobs         = "recent_jobs"
	toolReflectionStatus   = "reflection_status"
	toolRefreshReflections = "refresh_reflections"
	toolDisableReflection  = "disable_reflection"
	toolEnableReflection   = "enable_reflection"
	toolRefreshMetadata    = "refresh_metadata"
	toolCancelJob          = "cancel_job"
)

const (
	kindDataset    pluginsdk.TargetKind = "dremio/dataset"
	kindReflection pluginsdk.TargetKind = "dremio/reflection"
	kindJob        pluginsdk.TargetKind = "dremio/job"
)

var (
	// ErrStale is returned when the target changed after the tool was planned.
	ErrStale = errors.New("the target changed since the tool was planned; plan it again")
	// ErrNoChange is returned when the target is already in the state the tool would put it in.
	ErrNoChange = errors.New("there is nothing to change")
	// ErrWrongState is returned when the target is not something the tool acts on, such as cancelling a finished job.
	ErrWrongState = errors.New("not in a state this tool acts on")
	// ErrOutOfScope is returned for a target the runner's tools config does not allow.
	ErrOutOfScope = errors.New("outside the datasets tools may change")
	// ErrNotFound is returned when the target does not exist or the user cannot see it.
	ErrNotFound = errors.New("not found, or the user cannot see it")
)

// datasetPattern is a dataset path of at least two plain levels joined by dots. A path with a level outside it, such as one holding a space, cannot be named through a tool.
const datasetPattern = `[A-Za-z0-9_$@-]+(\.[A-Za-z0-9_$@-]+)+`

const idPattern = `[A-Za-z0-9-]{1,64}`

var (
	paramDataset    = pluginsdk.ToolParam{Name: "dataset", Description: "The dataset's full path, levels joined by dots, such as analytics.orders.", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024, Pattern: datasetPattern}
	paramReflection = pluginsdk.ToolParam{Name: "reflection_id", Description: "The reflection's ID.", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idPattern}
	paramJob        = pluginsdk.ToolParam{Name: "job_id", Description: "The job's ID.", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idPattern}
	paramLimit      = pluginsdk.ToolParam{Name: "limit", Description: "Most jobs to return, from 1 to 50. Defaults to 20.", Type: pluginsdk.ParamInt, Min: 1, Max: 50}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolJobStatus, Version: 1, Title: "Job status",
			Description:   "Returns a job's state, times, row count and any error.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{paramJob},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolRecentJobs, Version: 1, Title: "Recent jobs for a dataset",
			Description:   "Lists recent jobs that queried a dataset, newest first, with their state, user, type and any error. Query text is left out.",
			Targets:       []pluginsdk.TargetKind{kindDataset},
			Params:        []pluginsdk.ToolParam{paramDataset, paramLimit},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReflectionStatus, Version: 1, Title: "Reflection status",
			Description:   "Lists a dataset's reflections with whether each is enabled, can accelerate queries, when it last refreshed and its last failure.",
			Targets:       []pluginsdk.TargetKind{kindDataset},
			Params:        []pluginsdk.ToolParam{paramDataset},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolRefreshReflections, Version: 1, Title: "Refresh reflections",
			Description:   "Refreshes every reflection that depends on a table now, rather than on its schedule. Queries keep using the current reflections until the refresh finishes.",
			Targets:       []pluginsdk.TargetKind{kindDataset},
			Params:        []pluginsdk.ToolParam{paramDataset},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
		{
			Name: toolDisableReflection, Version: 1, Title: "Disable reflection",
			Description:   "Disables a reflection so queries stop using it and it stops refreshing. Undone by enabling it.",
			Targets:       []pluginsdk.TargetKind{kindReflection},
			Params:        []pluginsdk.ToolParam{paramReflection},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolEnableReflection,
		},
		{
			Name: toolEnableReflection, Version: 1, Title: "Enable reflection",
			Description:   "Enables a disabled reflection, which builds it again before queries use it. Undone by disabling it.",
			Targets:       []pluginsdk.TargetKind{kindReflection},
			Params:        []pluginsdk.ToolParam{paramReflection},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDisableReflection,
		},
		{
			Name: toolRefreshMetadata, Version: 1, Title: "Refresh table metadata",
			Description:   "Reads a table's schema and files from its source again, so Dremio sees columns and data added since its last metadata refresh.",
			Targets:       []pluginsdk.TargetKind{kindDataset},
			Params:        []pluginsdk.ToolParam{paramDataset},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
		{
			Name: toolCancelJob, Version: 1, Title: "Cancel job",
			Description:   "Cancels a running job, which cannot then be resumed. Only a job whose every queried dataset is one tools may change can be cancelled.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{paramJob},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

func specOf(name string) (pluginsdk.ToolSpec, bool) {
	i := slices.IndexFunc(ToolSpecs(), func(s pluginsdk.ToolSpec) bool { return s.Name == name })
	if i < 0 {
		return pluginsdk.ToolSpec{}, false
	}
	return ToolSpecs()[i], true
}

// observed is what a plan read about its target.
type observed struct {
	tool   string
	target string
	kind   pluginsdk.TargetKind
	label  string
	// state is what the plan shows as before; check holds anything else the precondition covers.
	state map[string]any
	check map[string]any
	// apply makes the change.
	apply func(ctx context.Context) error
}

func (o *observed) digest() string {
	raw, _ := json.Marshal([]any{o.tool, o.state, o.check})
	sum := sha256.Sum256(append([]byte(o.target+"\x00"), raw...))
	return "sha256:" + hex.EncodeToString(sum[:])
}

type toolSession struct {
	cfg *Config
	c   *client
	req pluginsdk.ToolRequest
}

func (s *Source) session(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*toolSession, error) {
	cfg, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := s.newClient(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &toolSession{cfg: cfg, c: c, req: req}, nil
}

// stamp is the comment that ties a statement to the task run and person that asked for it in Dremio's job history.
func (t *toolSession) stamp(tool string) string {
	return "/* marmot:" + tool + " origin=" + stampPattern.ReplaceAllString(t.req.Origin, "_") + " identity=" + stampPattern.ReplaceAllString(t.req.Identity, "_") + " */ "
}

// PlanTool reads a write tool's target and says what running it would change.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	plan, err := s.planTool(ctx, raw, req)
	return plan, wireError(err)
}

func (s *Source) planTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	spec, ok := specOf(req.Tool)
	if !ok || spec.ReadOnly() {
		return nil, fmt.Errorf("%s has nothing to plan", req.Tool)
	}
	t, err := s.session(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	o, after, summary, err := t.observe(ctx)
	if err != nil {
		return nil, err
	}
	o.tool = req.Tool
	plan := &pluginsdk.ToolPlan{Target: o.target, TargetKind: o.kind, Summary: summary, Precondition: o.digest()}
	plan.Before, _ = json.Marshal(o.state)
	if after != nil {
		plan.After, _ = json.Marshal(after)
	}
	return plan, nil
}

// ExecuteTool runs a read tool, or a write tool whose target is still as planned.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	result, err := s.executeTool(ctx, raw, req)
	return result, wireError(err)
}

func (s *Source) executeTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, ok := specOf(req.Tool)
	if !ok {
		return nil, fmt.Errorf("tool %q is not one of this plugin's tools", req.Tool)
	}
	t, err := s.session(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return t.read(ctx)
	}
	o, after, summary, err := t.observe(ctx)
	if err != nil {
		return nil, err
	}
	o.tool = req.Tool
	if o.digest() != req.Precondition {
		return nil, fmt.Errorf("%s: %w", o.label, ErrStale)
	}
	if err := o.apply(ctx); err != nil {
		return nil, fmt.Errorf("%s: %w", summary, err)
	}
	result := &pluginsdk.ToolResult{Target: o.target, TargetKind: o.kind, Summary: summary}
	result.Before, _ = json.Marshal(o.state)
	if after != nil {
		result.After, _ = json.Marshal(after)
	}
	if spec.Inverse != "" {
		result.Undo = &pluginsdk.ToolRequest{Tool: spec.Inverse, Params: req.Params}
	}
	return result, nil
}

// datasetParam reads the dataset parameter.
func (t *toolSession) datasetParam() ([]string, error) {
	path, ok := splitDotted(t.req.StringParam("dataset"))
	if !ok || len(path) < 2 {
		return nil, fmt.Errorf("%q is not a dataset path", t.req.StringParam("dataset"))
	}
	return path, nil
}

// dataset reads a dataset by path, mapping a missing one to ErrNotFound.
func (t *toolSession) dataset(ctx context.Context, path []string) (*entity, string, error) {
	e, err := t.c.entityByPath(ctx, path)
	if isNotFound(err) {
		return nil, "", fmt.Errorf("dataset %s: %w", dottedPath(path), ErrNotFound)
	}
	if err != nil {
		return nil, "", fmt.Errorf("dataset %s: %w", dottedPath(path), err)
	}
	if e.EntityType != "dataset" {
		return nil, "", fmt.Errorf("%s is a %s, not a dataset: %w", dottedPath(path), e.EntityType, ErrWrongState)
	}
	assetType := typeTable
	if e.Type == "VIRTUAL_DATASET" {
		assetType = typeView
	}
	return e, t.cfg.assetMRN(assetType, path...), nil
}

// observe reads a write tool's target and returns what it would change.
func (t *toolSession) observe(ctx context.Context) (*observed, map[string]any, string, error) {
	switch t.req.Tool {
	case toolRefreshReflections, toolRefreshMetadata:
		return t.observeTable(ctx)
	case toolDisableReflection, toolEnableReflection:
		return t.observeReflection(ctx, t.req.Tool == toolEnableReflection)
	case toolCancelJob:
		return t.observeJob(ctx)
	}
	return nil, nil, "", fmt.Errorf("%s has nothing to plan", t.req.Tool)
}

func (t *toolSession) observeTable(ctx context.Context) (*observed, map[string]any, string, error) {
	path, err := t.datasetParam()
	if err != nil {
		return nil, nil, "", err
	}
	if !t.cfg.Tools.allows(path) {
		return nil, nil, "", fmt.Errorf("dataset %s is %w", dottedPath(path), ErrOutOfScope)
	}
	e, target, err := t.dataset(ctx, path)
	if err != nil {
		return nil, nil, "", err
	}
	label := "table " + dottedPath(path)
	if e.Type != "PHYSICAL_DATASET" {
		return nil, nil, "", fmt.Errorf("%s is a view; refresh the tables it reads instead: %w", dottedPath(path), ErrWrongState)
	}
	o := &observed{target: target, kind: kindDataset, label: label, state: map[string]any{"dataset_type": e.Type}, check: map[string]any{"id": e.ID}}
	if t.req.Tool == toolRefreshReflections {
		o.apply = func(ctx context.Context) error {
			return t.c.do(ctx, http.MethodPost, t.c.v3("/catalog/"+url.PathEscape(e.ID)+"/refresh"), nil, nil)
		}
		return o, nil, "Refresh the reflections that depend on " + label, nil
	}
	o.apply = func(ctx context.Context) error {
		res, err := t.c.rows(ctx, t.stamp(toolRefreshMetadata)+"ALTER TABLE "+qualifiedName(path)+" REFRESH METADATA", t.cfg.queryTimeout(), 1)
		if err != nil {
			return err
		}
		if len(res.Rows) > 0 {
			if ok, isBool := res.Rows[0]["ok"].(bool); isBool && !ok {
				summary, _ := res.Rows[0]["summary"].(string)
				return fmt.Errorf("Dremio did not refresh the metadata: %s", summary)
			}
		}
		return nil
	}
	return o, nil, "Refresh the metadata of " + label, nil
}

func (t *toolSession) observeReflection(ctx context.Context, enable bool) (*observed, map[string]any, string, error) {
	id := t.req.StringParam("reflection_id")
	var raw map[string]any
	err := t.c.get(ctx, t.c.v3("/reflection/"+url.PathEscape(id)), &raw)
	if isNotFound(err) {
		return nil, nil, "", fmt.Errorf("reflection %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("reflection %s: %w", id, err)
	}
	datasetID, _ := raw["datasetId"].(string)
	enabled, _ := raw["enabled"].(bool)
	name, _ := raw["name"].(string)
	tag, _ := raw["tag"].(string)
	ds, err := t.c.entityByID(ctx, datasetID)
	if err != nil {
		return nil, nil, "", fmt.Errorf("the dataset of reflection %s: %w", id, err)
	}
	path := ds.fullPath()
	if !t.cfg.Tools.allows(path) {
		return nil, nil, "", fmt.Errorf("reflection %s is on dataset %s, which is %w", id, dottedPath(path), ErrOutOfScope)
	}
	assetType := typeTable
	if ds.Type == "VIRTUAL_DATASET" {
		assetType = typeView
	}
	label := fmt.Sprintf("reflection %s on %s", name, dottedPath(path))
	if enabled == enable {
		state := "disabled"
		if enabled {
			state = "enabled"
		}
		return nil, nil, "", fmt.Errorf("%s is already %s: %w", label, state, ErrNoChange)
	}
	o := &observed{
		target: t.cfg.assetMRN(assetType, path...), kind: kindReflection, label: label,
		state: map[string]any{"reflection_id": id, "name": name, "enabled": enabled},
		check: map[string]any{"tag": tag, "dataset_id": datasetID},
	}
	// The update sends the reflection back whole with only enabled changed: Dremio drops any field list the body leaves out, and the tag makes it refuse an update to a reflection that changed since it was read.
	o.apply = func(ctx context.Context) error {
		raw["enabled"] = enable
		return t.c.do(ctx, http.MethodPut, t.c.v3("/reflection/"+url.PathEscape(id)), raw, nil)
	}
	verb := "Disable "
	if enable {
		verb = "Enable "
	}
	return o, map[string]any{"enabled": enable}, verb + label, nil
}

func (t *toolSession) observeJob(ctx context.Context) (*observed, map[string]any, string, error) {
	id := t.req.StringParam("job_id")
	j, err := t.c.jobStatus(ctx, id)
	if isNotFound(err) {
		return nil, nil, "", fmt.Errorf("job %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("job %s: %w", id, err)
	}
	if finalJobStates[j.JobState] {
		return nil, nil, "", fmt.Errorf("job %s already ended %s: %w", id, j.JobState, ErrWrongState)
	}
	datasets, err := t.c.queriedDatasets(ctx, id, t.cfg.queryTimeout())
	if err != nil {
		return nil, nil, "", fmt.Errorf("job %s: %w", id, err)
	}
	if len(datasets) == 0 {
		return nil, nil, "", fmt.Errorf("job %s queried no dataset, so it is %w", id, ErrOutOfScope)
	}
	names := make([]string, len(datasets))
	for i, d := range datasets {
		names[i] = dottedPath(d)
		if !t.cfg.Tools.allows(d) {
			return nil, nil, "", fmt.Errorf("job %s queried %s, which is %w", id, names[i], ErrOutOfScope)
		}
	}
	o := &observed{
		target: "job/" + id, kind: kindJob, label: "job " + id,
		state: map[string]any{"job_id": id, "running": true, "queried_datasets": names},
		apply: func(ctx context.Context) error { return t.c.cancelJob(ctx, id) },
	}
	return o, map[string]any{"running": false}, "Cancel job " + id + ", which queried " + strings.Join(names, ", "), nil
}

// read runs a read tool.
func (t *toolSession) read(ctx context.Context) (*pluginsdk.ToolResult, error) {
	switch t.req.Tool {
	case toolJobStatus:
		id := t.req.StringParam("job_id")
		j, err := t.c.jobStatus(ctx, id)
		if isNotFound(err) {
			return nil, fmt.Errorf("job %s: %w", id, ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", id, err)
		}
		out := map[string]any{
			"job_id": id, "state": j.JobState, "row_count": j.RowCount, "error_message": j.ErrorMessage,
			"started_at": j.StartedAt, "ended_at": j.EndedAt, "query_type": j.QueryType, "queue": j.QueueName,
			"cancellation_reason": j.CancellationReason,
		}
		// The error text comes from the statement and its source, so it is marked untrusted.
		return readResult("job/"+id, kindJob, fmt.Sprintf("Job %s is %s", id, j.JobState), out, true)
	case toolRecentJobs:
		return t.recentJobs(ctx)
	case toolReflectionStatus:
		return t.reflectionStatus(ctx)
	}
	return nil, fmt.Errorf("tool %q is not a read", t.req.Tool)
}

func readResult(target string, kind pluginsdk.TargetKind, summary string, output any, untrusted bool) (*pluginsdk.ToolResult, error) {
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: raw, Untrusted: untrusted}, nil
}

// recentJobsScan is how many of the newest matching rows are read before the exact match on the dataset's path.
const recentJobsScan = 500

// recentJobs reads the recent jobs table for jobs whose queried datasets include the dataset. The LIKE narrows the scan on the dataset's last level, which the parameter pattern keeps free of quotes; the exact match is made on the parsed paths.
func (t *toolSession) recentJobs(ctx context.Context) (*pluginsdk.ToolResult, error) {
	path, err := t.datasetParam()
	if err != nil {
		return nil, err
	}
	_, target, err := t.dataset(ctx, path)
	if err != nil {
		return nil, err
	}
	limit := int64(20)
	if n, ok := t.req.IntParam("limit"); ok && n > 0 {
		limit = n
	}
	sql := fmt.Sprintf("/* marmot:recent_jobs */ SELECT job_id, status, query_type, user_name, queried_datasets, error_msg, submitted_ts, final_state_ts FROM %s WHERE queried_datasets LIKE '%%%s%%' ORDER BY submitted_ts DESC LIMIT %d",
		t.c.jobsTable(), path[len(path)-1], recentJobsScan)
	res, err := t.c.rows(ctx, sql, t.cfg.queryTimeout(), recentJobsScan)
	if err != nil {
		return nil, fmt.Errorf("recent jobs of %s: %w", dottedPath(path), err)
	}
	jobs := []map[string]any{}
	for _, r := range res.Rows {
		raw, _ := r["queried_datasets"].(string)
		queried, ok := splitDatasetList(raw)
		if !ok || !slices.ContainsFunc(queried, func(q []string) bool { return samePath(q, path) }) {
			continue
		}
		jobs = append(jobs, map[string]any{
			"job_id": r["job_id"], "state": r["status"], "query_type": r["query_type"], "user": r["user_name"],
			"error_message": r["error_msg"], "submitted_at": r["submitted_ts"], "ended_at": r["final_state_ts"],
		})
		if int64(len(jobs)) >= limit {
			break
		}
	}
	return readResult(target, kindDataset, fmt.Sprintf("%d recent jobs queried %s", len(jobs), dottedPath(path)), map[string]any{"jobs": jobs}, true)
}

func (t *toolSession) reflectionStatus(ctx context.Context) (*pluginsdk.ToolResult, error) {
	path, err := t.datasetParam()
	if err != nil {
		return nil, err
	}
	e, target, err := t.dataset(ctx, path)
	if err != nil {
		return nil, err
	}
	refs, err := t.c.datasetReflections(ctx, e.ID)
	if err != nil {
		return nil, fmt.Errorf("reflections of %s: %w", dottedPath(path), err)
	}
	out := []map[string]any{}
	for _, r := range refs {
		out = append(out, map[string]any{
			"reflection_id": r.ID, "name": r.Name, "type": r.Type, "enabled": r.Enabled,
			"status": r.Status.CombinedStatus, "refresh": r.Status.Refresh, "availability": r.Status.Availability,
			"failure_count": r.failures(), "last_failure_message": r.Status.LastFailureMessage,
			"last_data_fetch": realTime(r.Status.LastDataFetch), "expires_at": realTime(r.Status.ExpiresAt),
		})
	}
	// Failure messages come from the reflection's own query, so the output is marked untrusted.
	return readResult(target, kindDataset, fmt.Sprintf("%s has %d reflections", dottedPath(path), len(out)), map[string]any{"reflections": out}, true)
}

// realTime drops the timestamp Dremio writes for "never", one millisecond before the Unix epoch.
func realTime(s string) string {
	if strings.HasPrefix(s, "1969-12-31T23:59:59") {
		return ""
	}
	return s
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" and "not allowed here" apart from a fault without parsing messages.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok && status.Code(err) != codes.Unknown {
		return err
	}
	var apiErr *APIError
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNoChange), errors.Is(err, ErrWrongState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
