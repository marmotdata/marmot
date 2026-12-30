// Package prefect discovers flows, tasks and run history from Prefect
// Cloud or a self-hosted Prefect server.
package prefect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
	"github.com/rs/zerolog/log"
)

// provider is the exact service name every Prefect asset is filed under.
const provider = "Prefect"

// Config for the Prefect plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Host       string `json:"host" description:"Prefect API URL, for example http://localhost:4200/api; /api is added when it is left off. For Prefect Cloud, use the workspace URL, https://api.prefect.cloud/api/accounts/<account>/workspaces/<workspace>." validate:"required,url"`
	APIKey     string `json:"api_key" label:"API Key" description:"Prefect Cloud API key" sensitive:"true"`
	AuthString string `json:"auth_string" group:"Authentication" description:"Credentials for a self-hosted server with authentication enabled, as user:password. Leave empty for a server without authentication." sensitive:"true"`

	VerifySSL bool `json:"verify_ssl" group:"Authentication" label:"Verify SSL" description:"Check the server's TLS certificate" default:"true"`

	IncludeTasks       bool `json:"include_tasks" group:"Discovery" description:"Discover the tasks of each flow's most recent run" default:"true"`
	IncludeDeployments bool `json:"include_deployments" group:"Discovery" description:"Read deployments for schedules, tags and descriptions" default:"true"`
	IncludeRunHistory  bool `json:"include_run_history" group:"Discovery" description:"Record recent flow runs as run history" default:"true"`
	// Not omitempty: Prefect answers a limit of 0 with an empty list, so an
	// explicit 0 would quietly discover nothing instead of failing.
	RunHistoryLimit int `json:"run_history_limit" group:"Advanced" description:"How many recent runs to read per flow" default:"10" validate:"min=1,max=100"`

	// Tools bounds which deployments the write tools may change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which deployments tools may pause, resume and trigger, and whose flow runs they may cancel. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

