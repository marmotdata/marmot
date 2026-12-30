package databricks

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The workspace types are the subset of the Jobs 2.2, Pipelines, SQL Warehouses and Lakeview API objects the plugin reads.

type job struct {
	JobID           int64       `json:"job_id"`
	CreatorUserName string      `json:"creator_user_name"`
	RunAsUserName   string      `json:"run_as_user_name"`
	CreatedTime     int64       `json:"created_time"`
	Settings        jobSettings `json:"settings"`
}

type jobSettings struct {
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	Tags              map[string]string `json:"tags"`
	Tasks             []jobTask         `json:"tasks"`
	Schedule          *jobSchedule      `json:"schedule"`
	MaxConcurrentRuns int               `json:"max_concurrent_runs"`
	Format            string            `json:"format"`
}

type jobSchedule struct {
	QuartzCronExpression string `json:"quartz_cron_expression"`
	TimezoneID           string `json:"timezone_id"`
	PauseStatus          string `json:"pause_status"`
}

// jobTask is one task. Each task sets exactly one of the *_task fields, which says what kind it is.
type jobTask struct {
	TaskKey         string         `json:"task_key"`
	NotebookTask    *notebookTask  `json:"notebook_task"`
	PipelineTask    *pipelineTask  `json:"pipeline_task"`
	SQLTask         *sqlTask       `json:"sql_task"`
	SparkPythonTask map[string]any `json:"spark_python_task"`
	PythonWheelTask map[string]any `json:"python_wheel_task"`
	SparkJarTask    map[string]any `json:"spark_jar_task"`
	DbtTask         map[string]any `json:"dbt_task"`
	RunJobTask      map[string]any `json:"run_job_task"`
	ConditionTask   map[string]any `json:"condition_task"`
	ForEachTask     map[string]any `json:"for_each_task"`
}

type notebookTask struct {
	NotebookPath string `json:"notebook_path"`
}

type pipelineTask struct {
	PipelineID string `json:"pipeline_id"`
}

type sqlTask struct {
	WarehouseID string `json:"warehouse_id"`
}

// kind names the task's type after its *_task field.
func (t jobTask) kind() string {
	switch {
	case t.NotebookTask != nil:
		return "notebook_task"
	case t.PipelineTask != nil:
		return "pipeline_task"
	case t.SQLTask != nil:
		return "sql_task"
	case t.SparkPythonTask != nil:
		return "spark_python_task"
	case t.PythonWheelTask != nil:
		return "python_wheel_task"
	case t.SparkJarTask != nil:
		return "spark_jar_task"
	case t.DbtTask != nil:
		return "dbt_task"
	case t.RunJobTask != nil:
		return "run_job_task"
	case t.ConditionTask != nil:
		return "condition_task"
	case t.ForEachTask != nil:
		return "for_each_task"
	}
	return "other"
}

// jobRun is a run as runs/list and runs/get return it.
type jobRun struct {
	JobID         int64        `json:"job_id"`
	RunID         int64        `json:"run_id"`
	RunName       string       `json:"run_name"`
	State         runState     `json:"state"`
	StartTime     int64        `json:"start_time"`
	EndTime       int64        `json:"end_time"`
	RunDuration   int64        `json:"run_duration"`
	Trigger       string       `json:"trigger"`
	RunType       string       `json:"run_type"`
	RunPageURL    string       `json:"run_page_url"`
	AttemptNumber int          `json:"attempt_number"`
	Tasks         []runTask    `json:"tasks"`
	RepairHistory []repairItem `json:"repair_history"`
	// failure is the error of the run's first failed task, read only for the newest failed runs.
	failure string
}

type runState struct {
	LifeCycleState string `json:"life_cycle_state"`
	ResultState    string `json:"result_state"`
	StateMessage   string `json:"state_message"`
}

