package temporal

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/nexus/v1"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
)

const (
	pageSize = 100
	// maxTaskQueuesPerType bounds the task queues read for one workflow type; more fails the run rather than leave some out.
	maxTaskQueuesPerType = 100
)

// Discover catalogues the configured namespaces.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := dial(ctx, config, "marmot-plugin-temporal")
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	return discover(ctx, c, config, time.Now())
}

func discover(ctx context.Context, c *client, config *Config, now time.Time) (*pluginsdk.DiscoveryResult, error) {
	b := newBuilder(config)

	namespaces, err := listNamespaces(ctx, c, config)
	if err != nil {
		return nil, err
	}
	for _, ns := range namespaces {
		b.addNamespace(ns)
	}
	for _, ns := range namespaces {
		name := ns.GetNamespaceInfo().GetName()
		if config.IncludeSchedules {
			if err := b.readSchedules(ctx, c, name); err != nil {
				return nil, err
			}
		}
		if config.IncludeWorkflowTypes {
			if err := b.readWorkflowTypes(ctx, c, name, now); err != nil {
				return nil, err
			}
		}
	}
	if config.IncludeNexusEndpoints {
		if err := b.readNexusEndpoints(ctx, c); err != nil {
			return nil, err
		}
	}
	b.finish()
	if b.err != nil {
		return nil, b.err
	}

	if host, port, err := net.SplitHostPort(config.HostPort); err == nil {
		b.result.ZoneBindings = append(b.result.ZoneBindings, pluginsdk.ZoneBinding{
			Provider: provider, Host: strings.ToLower(net.JoinHostPort(host, port)), Zone: config.Zone,
		})
	}
	log.Info().Int("assets", len(b.result.Assets)).Int("lineage", len(b.result.Lineage)).Msg("Temporal discovery complete")
	return b.result, nil
}

// listNamespaces describes the configured namespaces, or lists every namespace but the server's own when none is configured.
func listNamespaces(ctx context.Context, c *client, config *Config) ([]*workflowservice.DescribeNamespaceResponse, error) {
	if len(config.Namespaces) > 0 {
		out := make([]*workflowservice.DescribeNamespaceResponse, 0, len(config.Namespaces))
		for _, name := range config.Namespaces {
			if slices.ContainsFunc(out, func(d *workflowservice.DescribeNamespaceResponse) bool { return d.GetNamespaceInfo().GetName() == name }) {
				continue
			}
			cctx, cancel := c.call(ctx, name)
			resp, err := c.wf.DescribeNamespace(cctx, &workflowservice.DescribeNamespaceRequest{Namespace: name})
			cancel()
			if err != nil {
				return nil, describeErr("describing Temporal namespace "+name, err)
			}
			out = append(out, resp)
		}
		return out, nil
	}
	var out []*workflowservice.DescribeNamespaceResponse
	var token []byte
	for {
		cctx, cancel := c.call(ctx, "")
		resp, err := c.wf.ListNamespaces(cctx, &workflowservice.ListNamespacesRequest{PageSize: pageSize, NextPageToken: token})
		cancel()
		if err != nil {
			return nil, describeErr("listing Temporal namespaces (name them in the config where the server does not allow listing)", err)
		}
		for _, ns := range resp.GetNamespaces() {
			info := ns.GetNamespaceInfo()
			if info.GetName() == systemNamespace || info.GetState() == enumspb.NAMESPACE_STATE_DELETED {
				continue
			}
			out = append(out, ns)
		}
		if token = resp.GetNextPageToken(); len(token) == 0 {
			break
		}
	}
	slices.SortFunc(out, func(a, b *workflowservice.DescribeNamespaceResponse) int {
		return strings.Compare(a.GetNamespaceInfo().GetName(), b.GetNamespaceInfo().GetName())
	})
	return out, nil
}