var _ = `
host: "http://localhost:4200/api"
auth_string: "admin:password"
include_tasks: true
include_run_history: true
run_history_limit: 10
tags:
  - "prefect"
  - "orchestration"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "prefect",
		MarmotVersion: ">=0.13.0",
		Name:          "Prefect",
		Description:   "Discover flows, tasks and run history from Prefect Cloud or a self-hosted Prefect server",
		Icon:          "prefect",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Run History", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(PrefectPipelineFields{}, "Pipeline",
				"The metadata fields the Prefect plugin emits for a flow (Pipeline) asset."),
			pluginsdk.AssetSchemaOf(PrefectTaskFields{}, "Task",
				"The metadata fields for a Task asset."),
			pluginsdk.AssetSchemaOf(PrefectRunFacetFields{}, "Run Facet",
				"The facets attached to each run-history event of a Pipeline asset."),
		},
	}
}

// Source represents the Prefect plugin.
type Source struct {
	config *Config
	client *Client
}

// Validate validates and normalises the plugin configuration.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config
	return rawConfig, nil
}

// parseConfig reads, defaults and checks a config without touching the Source, for the tools and the trigger, which each run in a fresh plugin process.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}

	pluginsdk.ApplyDefaults(config, rawConfig)

	host, err := normaliseHost(config.Host)
	if err != nil {
		return nil, err
	}
	config.Host = host

	if config.APIKey != "" && config.AuthString != "" {
		return nil, errors.New("set either api_key (Prefect Cloud) or auth_string (self-hosted), not both")
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}

	return config, nil
}

// clientFor builds a client for the configured server.
func clientFor(config *Config) *Client {
	return NewClient(ClientConfig{
		BaseURL:    config.Host,
		APIKey:     config.APIKey,
		AuthString: config.AuthString,
		VerifySSL:  config.VerifySSL,
	})
}

// Discover discovers Prefect flows, their tasks and their recent runs.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot
	// rely on state set by an earlier Validate call.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	s.client = clientFor(s.config)

	if err := s.client.Ping(ctx); err != nil {
		return nil, fmt.Errorf("reaching the Prefect API: %w", err)
	}

	flows, err := s.client.ListFlows(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing flows: %w", err)
	}

	log.Debug().Int("count", len(flows)).Msg("Found Prefect flows")

	run := &discovery{source: s, now: time.Now()}
	for _, flow := range flows {
		if err := run.flow(ctx, flow); err != nil {
			return nil, err
		}
	}

	log.Info().
		Int("assets", len(run.assets)).
		Int("lineages", len(run.lineage)).
		Int("run_history", len(run.runHistory)).
		Msg("Prefect discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:       run.assets,
		Lineage:      run.lineage,
		RunHistory:   run.runHistory,
		ZoneBindings: zoneBindings(s.config),
	}, nil
}

// discovery accumulates the result of one Discover call.
type discovery struct {
	source     *Source
	assets     []pluginsdk.Asset
	lineage    []pluginsdk.LineageEdge
	runHistory []pluginsdk.AssetRunHistory

	now time.Time

	// eventsAPIMissing is set once /events/filter answers 404, so later flows do not ask again.
	eventsAPIMissing bool

	// assetsAPIMissing is set once a flow run's materializations answer
	// 404. Only Prefect Cloud has an Assets API, and a self-hosted server
	// answers 404 for every flow run, so one 404 is enough to stop asking.
	assetsAPIMissing bool
}

// flow discovers one flow: its Pipeline asset, the tasks of its latest
// run, and its recent runs. A failure reading one flow's detail is logged
// and skipped so the rest of the workspace still lands in the catalog. A failed read of its asset events fails the run instead, because sending the flow without them would withdraw its lineage.
func (d *discovery) flow(ctx context.Context, flow Flow) error {
	config := d.source.config

	var deployments []Deployment
	if config.IncludeDeployments {
		found, err := d.source.client.ListDeployments(ctx, flow.ID)
		if err != nil {
			log.Warn().Err(err).Str("flow", flow.Name).Msg("Failed to list deployments")
		} else {
			deployments = found
		}
	}

	var runs []FlowRun
	if limit := d.source.runsToFetch(); limit > 0 {
		found, err := d.source.client.ListFlowRuns(ctx, flow.ID, limit)
		if err != nil {
			log.Warn().Err(err).Str("flow", flow.Name).Msg("Failed to list flow runs")
		} else {
			runs = found
		}
	}

	pipeline := d.source.pipelineAsset(flow, deployments, runs)
	d.assets = append(d.assets, pipeline)
	pipelineMRN := *pipeline.MRN

	if config.IncludeTasks && len(runs) > 0 {
		taskRuns, err := d.source.client.ListTaskRuns(ctx, runs[0].ID)
		if err != nil {
			log.Warn().Err(err).Str("flow", flow.Name).Str("flow_run", runs[0].ID).
				Msg("Failed to list task runs")
		} else {
			assets, edges := d.source.taskAssets(flow.Name, pipelineMRN, taskRuns)
			d.assets = append(d.assets, assets...)
			d.lineage = append(d.lineage, edges...)
		}
	}

	if config.IncludeRunHistory && len(runs) > 0 {
		history := d.source.runHistory(pipelineMRN, flow.Name, deployments, runs)
		if len(history.Runs) > 0 {
			d.runHistory = append(d.runHistory, history)
		}
	}

	var assetEdges []pluginsdk.LineageEdge
	if len(runs) > 0 && !d.assetsAPIMissing {
		assetEdges = append(assetEdges, d.materializationLineage(ctx, pipelineMRN, runs[0].ID)...)
	}

	if !d.eventsAPIMissing {
		events, err := d.source.client.listAssetEvents(ctx, flow.ID, d.now)
		switch {
		case errors.Is(err, errNotFound):
			d.eventsAPIMissing = true
			log.Debug().Msg("No events API on this server, skipping asset event lineage")
		case err != nil:
			return fmt.Errorf("reading the asset events of flow %s: %w", flow.Name, err)
		default:
			assetEdges = append(assetEdges, assetEventEdges(pipelineMRN, events)...)
		}
	}

	d.lineage = append(d.lineage, uniqueEdges(assetEdges)...)
	return nil
}

// assetEventEdges turns a flow's asset events into lineage: an asset a run read, or built a materialization from, feeds the flow, and an asset it materialized is produced by it.
func assetEventEdges(pipelineMRN string, events []assetEvent) []pluginsdk.LineageEdge {
	var materializations []AssetMaterialization
	for _, event := range events {
		key := event.Resource["prefect.resource.id"]
		switch event.Event {
		case eventAssetMaterialized:
			m := AssetMaterialization{AssetKey: key}
			for _, related := range event.Related {
				if related["prefect.resource.role"] == "asset" {
					m.UpstreamAssets = append(m.UpstreamAssets, related["prefect.resource.id"])
				}
			}
			materializations = append(materializations, m)
		case eventAssetReferenced:
			materializations = append(materializations, AssetMaterialization{UpstreamAssets: []string{key}})
		}
	}
	return materializationEdges(pipelineMRN, materializations)
}

// uniqueEdges drops repeated edges, keeping the first.
func uniqueEdges(edges []pluginsdk.LineageEdge) []pluginsdk.LineageEdge {
	seen := make(map[string]struct{}, len(edges))
	out := make([]pluginsdk.LineageEdge, 0, len(edges))
	for _, e := range edges {
		key := e.Source + "\x00" + e.Target + "\x00" + e.Type
		if _, done := seen[key]; done {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, e)
	}
	return out
}

// materializationLineage reads the assets one flow run wrote and turns
// them into edges to the tables and buckets other Marmot plugins own.
func (d *discovery) materializationLineage(ctx context.Context, pipelineMRN, flowRunID string) []pluginsdk.LineageEdge {
	materializations, err := d.source.client.ListAssetMaterializations(ctx, flowRunID)
	if err != nil {
		if errors.Is(err, errNotFound) {
			d.assetsAPIMissing = true
			log.Debug().Msg("No Assets API on this server, skipping materialization lineage")
			return nil
		}
		log.Warn().Err(err).Str("flow_run", flowRunID).Msg("Failed to read asset materializations")
		return nil
	}

	return materializationEdges(pipelineMRN, materializations)
}

// runsToFetch is how many recent runs a flow needs. Tasks are read from
// the latest run, so one run is still fetched when run history is off.
func (s *Source) runsToFetch() int {
	if s.config.IncludeRunHistory {
		return s.config.RunHistoryLimit
	}
	if s.config.IncludeTasks {
		return 1
	}
	return 0
}

// pipelineMRN builds the MRN of a flow. Every MRN, including the ends of lineage edges, goes through these helpers so it always matches the asset it names.
func (s *Source) pipelineMRN(flowName string) string {
	return s.config.AssetMRN("Pipeline", provider, flowName)
}

// taskMRN builds the MRN of a task, which is addressed by its flow and its cleaned name.
func (s *Source) taskMRN(flowName, task string) string {
	return s.config.AssetMRN("Task", provider, flowName, task)
}

// pipelineAsset builds the Pipeline asset for one flow.
func (s *Source) pipelineAsset(flow Flow, deployments []Deployment, runs []FlowRun) pluginsdk.Asset {
	metadata := map[string]any{
		"flow_id": flow.ID,
	}
	addNonEmpty(metadata, "created", flow.Created)
	addNonEmpty(metadata, "updated", flow.Updated)
	if len(flow.Labels) > 0 {
		metadata["labels"] = flow.Labels
	}

	tags := append([]string{}, flow.Tags...)

	var description *string
	if len(deployments) > 0 {
		// Deployments come back newest first, so the first one is the
		// current shape of the flow: its description and its code path.
		newest := deployments[0]

		metadata["deployment_count"] = len(deployments)
		metadata["deployments"] = deploymentNames(deployments)
		metadata["paused"] = newest.Paused
		addNonEmpty(metadata, "entrypoint", newest.Entrypoint)

		if schedules := activeSchedules(deployments); len(schedules) > 0 {
			metadata["schedules"] = schedules
		}
		if pools := workPools(deployments); len(pools) > 0 {
			metadata["work_pools"] = pools
		}
		if newest.Description != "" {
			description = &newest.Description
		}
		for _, deployment := range deployments {
			tags = append(tags, deployment.Tags...)
		}
	}

	if len(runs) > 0 {
		latest := runs[0]
		addNonEmpty(metadata, "last_run_state", stateOf(latest))
		addNonEmpty(metadata, "last_run_at", firstNonEmpty(latest.StartTime, latest.ExpectedStartTime))
		metadata["run_count"] = len(runs)
		metadata["success_rate"] = successRate(runs)
	}

	tags = unique(tags)
	if len(tags) > 0 {
		metadata["tags"] = tags
	}

	link := flowURL(s.config.Host, flow.ID)
	addNonEmpty(metadata, "url", link)

	name := flow.Name
	mrnValue := s.pipelineMRN(name)

	asset := pluginsdk.Asset{
		Name:        &name,
		MRN:         &mrnValue,
		Type:        "Pipeline",
		Providers:   []string{provider},
		Description: description,
		Metadata:    metadata,
		Tags:        append(tags, pluginsdk.InterpolateTags(s.config.Tags, metadata)...),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}

	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Open in Prefect", URL: link}}
	}

	return asset
}

// discoveredTask is one task of a flow, folded together from every run of
// that task in a single flow run.
type discoveredTask struct {
	Name      string
	Key       string
	LastState string
	LastRunAt string
	RunCount  int
	Tags      []string
}

// taskAssets builds a Task asset per distinct task in one flow run, plus
// the edges that hold the flow together: the Pipeline contains each task,
// and a task that consumed another task's result depends on it.
func (s *Source) taskAssets(flowName, pipelineMRN string, taskRuns []TaskRun) ([]pluginsdk.Asset, []pluginsdk.LineageEdge) {
	tasks, namesByRunID := foldTaskRuns(taskRuns)

	assets := make([]pluginsdk.Asset, 0, len(tasks))
	edges := make([]pluginsdk.LineageEdge, 0, len(tasks))

	for _, task := range tasks {
		assets = append(assets, s.taskAsset(flowName, task))
		edges = append(edges, pluginsdk.LineageEdge{
			Source: pipelineMRN,
			Target: s.taskMRN(flowName, task.Name),
			Type:   "CONTAINS",
		})
	}

	return assets, append(edges, s.dependencyEdges(flowName, taskRuns, namesByRunID)...)
}

// taskAsset builds the Task asset for one task of a flow.
func (s *Source) taskAsset(flowName string, task discoveredTask) pluginsdk.Asset {
	metadata := map[string]any{
		"task_key":  task.Key,
		"flow":      flowName,
		"run_count": task.RunCount,
	}
	addNonEmpty(metadata, "last_state", task.LastState)
	addNonEmpty(metadata, "last_run_at", task.LastRunAt)
	if len(task.Tags) > 0 {
		metadata["tags"] = task.Tags
	}

	name := task.Name
	mrnValue := s.taskMRN(flowName, name)

	return pluginsdk.Asset{
		Name:         &name,
		MRN:          &mrnValue,
		PreviousMRNs: []string{mrn.New("Task", provider, legacyTaskName(flowName, task.Name))},
		Type:         "Task",
		Providers:    []string{provider},
		Metadata:     metadata,
		Tags:         append(append([]string{}, task.Tags...), pluginsdk.InterpolateTags(s.config.Tags, metadata)...),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

// runHistory converts a flow's recent runs into run-history events.
func (s *Source) runHistory(pipelineMRN, flowName string, deployments []Deployment, runs []FlowRun) pluginsdk.AssetRunHistory {
	deploymentNames := make(map[string]string, len(deployments))
	for _, deployment := range deployments {
		deploymentNames[deployment.ID] = deployment.Name
	}

	var events []pluginsdk.RunHistoryEvent

	for _, run := range runs {
		facets := map[string]any{
			"run_name":        run.Name,
			"total_run_time":  run.TotalRunTime,
			"parameter_count": len(run.Parameters),
		}
		addNonEmpty(facets, "state_name", run.StateName)
		addNonEmpty(facets, "deployment", deploymentNames[run.DeploymentID])

		started := parseTime(firstNonEmpty(run.StartTime, run.ExpectedStartTime))
		finished := parseTime(run.EndTime)
		if finished.IsZero() && run.State != nil {
			finished = parseTime(run.State.Timestamp)
		}
		if finished.IsZero() {
			finished = started
		}

		if started.IsZero() && finished.IsZero() {
			log.Debug().Str("flow_run", run.ID).Msg("Skipping run with no timestamps")
			continue
		}

		newEvent := func(eventType string, at time.Time) pluginsdk.RunHistoryEvent {
			return pluginsdk.RunHistoryEvent{
				RunID:        run.ID,
				JobNamespace: "prefect",
				JobName:      flowName,
				EventType:    eventType,
				EventTime:    at,
				RunFacets:    facets,
			}
		}

		if !started.IsZero() {
			events = append(events, newEvent("START", started))
		}
		if !finished.IsZero() {
			ended := newEvent(eventTypeForState(stateOf(run)), finished)
			if ended.EventType == "FAIL" && run.State != nil {
				ended.RunFacets = maps.Clone(facets)
				withRunError(ended.RunFacets, run.State.Message)
			}
			events = append(events, ended)
		}
	}

	return pluginsdk.AssetRunHistory{AssetMRN: pipelineMRN, Runs: events}
}

// taskKeyHash matches the hash Prefect appends to a task key.
var taskKeyHash = regexp.MustCompile(`-[0-9a-f]{8}$`)

// taskName turns a Prefect task key into the name a person reads.
//
// Prefect writes a task key as "<function name>-<8 hex digits>", where the
// digits are derived from the task's source. Keeping them would rename the
// asset every time somebody edits the task, so they are dropped. Two tasks
// whose functions share a name therefore land on one asset; their task
// keys stay in metadata.
func taskName(taskKey string) string {
	return taskKeyHash.ReplaceAllString(taskKey, "")
}

// legacyTaskName is the name earlier releases gave a task, with the flow folded in.
func legacyTaskName(flowName, task string) string {
	return flowName + "/" + task
}

// foldTaskRuns groups a flow run's task runs into one entry per task,
// and maps each task run id to the task name it belongs to so inputs can
// be resolved. A task called several times in one run contributes one
// task, the way a flow stays one Pipeline across many runs.
func foldTaskRuns(taskRuns []TaskRun) ([]discoveredTask, map[string]string) {
	namesByRunID := make(map[string]string, len(taskRuns))
	byName := make(map[string]*discoveredTask, len(taskRuns))
	var order []string

	for _, taskRun := range taskRuns {
		key := firstNonEmpty(taskRun.TaskKey, taskRun.Name, taskRun.ID)
		name := taskName(key)
		namesByRunID[taskRun.ID] = name

		task, seen := byName[name]
		if !seen {
			task = &discoveredTask{Name: name, Key: key}
			byName[name] = task
			order = append(order, name)
		}

		task.RunCount++
		task.Tags = unique(append(task.Tags, taskRun.Tags...))

		// The API returns task runs newest first, so the first run seen for
		// a task is its most recent one.
		if task.LastState == "" {
			task.LastState = taskRun.StateType
			task.LastRunAt = firstNonEmpty(taskRun.StartTime, taskRun.ExpectedStartTime)
		}
	}

	tasks := make([]discoveredTask, 0, len(order))
	for _, name := range order {
		tasks = append(tasks, *byName[name])
	}

	return tasks, namesByRunID
}

// dependencyEdges reads each task run's inputs and emits an edge from the
// task that produced a value to the task that consumed it.
func (s *Source) dependencyEdges(flowName string, taskRuns []TaskRun, namesByRunID map[string]string) []pluginsdk.LineageEdge {
	var edges []pluginsdk.LineageEdge
	seen := make(map[string]struct{})

	for _, taskRun := range taskRuns {
		target, ok := namesByRunID[taskRun.ID]
		if !ok {
			continue
		}

		for _, refs := range taskRun.TaskInputs {
			for _, ref := range refs {
				// A constant or a flow parameter is also listed as an input,
				// but only another task run carries an id.
				source, ok := namesByRunID[ref.ID]
				if !ok || source == target {
					continue
				}

				pair := source + "->" + target
				if _, done := seen[pair]; done {
					continue
				}
				seen[pair] = struct{}{}

				edges = append(edges, pluginsdk.LineageEdge{
					Source: s.taskMRN(flowName, source),
					Target: s.taskMRN(flowName, target),
					Type:   "DEPENDS_ON",
				})
			}
		}
	}

	return edges
}

// eventTypeForState maps a Prefect run state to the run-history event
// types Marmot stores.
func eventTypeForState(state string) string {
	switch strings.ToUpper(state) {
	case "COMPLETED":
		return "COMPLETE"
	case "FAILED", "CRASHED":
		return "FAIL"
	case "CANCELLED", "CANCELLING":
		return "ABORT"
	case "RUNNING", "PENDING", "PAUSED":
		return "RUNNING"
	default:
		return "OTHER"
	}
}

// stateOf reads a run's state, preferring the flat field and falling back
// to the nested state object.
func stateOf(run FlowRun) string {
	if run.StateType != "" {
		return run.StateType
	}
	if run.State != nil {
		return run.State.Type
	}
	return ""
}

// successRate is the percentage of the fetched runs that completed.
func successRate(runs []FlowRun) float64 {
	if len(runs) == 0 {
		return 0
	}

	completed := 0
	for _, run := range runs {
		if strings.EqualFold(stateOf(run), "COMPLETED") {
			completed++
		}
	}

	return float64(completed) / float64(len(runs)) * 100
}

// deploymentNames lists the deployments of a flow, newest first.
func deploymentNames(deployments []Deployment) []string {
	names := make([]string, 0, len(deployments))
	for _, deployment := range deployments {
		if deployment.Name != "" {
			names = append(names, deployment.Name)
		}
	}
	return names
}

// activeSchedules describes the schedules that will actually fire, as the
// cron, interval or recurrence rule a person would recognise.
func activeSchedules(deployments []Deployment) []string {
	var schedules []string

	for _, deployment := range deployments {
		for _, entry := range deployment.Schedules {
			if !entry.Active || entry.Schedule == nil {
				continue
			}
			switch {
			case entry.Schedule.Cron != "":
				schedules = append(schedules, entry.Schedule.Cron)
			case entry.Schedule.Interval > 0:
				schedules = append(schedules, fmt.Sprintf("every %gs", entry.Schedule.Interval))
			case entry.Schedule.RRule != "":
				schedules = append(schedules, entry.Schedule.RRule)
			}
		}
	}

	return unique(schedules)
}

// workPools lists the work pools the flow's deployments run on.
func workPools(deployments []Deployment) []string {
	pools := make([]string, 0, len(deployments))
	for _, deployment := range deployments {
		if deployment.WorkPoolName != "" {
			pools = append(pools, deployment.WorkPoolName)
		}
	}
	return unique(pools)
}

// cloudWorkspace matches the account and workspace ids in a Prefect Cloud
// API URL.
var cloudWorkspace = regexp.MustCompile(`/accounts/([^/]+)/workspaces/([^/]+)`)

// flowURL is the address of a flow in the Prefect UI. Cloud serves its UI
// on a different host to its API, so the account and workspace ids are
// read back out of the configured API URL.
func flowURL(host, flowID string) string {
	if match := cloudWorkspace.FindStringSubmatch(host); match != nil {
		return fmt.Sprintf("https://app.prefect.cloud/account/%s/workspace/%s/flows/flow/%s",
			match[1], match[2], flowID)
	}

	base := strings.TrimSuffix(host, "/api")
	if base == "" {
		return ""
	}

	return base + "/flows/flow/" + flowID
}

// normaliseHost drops a trailing slash and adds the /api path people
// leave off when they copy the address of the Prefect UI.
func normaliseHost(host string) (string, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(host), "/")
	if trimmed == "" {
		// Leave it empty so the required check reports the missing field.
		return "", nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("host is not a URL: %w", err)
	}

	// go-playground's url check passes "localhost:4200", reading the name
	// as the scheme, so the scheme is checked here instead. Without it the
	// failure only surfaces on the first request.
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("host must start with http:// or https://, got %q", host)
	}

	if strings.HasPrefix(strings.TrimPrefix(parsed.Path, "/"), "api") {
		return trimmed, nil
	}

	return trimmed + "/api", nil
}

// tableSchemes maps a Prefect asset key scheme to the technology whose plugin owns the table, the server port to use in a host hint and how many path levels the key carries after its server. A blank port means the owning plugin does not bind zones by host. The provider and the MRN shape come from projection.Lookup, so an edge lands on the asset the native plugin catalogues.
var tableSchemes = map[string]struct {
	technology string
	port       string
	levels     int
}{
	"postgres":   {"postgres", "5432", 3},
	"postgresql": {"postgresql", "5432", 3},
	"mysql":      {"mysql", "3306", 2},
	"mariadb":    {"mariadb", "3306", 2},
	"clickhouse": {"clickhouse", "9000", 2},
	"redshift":   {"redshift", "5439", 3},
	"snowflake":  {"snowflake", "", 3},
	"databricks": {"databricks", "", 3},
}

// bucketSchemes maps an object store scheme to the technology whose plugin catalogues its buckets.
var bucketSchemes = map[string]string{
	"s3":  "s3",
	"gs":  "gcs",
	"gcs": "gcs",
}

// assetKeyTarget is the asset another Marmot plugin owns that a Prefect asset key points at.
type assetKeyTarget struct {
	Provider string
	Type     string
	Path     []string
	// Host is the server the key names as host:port, empty when the key does not carry one.
	Host string
}

// MRN is the identity the owning plugin gives this asset, with a host hint when the key names the server.
func (t assetKeyTarget) MRN() string {
	return mrn.Asset(t.Type, t.Provider, t.Path...).WithHost(t.Host).String()
}

// tableTarget names a table of a technology from the levels of its qualified name, outermost first.
func tableTarget(technology string, levels []string) assetKeyTarget {
	p, _ := projection.Lookup(technology)
	var database, schema, name string
	switch len(levels) {
	case 3:
		database, schema, name = levels[0], levels[1], levels[2]
	case 2:
		// A two-level key is <database>/<table> on an engine whose database is its only namespace, which the projection files at the schema level.
		schema, name = levels[0], levels[1]
	}
	return assetKeyTarget{Provider: p.TableProvider, Type: p.TableType, Path: p.TablePath(database, schema, name)}
}

// parseAssetKey turns a Prefect asset key URI into the asset it names. A scheme this plugin does not know, or a path too short to identify a table, is skipped rather than guessed at because a wrong name produces an edge the server silently drops.
func parseAssetKey(key string) (assetKeyTarget, bool) {
	scheme, rest, found := strings.Cut(strings.TrimSpace(key), "://")
	if !found || rest == "" {
		return assetKeyTarget{}, false
	}
	scheme = strings.ToLower(scheme)

	if technology, ok := bucketSchemes[scheme]; ok {
		name, _, _ := strings.Cut(rest, "/")
		if name == "" {
			return assetKeyTarget{}, false
		}
		p, _ := projection.Lookup(technology)
		return assetKeyTarget{Provider: p.Provider, Type: p.ContainerType, Path: []string{name}}, true
	}

	// BigQuery keys are bigquery://<project>/<dataset>/<table>, and some writers put the API host in front of the project.
	if scheme == "bigquery" {
		segments := nonEmpty(strings.Split(rest, "/"))
		if len(segments) == 4 {
			segments = segments[1:]
		}
		if len(segments) != 3 {
			return assetKeyTarget{}, false
		}
		return tableTarget("bigquery", segments), true
	}

	table, ok := tableSchemes[scheme]
	if !ok {
		return assetKeyTarget{}, false
	}

	// A database asset key is <scheme>://<host>/<database>/<schema>/<table>, so the first segment is the server and not part of the identity.
	server, path, _ := strings.Cut(rest, "/")
	segments := nonEmpty(strings.Split(path, "/"))
	if len(segments) != table.levels {
		return assetKeyTarget{}, false
	}

	target := tableTarget(table.technology, segments)
	if table.port != "" {
		target.Host = serverHost(server, table.port)
	}
	return target, true
}

// serverHost lowercases a key's server and adds the default port when it has none.
func serverHost(server, defaultPort string) string {
	server = strings.ToLower(strings.TrimSpace(server))
	if server == "" {
		return ""
	}
	if at := strings.LastIndex(server, "@"); at >= 0 {
		server = server[at+1:]
	}
	if _, _, err := net.SplitHostPort(server); err == nil {
		return server
	}
	return net.JoinHostPort(server, defaultPort)
}

// materializationEdges turns the assets a flow run read and wrote into
// lineage: what the run read feeds it, what it wrote it produces.
func materializationEdges(pipelineMRN string, materializations []AssetMaterialization) []pluginsdk.LineageEdge {
	var edges []pluginsdk.LineageEdge
	seen := make(map[string]struct{})

	add := func(source, target, edgeType string) {
		pair := source + "->" + target
		if _, done := seen[pair]; done {
			return
		}
		seen[pair] = struct{}{}
		edges = append(edges, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
	}

	for _, materialization := range materializations {
		for _, upstream := range materialization.UpstreamAssets {
			if target, ok := parseAssetKey(upstream); ok {
				add(target.MRN(), pipelineMRN, "FEEDS")
			} else {
				log.Debug().Str("asset_key", upstream).Msg("Skipping upstream asset key Marmot cannot name")
			}
		}

		if target, ok := parseAssetKey(materialization.AssetKey); ok {
			add(pipelineMRN, target.MRN(), "PRODUCES")
		} else if materialization.AssetKey != "" {
			log.Debug().Str("asset_key", materialization.AssetKey).
				Msg("Skipping materialized asset key Marmot cannot name")
		}
	}

	return edges
}

// addNonEmpty sets a metadata key only when there is something to show,
// so the asset card has no blank rows.
func addNonEmpty(metadata map[string]any, key, value string) {
	if value != "" {
		metadata[key] = value
	}
}

// firstNonEmpty returns the first value that is set.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// unique removes duplicates and blanks, keeping the original order.
func unique(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))

	for _, value := range values {
		if value == "" {
			continue
		}
		if _, done := seen[value]; done {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}

	return result
}

// nonEmpty drops blank path segments.
func nonEmpty(segments []string) []string {
	result := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment != "" {
			result = append(result, segment)
		}
	}
	return result
}

// parseTime reads a Prefect timestamp, returning the zero time when the
// field was absent or unparseable.
func parseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}

	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		log.Debug().Str("value", value).Msg("Ignoring unparseable timestamp")
		return time.Time{}
	}

	return parsed
}

// zoneBindings tells Marmot which zone the server this run connected to is.
func zoneBindings(cfg *Config) []pluginsdk.ZoneBinding {
	u, err := url.Parse(cfg.Host)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	host := net.JoinHostPort(strings.ToLower(u.Hostname()), port)
	return []pluginsdk.ZoneBinding{{Provider: provider, Host: host, Zone: cfg.Zone}}
}
