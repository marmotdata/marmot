package bigquery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"cloud.google.com/go/bigquery"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tools are fixed API calls and fixed statements: every parameter is an identifier the manifest holds to a plain BigQuery name, a timestamp or a bounded number, so no request can change what a call does. A change is planned first: the plan reads the object, and its precondition is a digest of what it read, which the execution reads again and refuses on any difference. Write tools change only the datasets the runner's tools.datasets lists.

const (
	toolTableQueryHistory       = "table_query_history"
	toolSetTableExpiration      = "set_table_expiration"
	toolRefreshMaterializedView = "refresh_materialized_view"
	toolCancelJob               = "cancel_job"
)

const (
	targetTable            pluginsdk.TargetKind = "bigquery/table"
	targetMaterializedView pluginsdk.TargetKind = "bigquery/materializedview"
	targetJob              pluginsdk.TargetKind = "bigquery/job"
)

const (
	// datasetPattern is what BigQuery allows in a dataset ID.
	datasetPattern = `^[A-Za-z0-9_]+$`
	// tablePattern admits the common table names: letters, digits, underscores and dashes. A name with spaces or other Unicode cannot be named through a tool.
	tablePattern = `^[A-Za-z0-9_][A-Za-z0-9_-]*$`
	// jobIDPattern is what BigQuery allows in a job ID.
	jobIDPattern = `^[A-Za-z0-9_-]+$`
	// locationPattern is a BigQuery location such as US, EU or europe-west2.
	locationPattern = `^[A-Za-z0-9-]+$`
	// timestampPattern is an RFC 3339 timestamp in UTC or with an offset.
	timestampPattern = `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`
)

// minExpirationLead is how far ahead an expiration must be, so a table is never set to expire before the change can be seen and undone.
const minExpirationLead = time.Hour

// soonExpiration is how close an expiration gets before the plan warns about it.
const soonExpiration = 7 * 24 * time.Hour

var (
	// ErrStale is returned when the object changed after the tool was planned.
	ErrStale = errors.New("the object changed since the tool was planned; plan it again")
	// ErrNoChange is returned when the object is already in the state the tool would put it in.
	ErrNoChange = errors.New("there is nothing to change")
	// ErrNotFound is returned when the object does not exist or the service account cannot see it.
	ErrNotFound = errors.New("not found, or the service account cannot see it")
	// ErrOutOfScope is returned for a dataset the tools may not change or read.
	ErrOutOfScope = errors.New("is outside what the pipeline's tools may touch")
)

var (
	paramDataset   = pluginsdk.ToolParam{Name: "dataset", Description: "Dataset ID in the pipeline's project.", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024, Pattern: datasetPattern}
	paramTable     = pluginsdk.ToolParam{Name: "table", Description: "Table ID within the dataset.", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024, Pattern: tablePattern}
	paramView      = pluginsdk.ToolParam{Name: "view", Description: "Materialized view ID within the dataset.", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024, Pattern: tablePattern}
	paramExpiresAt = pluginsdk.ToolParam{Name: "expires_at", Description: "When the table expires, as an RFC 3339 timestamp at least an hour ahead, such as 2027-01-31T00:00:00Z. Leave it out to remove the expiration.", Type: pluginsdk.ParamString, MaxLength: 40, Pattern: timestampPattern}
	paramJobID     = pluginsdk.ToolParam{Name: "job_id", Description: "Job ID, without the project or location.", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024, Pattern: jobIDPattern}
	paramLocation  = pluginsdk.ToolParam{Name: "location", Description: "Location the job runs in, such as US, EU or europe-west2.", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: locationPattern}
	paramDays      = pluginsdk.ToolParam{Name: "days", Description: "How many days back to look.", Type: pluginsdk.ParamInt, Min: 1, Max: 30}
	paramLimit     = pluginsdk.ToolParam{Name: "limit", Description: "Most jobs to return.", Type: pluginsdk.ParamInt, Min: 1, Max: 100}
)