// builder collects assets and edges, refusing two objects that name the same MRN.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]string
	edges  map[string]bool
	// namespaces holds the catalogued namespaces by name.
	namespaces map[string]string
	// workflows and queues are filled while reading and turned into assets by finish, so a workflow type collects the task queues of its executions and schedules first.
	workflows map[wfKey]map[string]bool
	queues    map[wfKey]bool
	// triggers holds schedule to workflow type edges and serves holds task queue to Nexus endpoint edges, added by finish once their targets exist.
	triggers []pendingEdge
	serves   []pendingEdge
	err      error
}

type wfKey struct{ namespace, name string }

type pendingEdge struct {
	source string
	target wfKey
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:     config,
		result:     &pluginsdk.DiscoveryResult{},
		seen:       map[string]string{},
		edges:      map[string]bool{},
		namespaces: map[string]string{},
		workflows:  map[wfKey]map[string]bool{},
		queues:     map[wfKey]bool{},
	}
}

func (b *builder) addNamespace(ns *workflowservice.DescribeNamespaceResponse) {
	info, cfg := ns.GetNamespaceInfo(), ns.GetConfig()
	mrn := b.config.AssetMRN(namespaceType, provider, info.GetName())
	b.namespaces[info.GetName()] = mrn
	metadata := map[string]any{
		"namespace_id":        info.GetId(),
		"state":               strings.ToLower(info.GetState().String()),
		"history_archival":    archival(cfg.GetHistoryArchivalState()),
		"visibility_archival": archival(cfg.GetVisibilityArchivalState()),
		"global":              ns.GetIsGlobalNamespace(),
	}
	putIf(metadata, "retention", durationIf(cfg.GetWorkflowExecutionRetentionTtl()))
	putIf(metadata, "owner_email", info.GetOwnerEmail())
	b.add(namespaceType, info.GetName(), mrn, info.GetDescription(), metadata)
}

func archival(s enumspb.ArchivalState) string {
	if s == enumspb.ARCHIVAL_STATE_ENABLED {
		return "enabled"
	}
	return "disabled"
}