type runTask struct {
	RunID     int64    `json:"run_id"`
	TaskKey   string   `json:"task_key"`
	State     runState `json:"state"`
	StartTime int64    `json:"start_time"`
	EndTime   int64    `json:"end_time"`
}

type repairItem struct {
	Type string `json:"type"`
	ID   int64  `json:"id"`
}

// active reports whether the run has not finished.
func (r jobRun) active() bool {
	switch r.State.LifeCycleState {
	case "TERMINATED", "SKIPPED", "INTERNAL_ERROR":
		return false
	}
	return r.State.LifeCycleState != ""
}

type pipelineStatus struct {
	PipelineID string `json:"pipeline_id"`
	Name       string `json:"name"`
}

type pipelineDetail struct {
	PipelineID      string       `json:"pipeline_id"`
	Name            string       `json:"name"`
	State           string       `json:"state"`
	CreatorUserName string       `json:"creator_user_name"`
	RunAsUserName   string       `json:"run_as_user_name"`
	LastModified    int64        `json:"last_modified"`
	Spec            pipelineSpec `json:"spec"`
	LatestUpdates   []struct {
		UpdateID     string `json:"update_id"`
		State        string `json:"state"`
		CreationTime string `json:"creation_time"`
	} `json:"latest_updates"`
}

type pipelineSpec struct {
	Catalog     string            `json:"catalog"`
	Target      string            `json:"target"`
	Schema      string            `json:"schema"`
	Continuous  bool              `json:"continuous"`
	Development bool              `json:"development"`
	Channel     string            `json:"channel"`
	Edition     string            `json:"edition"`
	Photon      bool              `json:"photon"`
	Serverless  bool              `json:"serverless"`
	Libraries   []pipelineLibrary `json:"libraries"`
}

type pipelineLibrary struct {
	Notebook *struct {
		Path string `json:"path"`
	} `json:"notebook"`
	File *struct {
		Path string `json:"path"`
	} `json:"file"`
}