// Tools lists the tools.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolTableQueryHistory, Version: 1, Title: "Table query history",
			Description:   "Lists recent query jobs that read or wrote a table, with who ran them, their statement type, state, error reason, bytes billed and slot time, newest first. Query text is left out. Reads INFORMATION_SCHEMA.JOBS, which needs bigquery.jobs.listAll.",
			Targets:       []pluginsdk.TargetKind{targetTable},
			Params:        []pluginsdk.ToolParam{paramDataset, paramTable, paramDays, paramLimit},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolSetTableExpiration, Version: 1, Title: "Set table expiration",
			Description:   "Sets when a table expires, at least an hour ahead, or removes its expiration. BigQuery deletes a table when it expires. Undone by setting the expiration it had before.",
			Targets:       []pluginsdk.TargetKind{targetTable},
			Params:        []pluginsdk.ToolParam{paramDataset, paramTable, paramExpiresAt},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolSetTableExpiration,
		},
		{
			Name: toolRefreshMaterializedView, Version: 1, Title: "Refresh materialized view",
			Description:   "Refreshes a materialized view now rather than waiting for its automatic refresh. The refresh is billed like a query and is capped at max_bytes_billed.",
			Targets:       []pluginsdk.TargetKind{targetMaterializedView},
			Params:        []pluginsdk.ToolParam{paramDataset, paramView},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
		{
			Name: toolCancelJob, Version: 1, Title: "Cancel job",
			Description:   "Cancels a pending or running job that reads or writes a table in a dataset the tools may change. Work the job already did is not undone, and a cancelled job has to be started again by whoever owns it.",
			Targets:       []pluginsdk.TargetKind{targetJob},
			Params:        []pluginsdk.ToolParam{paramJobID, paramLocation},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
	}
}

// observed is what a plan read about its target.
type observed struct {
	target string
	kind   pluginsdk.TargetKind
	label  string
	state  map[string]any
	// etag is the table's ETag when it was read, so an update fails if the table changed after this read.
	etag string
	// location is where the target lives, for statements run against it.
	location string
}

// digest is the precondition for an observed state.
func (o *observed) digest() string {
	raw, _ := json.Marshal(o.state)
	sum := sha256.Sum256(append([]byte(o.target+"\x00"), raw...))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// change is one write tool: how to read its target, what it would change and how to change it.
type change struct {
	read     func(ctx context.Context, t *toolSession, req pluginsdk.ToolRequest) (*observed, error)
	plan     func(o *observed, req pluginsdk.ToolRequest, now time.Time) (after map[string]any, summary string, err error)
	apply    func(ctx context.Context, t *toolSession, o *observed, req pluginsdk.ToolRequest) (map[string]any, error)
	warnings func(o *observed, req pluginsdk.ToolRequest, now time.Time) []string
	undo     func(o *observed, req pluginsdk.ToolRequest) *pluginsdk.ToolRequest
}

func changes() map[string]change {
	return map[string]change{
		toolSetTableExpiration: {
			read:     readTableExpiration,
			plan:     planTableExpiration,
			apply:    applyTableExpiration,
			warnings: expirationWarnings,
			undo: func(o *observed, req pluginsdk.ToolRequest) *pluginsdk.ToolRequest {
				params := map[string]any{"dataset": req.StringParam("dataset"), "table": req.StringParam("table")}
				if old, _ := o.state["expiration_time"].(string); old != "" {
					params["expires_at"] = old
				}
				return &pluginsdk.ToolRequest{Tool: toolSetTableExpiration, Params: params}
			},
		},
		toolRefreshMaterializedView: {
			read: readMaterializedView,
			plan: func(o *observed, _ pluginsdk.ToolRequest, _ time.Time) (map[string]any, string, error) {
				return nil, "Refresh " + o.label + " now", nil
			},
			apply: applyRefresh,
		},
		toolCancelJob: {
			read: readJob,
			plan: func(o *observed, _ pluginsdk.ToolRequest, _ time.Time) (map[string]any, string, error) {
				if o.state["state"] == "DONE" {
					return nil, "", fmt.Errorf("%s has already finished: %w", o.label, ErrNoChange)
				}
				return map[string]any{"state": "DONE", "cancelled": true}, "Cancel " + o.label, nil
			},
			apply: func(ctx context.Context, t *toolSession, o *observed, req pluginsdk.ToolRequest) (map[string]any, error) {
				job, err := t.client.JobFromIDLocation(ctx, req.StringParam("job_id"), req.StringParam("location"))
				if err != nil {
					return nil, err
				}
				if err := job.Cancel(ctx); err != nil {
					return nil, err
				}
				return map[string]any{"state": "DONE", "cancelled": true}, nil
			},
			warnings: func(*observed, pluginsdk.ToolRequest, time.Time) []string {
				return []string{"Work the job already did, such as rows a DML statement already wrote, is not rolled back unless BigQuery itself rolls the statement back"}
			},
		},
	}
}

// toolSession is one tool call's config and client.
type toolSession struct {
	cfg    *Config
	client *bigquery.Client
}

func (t *toolSession) close() { _ = t.client.Close() }

// openToolSession loads the config, checks the request's dataset is in scope and connects. A write tool needs its dataset in tools.datasets; a read tool needs only a dataset discovery would catalogue.
func (s *Source) openToolSession(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*toolSession, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	write := req.Tool != toolTableQueryHistory
	if write && len(cfg.Tools.Datasets) == 0 {
		return nil, fmt.Errorf("%s: tools.datasets names no datasets: %w", req.Tool, ErrOutOfScope)
	}
	if ds := req.StringParam("dataset"); ds != "" {
		if write && !slices.Contains(cfg.Tools.Datasets, ds) {
			return nil, fmt.Errorf("dataset %s %w", ds, ErrOutOfScope)
		}
		if !write && cfg.ExcludeSystemDatasets && (&Source{}).isSystemDataset(ds) {
			return nil, fmt.Errorf("dataset %s %w", ds, ErrOutOfScope)
		}
	}
	client, err := newClient(ctx, cfg, bigquery.Scope)
	if err != nil {
		return nil, fmt.Errorf("connecting to BigQuery: %w", err)
	}
	return &toolSession{cfg: cfg, client: client}, nil
}

// PlanTool reads a write tool's target and says what running it would change.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	plan, err := s.planTool(ctx, raw, req)
	return plan, wireError(err)
}