// readSchedules lists a namespace's schedules and describes each one. The list comes from visibility and can trail a deletion, so a schedule that is gone by the time it is described is skipped; any other failure fails the run.
func (b *builder) readSchedules(ctx context.Context, c *client, namespace string) error {
	var ids []string
	var token []byte
	for {
		cctx, cancel := c.call(ctx, namespace)
		resp, err := c.wf.ListSchedules(cctx, &workflowservice.ListSchedulesRequest{Namespace: namespace, MaximumPageSize: pageSize, NextPageToken: token})
		cancel()
		if err != nil {
			return describeErr("listing the schedules of Temporal namespace "+namespace, err)
		}
		for _, e := range resp.GetSchedules() {
			if !slices.Contains(ids, e.GetScheduleId()) {
				ids = append(ids, e.GetScheduleId())
			}
		}
		if token = resp.GetNextPageToken(); len(token) == 0 {
			break
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		cctx, cancel := c.call(ctx, namespace)
		resp, err := c.wf.DescribeSchedule(cctx, &workflowservice.DescribeScheduleRequest{Namespace: namespace, ScheduleId: id})
		cancel()
		if codeOf(err) == codes.NotFound {
			continue
		}
		if err != nil {
			return describeErr(fmt.Sprintf("describing schedule %s in Temporal namespace %s", id, namespace), err)
		}
		b.addSchedule(namespace, id, resp)
	}
	return nil
}

func (b *builder) addSchedule(namespace, id string, resp *workflowservice.DescribeScheduleResponse) {
	sched := resp.GetSchedule()
	mrn := b.config.AssetMRN(scheduleType, provider, namespace, id)
	metadata := map[string]any{
		"namespace":        namespace,
		"schedule_id":      id,
		"paused":           sched.GetState().GetPaused(),
		"overlap_policy":   overlapPolicy(sched.GetPolicies().GetOverlapPolicy()),
		"pause_on_failure": sched.GetPolicies().GetPauseOnFailure(),
	}
	spec := sched.GetSpec()
	fires, excludes := scheduleSpec(spec)
	putList(metadata, "spec", fires)
	putList(metadata, "exclude", excludes)
	if tz := spec.GetTimezoneName(); tz != "" && tz != "UTC" {
		metadata["time_zone"] = tz
	}
	if t := spec.GetStartTime(); t != nil {
		metadata["start_time"] = t.AsTime().UTC().Format(time.RFC3339)
	}
	if t := spec.GetEndTime(); t != nil {
		metadata["end_time"] = t.AsTime().UTC().Format(time.RFC3339)
	}
	putIf(metadata, "jitter", durationIf(spec.GetJitter()))
	putIf(metadata, "notes", oneLine(sched.GetState().GetNotes()))
	putIf(metadata, "catchup_window", durationIf(sched.GetPolicies().GetCatchupWindow()))
	if sched.GetState().GetLimitedActions() {
		metadata["remaining_actions"] = sched.GetState().GetRemainingActions()
	}
	if t := resp.GetInfo().GetCreateTime(); t != nil {
		metadata["created_at"] = t.AsTime().UTC().Format(time.RFC3339)
	}
	if start := sched.GetAction().GetStartWorkflow(); start != nil {
		wf, queue := start.GetWorkflowType().GetName(), start.GetTaskQueue().GetName()
		putIf(metadata, "workflow_type", wf)
		putIf(metadata, "workflow_id", start.GetWorkflowId())
		putIf(metadata, "task_queue", queue)
		if wf != "" {
			b.workflow(namespace, wf, queue)
			b.triggers = append(b.triggers, pendingEdge{mrn, wfKey{namespace, wf}})
		}
	}
	if b.add(scheduleType, id, mrn, "", metadata) {
		b.contains(namespace, mrn)
	}
}

func overlapPolicy(p enumspb.ScheduleOverlapPolicy) string {
	// Unspecified is what the server stores when the creator left it out, and it then skips.
	if p == enumspb.SCHEDULE_OVERLAP_POLICY_UNSPECIFIED {
		return "skip"
	}
	return snake(p.String())
}

// workflow records a workflow type and, when known, a task queue it uses.
func (b *builder) workflow(namespace, name, queue string) {
	k := wfKey{namespace, name}
	if b.workflows[k] == nil {
		b.workflows[k] = map[string]bool{}
	}
	if queue != "" {
		b.workflows[k][queue] = true
		b.queues[wfKey{namespace, queue}] = true
	}
}

// readWorkflowTypes finds every workflow type with an execution that started within the lookback or is still running, and the task queues those executions used. Temporal's visibility store cannot group by type, so each query asks for one execution of a type not yet seen, and the run takes one query per type and per task queue rather than reading every execution. Counts and statuses are left out: they move with every execution.
func (b *builder) readWorkflowTypes(ctx context.Context, c *client, namespace string, now time.Time) error {
	since := now.Add(-time.Duration(b.config.LookbackDays) * 24 * time.Hour).UTC().Format(time.RFC3339)
	base := fmt.Sprintf("(StartTime >= '%s' OR ExecutionStatus = 'Running')", since)
	types, err := distinct(ctx, c, namespace, base, "WorkflowType", b.config.MaxWorkflowTypes, func(e *workflowExecution) string { return e.typeName })
	if err != nil {
		return err
	}
	for _, t := range types {
		queues, err := distinct(ctx, c, namespace, base+" AND WorkflowType = "+quote(t), "TaskQueue", maxTaskQueuesPerType, func(e *workflowExecution) string { return e.taskQueue })
		if err != nil {
			return err
		}
		b.workflow(namespace, t, "")
		for _, q := range queues {
			b.workflow(namespace, t, q)
		}
	}
	return nil
}

type workflowExecution struct {
	typeName, taskQueue string
}

// distinct returns the distinct values of one search attribute among the executions base matches, sorted, asking for one execution at a time with every value already seen excluded. More than limit values fails, as does a server that returns a value it was asked to exclude, rather than loop.
func distinct(ctx context.Context, c *client, namespace, base, attribute string, limit int, value func(*workflowExecution) string) ([]string, error) {
	var seen []string
	for {
		query := base
		for _, v := range seen {
			query += " AND " + attribute + " != " + quote(v)
		}
		cctx, cancel := c.call(ctx, namespace)
		resp, err := c.wf.ListWorkflowExecutions(cctx, &workflowservice.ListWorkflowExecutionsRequest{Namespace: namespace, PageSize: 1, Query: query})
		cancel()
		if err != nil {
			return nil, describeErr(fmt.Sprintf("listing workflow executions in Temporal namespace %s", namespace), err)
		}
		if len(resp.GetExecutions()) == 0 {
			break
		}
		e := resp.GetExecutions()[0]
		v := value(&workflowExecution{typeName: e.GetType().GetName(), taskQueue: e.GetTaskQueue()})
		if v == "" {
			// An execution without the attribute cannot be excluded by value, so nothing more can be learned.
			break
		}
		if slices.Contains(seen, v) {
			return nil, fmt.Errorf("Temporal namespace %s returned %s %q although the query excluded it", namespace, attribute, v)
		}
		if len(seen) == limit {
			return nil, fmt.Errorf("Temporal namespace %s has more than %d values of %s in the lookback; raise the limit or shorten the lookback", namespace, limit, attribute)
		}
		seen = append(seen, v)
	}
	slices.Sort(seen)
	return seen, nil
}

// quote writes s as a visibility query string literal.
func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// readNexusEndpoints lists the server's Nexus endpoints. A server without Nexus fails the run like any other refusal: the setting asks for endpoints, so leave it off there.
func (b *builder) readNexusEndpoints(ctx context.Context, c *client) error {
	var endpoints []*nexus.Endpoint
	var token []byte
	for {
		cctx, cancel := c.call(ctx, "")
		resp, err := c.op.ListNexusEndpoints(cctx, &operatorservice.ListNexusEndpointsRequest{PageSize: pageSize, NextPageToken: token})
		cancel()
		if err != nil {
			return describeErr("listing Temporal Nexus endpoints", err)
		}
		endpoints = append(endpoints, resp.GetEndpoints()...)
		if token = resp.GetNextPageToken(); len(token) == 0 {
			break
		}
	}
	slices.SortFunc(endpoints, func(a, b *nexus.Endpoint) int { return strings.Compare(a.GetSpec().GetName(), b.GetSpec().GetName()) })
	for _, e := range endpoints {
		b.addNexusEndpoint(e)
	}
	return nil
}

func (b *builder) addNexusEndpoint(e *nexus.Endpoint) {
	spec := e.GetSpec()
	mrn := b.config.AssetMRN(nexusEndpointType, provider, spec.GetName())
	metadata := map[string]any{"endpoint_id": e.GetId()}
	if w := spec.GetTarget().GetWorker(); w != nil {
		putIf(metadata, "target_namespace", w.GetNamespace())
		putIf(metadata, "target_task_queue", w.GetTaskQueue())
		// The task queue is catalogued, and linked, only in a namespace this run catalogues.
		if _, ok := b.namespaces[w.GetNamespace()]; ok && w.GetTaskQueue() != "" {
			b.queues[wfKey{w.GetNamespace(), w.GetTaskQueue()}] = true
			b.serves = append(b.serves, pendingEdge{mrn, wfKey{w.GetNamespace(), w.GetTaskQueue()}})
		}
	}
	if x := spec.GetTarget().GetExternal(); x != nil {
		putIf(metadata, "target_url", cleanAddress(x.GetUrl(), true))
	}
	b.add(nexusEndpointType, spec.GetName(), mrn, payloadText(spec.GetDescription()), metadata)
}

// payloadText reads a payload written as plain text or a JSON string, as the CLI and UI write endpoint descriptions, and returns "" for anything else.
func payloadText(p *commonpb.Payload) string {
	if p == nil {
		return ""
	}
	switch string(p.GetMetadata()["encoding"]) {
	case "json/plain":
		var s string
		if json.Unmarshal(p.GetData(), &s) == nil {
			return s
		}
	case "binary/plain":
		return string(p.GetData())
	}
	return ""
}

// finish turns the collected workflow types and task queues into assets and adds the edges that need both ends.
func (b *builder) finish() {
	keys := make([]wfKey, 0, len(b.workflows))
	for k := range b.workflows {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareKeys)
	wfMRN := map[wfKey]string{}
	for _, k := range keys {
		queues := make([]string, 0, len(b.workflows[k]))
		for q := range b.workflows[k] {
			queues = append(queues, q)
		}
		slices.Sort(queues)
		mrn := b.config.AssetMRN(workflowType, provider, k.namespace, k.name)
		metadata := map[string]any{"namespace": k.namespace, "workflow_type": k.name}
		putList(metadata, "task_queues", queues)
		if b.add(workflowType, k.name, mrn, "", metadata) {
			b.contains(k.namespace, mrn)
			wfMRN[k] = mrn
		}
	}
	for _, e := range b.triggers {
		if t, ok := wfMRN[e.target]; ok {
			b.edge(e.source, t, "TRIGGERS")
		}
	}
	if !b.config.IncludeTaskQueues {
		return
	}
	qkeys := make([]wfKey, 0, len(b.queues))
	for k := range b.queues {
		qkeys = append(qkeys, k)
	}
	slices.SortFunc(qkeys, compareKeys)
	qMRN := map[wfKey]string{}
	for _, k := range qkeys {
		mrn := b.config.AssetMRN(taskQueueType, provider, k.namespace, k.name)
		if b.add(taskQueueType, k.name, mrn, "", map[string]any{"namespace": k.namespace, "task_queue": k.name}) {
			b.contains(k.namespace, mrn)
			qMRN[k] = mrn
		}
	}
	// A workflow type depends on the workers polling its task queues, so each queue is upstream of the types that run on it.
	for _, k := range keys {
		for q := range b.workflows[k] {
			if src, ok := qMRN[wfKey{k.namespace, q}]; ok && wfMRN[k] != "" {
				b.edge(src, wfMRN[k], "DEPENDS_ON")
			}
		}
	}
	for _, e := range b.serves {
		if src, ok := qMRN[e.target]; ok {
			b.edge(src, e.source, "DEPENDS_ON")
		}
	}
	slices.SortFunc(b.result.Lineage, func(a, c pluginsdk.LineageEdge) int {
		return strings.Compare(a.Source+" "+a.Type+" "+a.Target, c.Source+" "+c.Type+" "+c.Target)
	})
}

func compareKeys(a, b wfKey) int {
	if c := strings.Compare(a.namespace, b.namespace); c != 0 {
		return c
	}
	return strings.Compare(a.name, b.name)
}

func (b *builder) contains(namespace, child string) {
	if parent, ok := b.namespaces[namespace]; ok {
		b.edge(parent, child, "CONTAINS")
	}
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

// add appends an asset. Two objects whose names differ only in case share an MRN, since MRNs are lower case; the second is refused and fails the run rather than overwrite the first.
func (b *builder) add(assetType, name, mrn, description string, metadata map[string]any) bool {
	if prev, ok := b.seen[mrn]; ok {
		if prev != assetType+"/"+name && b.err == nil {
			b.err = fmt.Errorf("%s %q and %q have the same MRN %s, as MRNs are lower case", strings.ToLower(assetType), prev, name, mrn)
		}
		return false
	}
	b.seen[mrn] = assetType + "/" + name
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if d := strings.TrimSpace(description); d != "" {
		asset.Description = &d
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func putList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}