type warehouse struct {
	ID                      string `json:"id"`
	Name                    string `json:"name"`
	ClusterSize             string `json:"cluster_size"`
	MinNumClusters          int    `json:"min_num_clusters"`
	MaxNumClusters          int    `json:"max_num_clusters"`
	AutoStopMins            int    `json:"auto_stop_mins"`
	CreatorName             string `json:"creator_name"`
	State                   string `json:"state"`
	WarehouseType           string `json:"warehouse_type"`
	EnableServerlessCompute bool   `json:"enable_serverless_compute"`
	EnablePhoton            bool   `json:"enable_photon"`
	Channel                 *struct {
		Name string `json:"name"`
	} `json:"channel"`
	Tags *struct {
		CustomTags []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"custom_tags"`
	} `json:"tags"`
}

type dashboard struct {
	DashboardID    string `json:"dashboard_id"`
	DisplayName    string `json:"display_name"`
	Path           string `json:"path"`
	ParentPath     string `json:"parent_path"`
	CreateTime     string `json:"create_time"`
	UpdateTime     string `json:"update_time"`
	WarehouseID    string `json:"warehouse_id"`
	LifecycleState string `json:"lifecycle_state"`
}

func (c *client) listJobs(ctx context.Context) ([]job, error) {
	return list[job](ctx, c, pager{
		path: "/api/2.2/jobs/list", itemsKey: "jobs", sizeKey: "limit", tokenKey: "page_token",
		query: url.Values{"expand_tasks": {"true"}}, stopOnHasMore: true,
	})
}

// listRuns returns a job's most recent runs, newest first, up to limit.
func (c *client) listRuns(ctx context.Context, jobID int64, limit int, activeOnly bool) ([]jobRun, error) {
	q := url.Values{"job_id": {strconv.FormatInt(jobID, 10)}, "limit": {strconv.Itoa(limit)}}
	if activeOnly {
		q.Set("active_only", "true")
	}
	var page struct {
		Runs []jobRun `json:"runs"`
	}
	if err := c.get(ctx, "/api/2.2/jobs/runs/list", q, &page); err != nil {
		return nil, err
	}
	return page.Runs, nil
}

func (c *client) listPipelines(ctx context.Context) ([]pipelineStatus, error) {
	return list[pipelineStatus](ctx, c, pager{path: "/api/2.0/pipelines", itemsKey: "statuses", sizeKey: "max_results", tokenKey: "page_token"})
}

func (c *client) getPipeline(ctx context.Context, id string) (*pipelineDetail, error) {
	var p pipelineDetail
	if err := c.get(ctx, "/api/2.0/pipelines/"+url.PathEscape(id), nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (c *client) listWarehouses(ctx context.Context) ([]warehouse, error) {
	return list[warehouse](ctx, c, pager{path: "/api/2.0/sql/warehouses", itemsKey: "warehouses", tokenKey: "page_token"})
}

func (c *client) getWarehouse(ctx context.Context, id string) (*warehouse, error) {
	var w warehouse
	if err := c.get(ctx, "/api/2.0/sql/warehouses/"+url.PathEscape(id), nil, &w); err != nil {
		return nil, err
	}
	return &w, nil
}

func (c *client) listDashboards(ctx context.Context) ([]dashboard, error) {
	return list[dashboard](ctx, c, pager{path: "/api/2.0/lakeview/dashboards", itemsKey: "dashboards", sizeKey: "page_size", tokenKey: "page_token"})
}

func (d *discovery) discoverJobs(ctx context.Context) error {
	jobs, err := d.client.listJobs(ctx)
	if err != nil {
		return fmt.Errorf("listing jobs: %w", err)
	}
	for _, j := range jobs {
		asset := d.jobAsset(j)
		d.addAsset(asset)
		d.jobMRNs[j.JobID] = *asset.MRN
		for _, t := range j.Settings.Tasks {
			if t.PipelineTask != nil && t.PipelineTask.PipelineID != "" {
				d.jobPipelines[j.JobID] = append(d.jobPipelines[j.JobID], t.PipelineTask.PipelineID)
			}
		}
		if d.config.IncludeRunHistory {
			runs, err := d.client.listRuns(ctx, j.JobID, d.config.RunHistoryLimit, false)
			if err != nil {
				return fmt.Errorf("listing runs of job %d: %w", j.JobID, err)
			}
			d.readRunErrors(ctx, runs)
			if history := runHistory(*asset.MRN, j, runs); len(history.Runs) > 0 {
				d.runHistory = append(d.runHistory, history)
			}
		}
	}
	return nil
}

func (d *discovery) jobAsset(j job) pluginsdk.Asset {
	id := strconv.FormatInt(j.JobID, 10)
	s := j.Settings
	metadata := map[string]any{"job_id": id}
	setString(metadata, "creator", j.CreatorUserName)
	setString(metadata, "run_as", j.RunAsUserName)
	setMillis(metadata, "created_at", j.CreatedTime)
	setString(metadata, "format", s.Format)
	if s.MaxConcurrentRuns > 0 {
		metadata["max_concurrent_runs"] = s.MaxConcurrentRuns
	}
	if s.Schedule != nil {
		setString(metadata, "schedule", s.Schedule.QuartzCronExpression)
		setString(metadata, "schedule_timezone", s.Schedule.TimezoneID)
		setString(metadata, "schedule_pause_status", s.Schedule.PauseStatus)
	}
	if len(s.Tags) > 0 {
		metadata["job_tags"] = s.Tags
	}
	metadata["task_count"] = len(s.Tasks)
	var kinds, notebooks, warehouses []string
	for _, t := range s.Tasks {
		if k := t.kind(); !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
		if t.NotebookTask != nil && t.NotebookTask.NotebookPath != "" && !slices.Contains(notebooks, t.NotebookTask.NotebookPath) {
			notebooks = append(notebooks, t.NotebookTask.NotebookPath)
		}
		if t.SQLTask != nil && t.SQLTask.WarehouseID != "" && !slices.Contains(warehouses, t.SQLTask.WarehouseID) {
			warehouses = append(warehouses, t.SQLTask.WarehouseID)
		}
	}
	sort.Strings(kinds)
	if len(kinds) > 0 {
		metadata["task_types"] = kinds
	}
	if len(notebooks) > 0 {
		metadata["notebook_paths"] = notebooks
	}
	if len(warehouses) > 0 {
		metadata["warehouse_ids"] = warehouses
	}
	name := s.Name
	if name == "" {
		name = id
	}
	return d.newAsset("Job", provider, d.workspaceMRN("Job", id), name, s.Description, metadata)
}

// runHistory turns a job's runs into start and end events, oldest first. A run still going has only its start.
func runHistory(jobMRN string, j job, runs []jobRun) pluginsdk.AssetRunHistory {
	history := pluginsdk.AssetRunHistory{AssetMRN: jobMRN}
	sorted := slices.Clone(runs)
	sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].StartTime < sorted[b].StartTime })
	for _, r := range sorted {
		if r.StartTime <= 0 {
			continue
		}
		runID := strconv.FormatInt(r.RunID, 10)
		facets := map[string]any{"run_id": runID, "job_id": strconv.FormatInt(j.JobID, 10)}
		setString(facets, "trigger", r.Trigger)
		setString(facets, "run_type", r.RunType)
		setString(facets, "run_page_url", r.RunPageURL)
		history.Runs = append(history.Runs, pluginsdk.RunHistoryEvent{
			RunID: runID, JobNamespace: "databricks", JobName: j.Settings.Name,
			EventType: "START", EventTime: time.UnixMilli(r.StartTime).UTC(), RunFacets: facets,
		})
		if r.active() || r.EndTime <= 0 {
			continue
		}
		end := map[string]any{}
		for k, v := range facets {
			end[k] = v
		}
		setString(end, "result_state", r.State.ResultState)
		if runEventType(r.State.ResultState) == "FAIL" {
			withRunError(end, cmp.Or(r.failure, r.State.StateMessage))
		}
		history.Runs = append(history.Runs, pluginsdk.RunHistoryEvent{
			RunID: runID, JobNamespace: "databricks", JobName: j.Settings.Name,
			EventType: runEventType(r.State.ResultState), EventTime: time.UnixMilli(r.EndTime).UTC(), RunFacets: end,
		})
	}
	return history
}

// runEventType maps a run's result to the OpenLineage event type Marmot's run history uses.
func runEventType(resultState string) string {
	switch resultState {
	case "SUCCESS", "SUCCESS_WITH_FAILURES":
		return "COMPLETE"
	case "CANCELED", "EXCLUDED", "UPSTREAM_CANCELED", "DISABLED":
		return "ABORT"
	}
	return "FAIL"
}

func (d *discovery) discoverPipelines(ctx context.Context) error {
	pipelines, err := d.client.listPipelines(ctx)
	if err != nil {
		return fmt.Errorf("listing pipelines: %w", err)
	}
	for _, p := range pipelines {
		detail, err := d.client.getPipeline(ctx, p.PipelineID)
		if err != nil {
			return fmt.Errorf("reading pipeline %s: %w", p.PipelineID, err)
		}
		asset := d.pipelineAsset(*detail)
		d.addAsset(asset)
		d.pipelineMRNs[detail.PipelineID] = *asset.MRN
	}
	return nil
}

func (d *discovery) pipelineAsset(p pipelineDetail) pluginsdk.Asset {
	s := p.Spec
	metadata := map[string]any{
		"pipeline_id": p.PipelineID,
		"continuous":  s.Continuous,
		"development": s.Development,
		"serverless":  s.Serverless,
	}
	setString(metadata, "catalog", s.Catalog)
	// Pipelines publish to a schema named in "schema", or in "target" by older pipelines.
	target := s.Schema
	if target == "" {
		target = s.Target
	}
	setString(metadata, "target_schema", target)
	setString(metadata, "channel", s.Channel)
	setString(metadata, "edition", s.Edition)
	setString(metadata, "creator", p.CreatorUserName)
	setString(metadata, "run_as", p.RunAsUserName)
	var libraries []string
	for _, l := range s.Libraries {
		switch {
		case l.Notebook != nil && l.Notebook.Path != "":
			libraries = append(libraries, l.Notebook.Path)
		case l.File != nil && l.File.Path != "":
			libraries = append(libraries, l.File.Path)
		}
	}
	if len(libraries) > 0 {
		metadata["libraries"] = libraries
	}
	name := p.Name
	if name == "" {
		name = p.PipelineID
	}
	return d.newAsset("Pipeline", provider, d.workspaceMRN("Pipeline", p.PipelineID), name, "", metadata)
}

func (d *discovery) discoverWarehouses(ctx context.Context) error {
	warehouses, err := d.client.listWarehouses(ctx)
	if err != nil {
		return fmt.Errorf("listing SQL warehouses: %w", err)
	}
	for _, w := range warehouses {
		d.addAsset(d.warehouseAsset(w))
	}
	return nil
}

// warehouseAsset leaves out the state, cluster count and session count, which change while the warehouse runs and would rewrite the asset on every run.
func (d *discovery) warehouseAsset(w warehouse) pluginsdk.Asset {
	metadata := map[string]any{
		"warehouse_id": w.ID,
		"serverless":   w.EnableServerlessCompute,
		"photon":       w.EnablePhoton,
	}
	setString(metadata, "cluster_size", w.ClusterSize)
	setString(metadata, "warehouse_type", w.WarehouseType)
	setString(metadata, "creator", w.CreatorName)
	if w.MinNumClusters > 0 {
		metadata["min_num_clusters"] = w.MinNumClusters
	}
	if w.MaxNumClusters > 0 {
		metadata["max_num_clusters"] = w.MaxNumClusters
	}
	if w.AutoStopMins > 0 {
		metadata["auto_stop_mins"] = w.AutoStopMins
	}
	if w.Channel != nil {
		setString(metadata, "channel", w.Channel.Name)
	}
	if w.Tags != nil && len(w.Tags.CustomTags) > 0 {
		tags := map[string]string{}
		for _, t := range w.Tags.CustomTags {
			tags[t.Key] = t.Value
		}
		metadata["warehouse_tags"] = tags
	}
	name := w.Name
	if name == "" {
		name = w.ID
	}
	return d.newAsset("Warehouse", provider, d.workspaceMRN("Warehouse", w.ID), name, "", metadata)
}

func (d *discovery) discoverDashboards(ctx context.Context) error {
	dashboards, err := d.client.listDashboards(ctx)
	if err != nil {
		return fmt.Errorf("listing dashboards: %w", err)
	}
	for _, db := range dashboards {
		asset := d.dashboardAsset(db)
		d.addAsset(asset)
		d.dashboardMRNs[db.DashboardID] = *asset.MRN
	}
	return nil
}

func (d *discovery) dashboardAsset(db dashboard) pluginsdk.Asset {
	metadata := map[string]any{"dashboard_id": db.DashboardID}
	setString(metadata, "path", db.Path)
	setString(metadata, "parent_path", db.ParentPath)
	setString(metadata, "warehouse_id", db.WarehouseID)
	setString(metadata, "lifecycle_state", db.LifecycleState)
	setString(metadata, "created_at", db.CreateTime)
	setString(metadata, "updated_at", db.UpdateTime)
	name := db.DisplayName
	if name == "" {
		name = db.DashboardID
	}
	return d.newAsset("Dashboard", provider, d.workspaceMRN("Dashboard", db.DashboardID), name, "", metadata)
}