func (s *Source) planTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	ch, ok := changes()[req.Tool]
	if !ok {
		return nil, fmt.Errorf("%s has nothing to plan", req.Tool)
	}
	t, err := s.openToolSession(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	defer t.close()
	o, err := ch.read(ctx, t, req)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	after, summary, err := ch.plan(o, req, now)
	if err != nil {
		return nil, err
	}
	plan := &pluginsdk.ToolPlan{Target: o.target, TargetKind: o.kind, Summary: summary, Precondition: o.digest()}
	plan.Before, _ = json.Marshal(o.state)
	if after != nil {
		plan.After, _ = json.Marshal(after)
	}
	if ch.warnings != nil {
		plan.Warnings = ch.warnings(o, req, now)
	}
	return plan, nil
}

// ExecuteTool runs a read tool, or a write tool whose target is still as planned.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	result, err := s.executeTool(ctx, raw, req)
	return result, wireError(err)
}

func (s *Source) executeTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolTableQueryHistory {
		if _, ok := changes()[req.Tool]; !ok {
			return nil, fmt.Errorf("tool %q is not one of this plugin's tools", req.Tool)
		}
	}
	t, err := s.openToolSession(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	defer t.close()
	if req.Tool == toolTableQueryHistory {
		return tableQueryHistory(ctx, t, req)
	}
	ch := changes()[req.Tool]
	o, err := ch.read(ctx, t, req)
	if err != nil {
		return nil, err
	}
	if o.digest() != req.Precondition {
		return nil, fmt.Errorf("%s: %w", o.label, ErrStale)
	}
	now := time.Now()
	after, summary, err := ch.plan(o, req, now)
	if err != nil {
		return nil, err
	}
	done, err := ch.apply(ctx, t, o, req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", summary, err)
	}
	if done != nil {
		after = done
	}
	result := &pluginsdk.ToolResult{Target: o.target, TargetKind: o.kind, Summary: summary}
	result.Before, _ = json.Marshal(o.state)
	if after != nil {
		result.After, _ = json.Marshal(after)
	}
	if ch.warnings != nil {
		result.Warnings = ch.warnings(o, req, now)
	}
	if ch.undo != nil {
		result.Undo = ch.undo(o, req)
	}
	return result, nil
}

// labelsFor ties a job a tool starts to the task run that asked for it, in BigQuery's job history and billing export.
func labelsFor(tool string, req pluginsdk.ToolRequest) map[string]string {
	labels := map[string]string{"marmot": "tool", "marmot-tool": sanitizeLabelValue(tool)}
	if v := sanitizeLabelValue(req.Origin); v != "" {
		labels["marmot-origin"] = v
	}
	if v := sanitizeLabelValue(req.Identity); v != "" {
		labels["marmot-identity"] = v
	}
	return labels
}

func tableMetadata(ctx context.Context, t *toolSession, dataset, table string) (*bigquery.TableMetadata, error) {
	md, err := t.client.Dataset(dataset).Table(table).Metadata(ctx)
	if isNotFound(err) {
		return nil, fmt.Errorf("table %s.%s: %w", dataset, table, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("table %s.%s: %w", dataset, table, err)
	}
	return md, nil
}

func formatExpiration(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func readTableExpiration(ctx context.Context, t *toolSession, req pluginsdk.ToolRequest) (*observed, error) {
	dataset, table := req.StringParam("dataset"), req.StringParam("table")
	md, err := tableMetadata(ctx, t, dataset, table)
	if err != nil {
		return nil, err
	}
	return &observed{
		target: t.cfg.AssetMRN(classifyMetadata(md), "BigQuery", t.cfg.ProjectID, dataset, table),
		kind:   targetTable,
		label:  "table " + dataset + "." + table,
		state:  map[string]any{"expiration_time": formatExpiration(md.ExpirationTime)},
		etag:   md.ETag,
	}, nil
}

// wantedExpiration parses expires_at, or returns the zero time when it is absent, which removes the expiration.
func wantedExpiration(req pluginsdk.ToolRequest, now time.Time) (time.Time, error) {
	raw := req.StringParam("expires_at")
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("expires_at %q is not an RFC 3339 timestamp", raw)
	}
	if at.Before(now.Add(minExpirationLead)) {
		return time.Time{}, fmt.Errorf("expires_at %s is less than an hour ahead; BigQuery would delete the table before the change could be undone", raw)
	}
	return at.UTC().Truncate(time.Millisecond), nil
}

func planTableExpiration(o *observed, req pluginsdk.ToolRequest, now time.Time) (map[string]any, string, error) {
	at, err := wantedExpiration(req, now)
	if err != nil {
		return nil, "", err
	}
	want := formatExpiration(at)
	if o.state["expiration_time"] == want {
		if want == "" {
			return nil, "", fmt.Errorf("%s has no expiration: %w", o.label, ErrNoChange)
		}
		return nil, "", fmt.Errorf("%s already expires at %s: %w", o.label, want, ErrNoChange)
	}
	if want == "" {
		return map[string]any{"expiration_time": ""}, "Remove the expiration of " + o.label, nil
	}
	return map[string]any{"expiration_time": want}, "Set " + o.label + " to expire at " + want, nil
}

func expirationWarnings(o *observed, req pluginsdk.ToolRequest, now time.Time) []string {
	at, err := wantedExpiration(req, now)
	if err != nil || at.IsZero() {
		return nil
	}
	if at.Before(now.Add(soonExpiration)) {
		return []string{fmt.Sprintf("BigQuery deletes %s at %s, within a week; undo before then to keep it", o.label, formatExpiration(at))}
	}
	return nil
}

func applyTableExpiration(ctx context.Context, t *toolSession, o *observed, req pluginsdk.ToolRequest) (map[string]any, error) {
	at, err := wantedExpiration(req, time.Now())
	if err != nil {
		return nil, err
	}
	update := bigquery.TableMetadataToUpdate{ExpirationTime: at}
	if at.IsZero() {
		update.ExpirationTime = bigquery.NeverExpire
	}
	md, err := t.client.Dataset(req.StringParam("dataset")).Table(req.StringParam("table")).Update(ctx, update, o.etag)
	if err != nil {
		var apiErr *googleapi.Error
		if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
			return nil, fmt.Errorf("%s: %w", o.label, ErrStale)
		}
		return nil, err
	}
	return map[string]any{"expiration_time": formatExpiration(md.ExpirationTime)}, nil
}

func readMaterializedView(ctx context.Context, t *toolSession, req pluginsdk.ToolRequest) (*observed, error) {
	dataset, view := req.StringParam("dataset"), req.StringParam("view")
	md, err := tableMetadata(ctx, t, dataset, view)
	if err != nil {
		return nil, err
	}
	if md.MaterializedView == nil {
		return nil, fmt.Errorf("%s.%s is not a materialized view: %w", dataset, view, ErrNotFound)
	}
	ds, err := t.client.Dataset(dataset).Metadata(ctx)
	if err != nil {
		return nil, fmt.Errorf("dataset %s: %w", dataset, err)
	}
	mv := md.MaterializedView
	return &observed{
		target: t.cfg.AssetMRN("Table", "BigQuery", t.cfg.ProjectID, dataset, view),
		kind:   targetMaterializedView,
		label:  "materialized view " + dataset + "." + view,
		state: map[string]any{
			"enable_refresh":    mv.EnableRefresh,
			"refresh_interval":  mv.RefreshInterval.String(),
			"last_refresh_time": formatExpiration(mv.LastRefreshTime),
		},
		location: ds.Location,
	}, nil
}

// applyRefresh calls BQ.REFRESH_MATERIALIZED_VIEW on the view and waits for it. The view's name is held to tablePattern and datasetPattern, which admit no quote, so it cannot leave the string literal.
func applyRefresh(ctx context.Context, t *toolSession, o *observed, req pluginsdk.ToolRequest) (map[string]any, error) {
	name := t.cfg.ProjectID + "." + req.StringParam("dataset") + "." + req.StringParam("view")
	q := t.client.Query("CALL BQ.REFRESH_MATERIALIZED_VIEW(@view)")
	q.Parameters = []bigquery.QueryParameter{{Name: "view", Value: name}}
	q.UseLegacySQL = false
	q.Location = o.location
	q.MaxBytesBilled = t.cfg.MaxBytesBilled
	q.Labels = labelsFor(req.Tool, req)
	job, err := q.Run(ctx)
	if err != nil {
		return nil, err
	}
	st, err := job.Wait(ctx)
	if err != nil {
		return nil, err
	}
	if err := st.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"job_id": job.ID(), "refreshed": true}, nil
}

func readJob(ctx context.Context, t *toolSession, req pluginsdk.ToolRequest) (*observed, error) {
	id, location := req.StringParam("job_id"), req.StringParam("location")
	label := "job " + id
	job, err := t.client.JobFromIDLocation(ctx, id, location)
	if isNotFound(err) {
		return nil, fmt.Errorf("%s: %w", label, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	touched := jobTables(job)
	inScope := false
	for _, r := range touched {
		if r.project == t.cfg.ProjectID && slices.Contains(t.cfg.Tools.Datasets, r.dataset) {
			inScope = true
			break
		}
	}
	if !inScope {
		return nil, fmt.Errorf("%s reads or writes no table in tools.datasets, so it %w", label, ErrOutOfScope)
	}
	// A job moves from pending to running by itself and fills in its statistics as it runs, so the precondition holds only whether it has finished, its kind and owner: a plan made while it was pending still executes once it runs.
	state := "ACTIVE"
	if st := job.LastStatus(); st != nil && st.State == bigquery.Done {
		state = "DONE"
	}
	return &observed{
		target: t.cfg.ProjectID + ":" + job.Location() + "." + id,
		kind:   targetJob,
		label:  label,
		state: map[string]any{
			"state":      state,
			"job_type":   jobType(job),
			"user_email": job.Email(),
		},
	}, nil
}

func statisticsOf(st *bigquery.JobStatus) bigquery.Statistics {
	if st == nil || st.Statistics == nil {
		return nil
	}
	return st.Statistics.Details
}

// jobType names a job's kind the way INFORMATION_SCHEMA.JOBS does.
func jobType(job *bigquery.Job) string {
	cfg, err := job.Config()
	if err != nil {
		return ""
	}
	switch cfg.(type) {
	case *bigquery.QueryConfig:
		return "QUERY"
	case *bigquery.LoadConfig:
		return "LOAD"
	case *bigquery.CopyConfig:
		return "COPY"
	case *bigquery.ExtractConfig:
		return "EXTRACT"
	}
	return ""
}

// jobTables lists the tables a job reads or writes, as far as its configuration and statistics say: a query's destination and referenced tables, a load's destination, a copy's sources and destination and an extract's source.
func jobTables(job *bigquery.Job) []tableRef {
	var refs []tableRef
	add := func(t *bigquery.Table) {
		if t == nil || t.TableID == "" {
			return
		}
		r := tableRef{t.ProjectID, t.DatasetID, t.TableID}
		if !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	if cfg, err := job.Config(); err == nil {
		switch c := cfg.(type) {
		case *bigquery.QueryConfig:
			add(c.Dst)
		case *bigquery.LoadConfig:
			add(c.Dst)
		case *bigquery.CopyConfig:
			for _, src := range c.Srcs {
				add(src)
			}
			add(c.Dst)
		case *bigquery.ExtractConfig:
			add(c.Src)
		}
	}
	if qs, ok := statisticsOf(job.LastStatus()).(*bigquery.QueryStatistics); ok {
		for _, t := range qs.ReferencedTables {
			add(t)
		}
	}
	return refs
}

// tableQueryHistorySQL reads the query jobs over the last @days days that wrote the table or read it, newest first.
func tableQueryHistorySQL(project, region string) string {
	return "SELECT job_id, creation_time, user_email, statement_type, state, error_result.reason AS error_reason, total_bytes_billed, total_slot_ms, " +
		"(destination_table.project_id = @project AND destination_table.dataset_id = @dataset AND destination_table.table_id = @table) AS wrote " +
		"FROM " + jobsView(project, region) + " " +
		"WHERE creation_time >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL @days DAY) AND job_type = 'QUERY' " +
		"AND ((destination_table.project_id = @project AND destination_table.dataset_id = @dataset AND destination_table.table_id = @table) " +
		"OR EXISTS (SELECT 1 FROM UNNEST(referenced_tables) AS r WHERE r.project_id = @project AND r.dataset_id = @dataset AND r.table_id = @table)) " +
		"ORDER BY creation_time DESC, job_id LIMIT @limit"
}

func tableQueryHistory(ctx context.Context, t *toolSession, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	dataset, table := req.StringParam("dataset"), req.StringParam("table")
	label := dataset + "." + table
	md, err := tableMetadata(ctx, t, dataset, table)
	if err != nil {
		return nil, err
	}
	ds, err := t.client.Dataset(dataset).Metadata(ctx)
	if err != nil {
		return nil, fmt.Errorf("dataset %s: %w", dataset, err)
	}
	region, err := regionOf(ds.Location)
	if err != nil {
		return nil, err
	}
	days, limit := int64(7), int64(20)
	if n, ok := req.IntParam("days"); ok && n > 0 {
		days = n
	}
	if n, ok := req.IntParam("limit"); ok && n > 0 {
		limit = n
	}
	q := t.client.Query(tableQueryHistorySQL(t.cfg.ProjectID, region))
	q.UseLegacySQL = false
	q.Location = ds.Location
	q.MaxBytesBilled = t.cfg.MaxBytesBilled
	q.Labels = labelsFor(req.Tool, req)
	q.Parameters = []bigquery.QueryParameter{
		{Name: "project", Value: t.cfg.ProjectID},
		{Name: "dataset", Value: dataset},
		{Name: "table", Value: table},
		{Name: "days", Value: days},
		{Name: "limit", Value: limit},
	}
	it, err := q.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("table %s: %w", label, err)
	}
	jobs := []map[string]any{}
	for {
		var row struct {
			JobID            string              `bigquery:"job_id"`
			CreationTime     time.Time           `bigquery:"creation_time"`
			UserEmail        bigquery.NullString `bigquery:"user_email"`
			StatementType    bigquery.NullString `bigquery:"statement_type"`
			State            bigquery.NullString `bigquery:"state"`
			ErrorReason      bigquery.NullString `bigquery:"error_reason"`
			TotalBytesBilled bigquery.NullInt64  `bigquery:"total_bytes_billed"`
			TotalSlotMs      bigquery.NullInt64  `bigquery:"total_slot_ms"`
			Wrote            bigquery.NullBool   `bigquery:"wrote"`
		}
		err := it.Next(&row)
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", label, err)
		}
		job := map[string]any{
			"job_id":         row.JobID,
			"creation_time":  row.CreationTime.UTC().Format(time.RFC3339),
			"user_email":     row.UserEmail.StringVal,
			"statement_type": row.StatementType.StringVal,
			"state":          row.State.StringVal,
			"wrote_table":    row.Wrote.Valid && row.Wrote.Bool,
		}
		if row.ErrorReason.Valid {
			job["error_reason"] = row.ErrorReason.StringVal
		}
		if row.TotalBytesBilled.Valid {
			job["total_bytes_billed"] = row.TotalBytesBilled.Int64
		}
		if row.TotalSlotMs.Valid {
			job["total_slot_ms"] = row.TotalSlotMs.Int64
		}
		jobs = append(jobs, job)
	}
	out, err := json.Marshal(map[string]any{"jobs": jobs})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     t.cfg.AssetMRN(classifyMetadata(md), "BigQuery", t.cfg.ProjectID, dataset, table),
		TargetKind: targetTable,
		Summary:    fmt.Sprintf("%d query jobs touched %s in the last %d days", len(jobs), label, days),
		Output:     out,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" and "not allowed here" apart from a fault without parsing messages.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok && status.Code(err) != codes.Unknown {
		return err
	}
	var apiErr *googleapi.Error
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNoChange):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &apiErr) && (apiErr.Code == http.StatusUnauthorized || apiErr.Code == http.StatusForbidden):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}
