package pulsar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig limits what tools may touch. Empty allows nothing.
type ToolsConfig struct {
	Scope              []string `json:"scope,omitempty" label:"Allowed namespaces and topics" description:"Namespaces as tenant/namespace, every namespace of a tenant as tenant/*, or single topics as tenant/namespace/topic, that tools may read and change. Empty allows none."`
	AllowCursorChanges bool     `json:"allow_cursor_changes,omitempty" label:"Cursor changes" description:"Let tools skip messages and reset subscription cursors on topics in scope. Neither can be undone." default:"false"`
}

func (t ToolsConfig) validate() error {
	for _, entry := range t.Scope {
		parts := strings.Split(strings.TrimSpace(entry), "/")
		if (len(parts) != 2 && len(parts) != 3) || slices.Contains(parts, "") || (len(parts) == 3 && parts[1] == "*") {
			return fmt.Errorf("tools.scope: %q is not tenant/namespace, tenant/* or tenant/namespace/topic", entry)
		}
	}
	return nil
}

// allowsNamespace reports whether namespace-wide tools may act on ns.
func (t ToolsConfig) allowsNamespace(ns namespaceName) bool {
	return slices.ContainsFunc(t.Scope, func(entry string) bool {
		entry = strings.TrimSpace(entry)
		return entry == ns.String() || entry == ns.Tenant+"/*"
	})
}

// allowsTopic reports whether topic tools may act on a topic: its namespace is in scope, or the topic itself.
func (t ToolsConfig) allowsTopic(topic topicName) bool {
	p := topic.parent()
	if t.allowsNamespace(p.ns()) {
		return true
	}
	return slices.Contains(t.Scope, p.Tenant+"/"+p.Namespace+"/"+p.Local)
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindTopic        pluginsdk.TargetKind = "pulsar/topic"
	kindSubscription pluginsdk.TargetKind = "pulsar/subscription"
	kindNamespace    pluginsdk.TargetKind = "pulsar/namespace"
	kindFunction     pluginsdk.TargetKind = "pulsar/function"
	kindSource       pluginsdk.TargetKind = "pulsar/source"
	kindSink         pluginsdk.TargetKind = "pulsar/sink"
)

// Tool names.
const (
	toolTopicStats         = "get_topic_stats"
	toolSubscriptionStats  = "get_subscription_backlog"
	toolSkipMessages       = "skip_messages"
	toolResetCursor        = "reset_cursor"
	toolStopComponent      = "stop_component"
	toolStartComponent     = "start_component"
	toolRestartComponent   = "restart_component"
	toolSetRetention       = "set_namespace_retention"
	toolSetTTL             = "set_namespace_message_ttl"
	maxSkipMessages        = 1_000_000
	maxRetentionMinutes    = 10 * 365 * 24 * 60
	maxRetentionSizeMB     = 1 << 30
	maxTTLSeconds          = 10 * 365 * 24 * 60 * 60
	minTimestampMs         = 1_000_000_000_000
	maxTimestampMs         = 9_999_999_999_999
	namePattern            = `[A-Za-z0-9_.=:-]+`
	topicPattern           = `(?:(?:persistent|non-persistent)://)?` + namePattern + `/` + namePattern + `/` + namePattern
	namespacePattern       = namePattern + `/` + namePattern
	componentNameMaxLength = 256
)

var (
	topicParam = pluginsdk.ToolParam{
		Name: "topic", Description: "Topic as persistent://tenant/namespace/topic or tenant/namespace/topic, as the topic's topic_name metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 768, Pattern: topicPattern,
	}
	subscriptionParam = pluginsdk.ToolParam{
		Name: "subscription", Description: "Subscription name, as the topic's subscriptions metadata lists it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256, Pattern: namePattern,
	}
	namespaceParam = pluginsdk.ToolParam{
		Name: "namespace", Description: "Namespace as tenant/namespace", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 512, Pattern: namespacePattern,
	}
	kindParam = pluginsdk.ToolParam{
		Name: "kind", Description: "Whether the component is a function, an IO source or an IO sink", Type: pluginsdk.ParamEnum,
		Required: true, Enum: []string{componentFunction, componentSource, componentSink},
	}
	componentParam = pluginsdk.ToolParam{
		Name: "name", Description: "Name of the function, source or sink", Type: pluginsdk.ParamString,
		Required: true, MaxLength: componentNameMaxLength, Pattern: namePattern,
	}
	componentTargets = []pluginsdk.TargetKind{kindFunction, kindSource, kindSink}
	brokerDefault    = pluginsdk.ToolParam{Name: "use_broker_default", Description: "Remove the namespace's own setting so the broker's default applies; give no values with it", Type: pluginsdk.ParamBool}
)

// ToolSpecs is the plugin's tool manifest. The reads return a topic's or subscription's current stats. The writes move one subscription's cursor, start, stop or restart one function or connector, or set one namespace policy, each through one fixed admin call: none creates, deletes or reconfigures a topic, function or connector.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolTopicStats, Version: 1,
			Title:         "Read a topic's stats",
			Description:   "Returns a Pulsar topic's message rates, throughput, storage, backlog and each subscription's backlog and consumer count, summed over partitions for a partitioned topic.",
			Targets:       []pluginsdk.TargetKind{kindTopic},
			Params:        []pluginsdk.ToolParam{topicParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSubscriptionStats, Version: 1,
			Title:         "Read a subscription's backlog",
			Description:   "Returns one subscription's backlog in messages and bytes, the age of its oldest unacknowledged message, its unacknowledged messages, delivery rate, type and consumer count.",
			Targets:       []pluginsdk.TargetKind{kindSubscription},
			Params:        []pluginsdk.ToolParam{topicParam, subscriptionParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSkipMessages, Version: 1,
			Title:       "Skip messages on a subscription",
			Description: "Moves a subscription's cursor past the next messages in its backlog, on each partition of a partitioned topic, so its consumers never receive them. Refused unless cursor changes are allowed.",
			Targets:     []pluginsdk.TargetKind{kindSubscription},
			Params: []pluginsdk.ToolParam{topicParam, subscriptionParam,
				{Name: "count", Description: "Messages to skip, per partition", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxSkipMessages}},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolResetCursor, Version: 1,
			Title:       "Reset a subscription's cursor",
			Description: "Moves a subscription's cursor to the first message published at or after a time, so consumers receive messages again from there or skip those before it. Refused unless cursor changes are allowed, and for a time in the future.",
			Targets:     []pluginsdk.TargetKind{kindSubscription},
			Params: []pluginsdk.ToolParam{topicParam, subscriptionParam,
				{Name: "timestamp_ms", Description: "Publish time to move the cursor to, in milliseconds since the Unix epoch", Type: pluginsdk.ParamInt, Required: true, Min: minTimestampMs, Max: maxTimestampMs}},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolStopComponent, Version: 1,
			Title:         "Stop a function or connector",
			Description:   "Stops every instance of a Pulsar Function, source or sink. Its subscription keeps its place, so starting it again carries on where it stopped. Undone by starting it.",
			Targets:       componentTargets,
			Params:        []pluginsdk.ToolParam{kindParam, namespaceParam, componentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStartComponent,
		},
		{
			Name: toolStartComponent, Version: 1,
			Title:         "Start a function or connector",
			Description:   "Starts every instance of a stopped Pulsar Function, source or sink. Undone by stopping it.",
			Targets:       componentTargets,
			Params:        []pluginsdk.ToolParam{kindParam, namespaceParam, componentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStopComponent,
		},
		{
			Name: toolRestartComponent, Version: 1,
			Title:         "Restart a function or connector",
			Description:   "Restarts every instance of a running Pulsar Function, source or sink, which then carries on from its subscription's place.",
			Targets:       componentTargets,
			Params:        []pluginsdk.ToolParam{kindParam, namespaceParam, componentParam},
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolSetRetention, Version: 1,
			Title:       "Set a namespace's retention",
			Description: "Sets how long and how much acknowledged data each topic of a namespace keeps, or returns it to the broker's default. Undone by setting the previous value back; data a shorter retention removed does not come back.",
			Targets:     []pluginsdk.TargetKind{kindNamespace},
			Params: []pluginsdk.ToolParam{namespaceParam,
				{Name: "retention_minutes", Description: "Minutes to keep acknowledged messages; -1 keeps them for ever, 0 with a size of 0 keeps none", Type: pluginsdk.ParamInt, Min: -1, Max: maxRetentionMinutes},
				{Name: "retention_size_mb", Description: "Megabytes of acknowledged messages to keep per topic; -1 sets no limit", Type: pluginsdk.ParamInt, Min: -1, Max: maxRetentionSizeMB},
				brokerDefault},
			Reversibility: pluginsdk.ReversibilityReversible,
			// A shorter retention deletes data once it applies, so the setting is reversible but what it removes is not.
			Risk:    pluginsdk.RiskCostly,
			Inverse: toolSetRetention,
		},
		{
			Name: toolSetTTL, Version: 1,
			Title:       "Set a namespace's message TTL",
			Description: "Sets how long a message may stay unacknowledged in a namespace before Pulsar acknowledges it for every subscription, or returns it to the broker's default. Undone by setting the previous value back; messages a shorter TTL expired are not delivered again.",
			Targets:     []pluginsdk.TargetKind{kindNamespace},
			Params: []pluginsdk.ToolParam{namespaceParam,
				{Name: "ttl_seconds", Description: "Seconds before an unacknowledged message expires; 0 means never", Type: pluginsdk.ParamInt, Min: 0, Max: maxTTLSeconds},
				brokerDefault},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolSetTTL,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errRefused is a tool that cannot run against the target as it is, such as stopping a stopped function.
	errRefused = errors.New("refused")
	// errOutOfScope is a target the tools config does not allow.
	errOutOfScope = errors.New("out of scope")
	// errStale is returned when the target has moved on since its tool was planned.
	errStale = errors.New("the target has changed since the tool was planned; plan it again")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, c, err := s.toolClient(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, c, config.Tools, req, time.Now())
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, c, err := s.toolClient(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, c, config.Tools, req, time.Now())
	return result, wireError(err)
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*Config, *client, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	return config, s.client(ctx, config, origin), nil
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
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: Pulsar has no version on these objects, so it is a digest of the fields the tool depends on.
func precondition(state any) string {
	sum := sha256.Sum256(raw(state))
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

// scopedTopic parses a topic parameter and checks it is in scope.
func scopedTopic(scope ToolsConfig, rawTopic string) (topicName, error) {
	t, err := parseTopic(rawTopic)
	if err != nil {
		return topicName{}, refuse("%v", err)
	}
	if !scope.allowsTopic(t) {
		return topicName{}, fmt.Errorf("%w: topic %s is not in the tools scope", errOutOfScope, t)
	}
	return t, nil
}

func scopedNamespace(scope ToolsConfig, rawNamespace string) (namespaceName, error) {
	ns, err := parseNamespace(rawNamespace)
	if err != nil {
		return namespaceName{}, refuse("%v", err)
	}
	if !scope.allowsNamespace(ns) {
		return namespaceName{}, fmt.Errorf("%w: namespace %s is not in the tools scope", errOutOfScope, ns)
	}
	return ns, nil
}

func plan(ctx context.Context, c *client, scope ToolsConfig, req pluginsdk.ToolRequest, now time.Time) (*toolPlan, error) {
	switch req.Tool {
	case toolSkipMessages, toolResetCursor:
		return planCursor(ctx, c, scope, req, now)
	case toolStopComponent, toolStartComponent, toolRestartComponent:
		return planComponent(ctx, c, scope, req)
	case toolSetRetention:
		return planRetention(ctx, c, scope, req)
	case toolSetTTL:
		return planTTL(ctx, c, scope, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func planCursor(ctx context.Context, c *client, scope ToolsConfig, req pluginsdk.ToolRequest, now time.Time) (*toolPlan, error) {
	if !scope.AllowCursorChanges {
		return nil, fmt.Errorf("%w: cursor changes are not allowed; set tools.allow_cursor_changes", errOutOfScope)
	}
	t, err := scopedTopic(scope, req.StringParam("topic"))
	if err != nil {
		return nil, err
	}
	if t.Persistence != persistent {
		return nil, refuse("%s is not persistent, so its subscriptions have no cursor to move", t)
	}
	sub := req.StringParam("subscription")
	partitions, err := c.getPartitions(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("reading the partitions of %s: %w", t, err)
	}
	subs, err := c.listSubscriptions(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("listing the subscriptions of %s: %w", t, err)
	}
	if !slices.Contains(subs, sub) {
		return nil, refuse("%s has no subscription %q", t, sub)
	}
	stats, err := c.stats(ctx, t, partitions > 0)
	if err != nil {
		return nil, fmt.Errorf("reading the stats of %s: %w", t, err)
	}
	backlog := stats.Subscriptions[sub].MsgBacklog
	target := "subscription/" + t.String() + "/" + sub
	label := fmt.Sprintf("subscription %s of %s", sub, t)
	// The backlog moves with every message, so it is shown but not bound; the plan binds the subscription and the topic's partitioning.
	pre := precondition(map[string]any{"tool": req.Tool, "topic": t.String(), "subscription": sub, "partitions": partitions})
	var warnings []string
	if partitions > 0 {
		warnings = append(warnings, fmt.Sprintf("the topic has %d partitions and the cursor moves on each of them", partitions))
	}

	if req.Tool == toolSkipMessages {
		count, _ := req.IntParam("count")
		if count >= backlog {
			warnings = append(warnings, fmt.Sprintf("the backlog is %d messages, so this skips all of it", backlog))
		}
		summary := fmt.Sprintf("Skip the next %d messages of %s", count, label)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindSubscription, Summary: summary,
				Before:       raw(map[string]any{"msg_backlog": backlog}),
				After:        raw(map[string]any{"msg_backlog": max(backlog-count, 0)}),
				Precondition: pre, Warnings: warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				if err := c.skipMessages(ctx, t, sub, count); err != nil {
					return nil, fmt.Errorf("skipping messages on %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{Target: target, TargetKind: kindSubscription, Summary: summary, Before: raw(map[string]any{"msg_backlog": backlog}), Warnings: warnings}, nil
			},
		}, nil
	}

	ts, _ := req.IntParam("timestamp_ms")
	if ts > now.UnixMilli() {
		return nil, refuse("%d is in the future; a cursor can only be reset to a time that has passed", ts)
	}
	when := time.UnixMilli(ts).UTC().Format(time.RFC3339)
	summary := fmt.Sprintf("Move the cursor of %s to the first message published at or after %s", label, when)
	warnings = append(warnings, "messages after the new position are delivered again, and unacknowledged ones before it are skipped")
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindSubscription, Summary: summary,
			Before:       raw(map[string]any{"msg_backlog": backlog}),
			After:        raw(map[string]any{"cursor_published_at": when}),
			Precondition: pre, Warnings: warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := c.resetCursor(ctx, t, sub, ts); err != nil {
				return nil, fmt.Errorf("resetting the cursor of %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{Target: target, TargetKind: kindSubscription, Summary: summary, After: raw(map[string]any{"cursor_published_at": when}), Warnings: warnings}, nil
		},
	}, nil
}

func componentKind(kind string) pluginsdk.TargetKind {
	switch kind {
	case componentSource:
		return kindSource
	case componentSink:
		return kindSink
	}
	return kindFunction
}

// instanceStates is what start and stop look at: each instance's running flag and whether it has an error.
func instanceStates(st *componentStatus) []map[string]any {
	out := make([]map[string]any, 0, len(st.Instances))
	for _, in := range st.Instances {
		out = append(out, map[string]any{"instance": in.InstanceID, "running": in.Status.Running, "failing": in.Status.Error != ""})
	}
	return out
}

func planComponent(ctx context.Context, c *client, scope ToolsConfig, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, err := scopedNamespace(scope, req.StringParam("namespace"))
	if err != nil {
		return nil, err
	}
	kind, name := req.StringParam("kind"), req.StringParam("name")
	st, err := c.componentStatus(ctx, kind, ns, name)
	if err != nil {
		return nil, fmt.Errorf("reading the status of %s %s/%s: %w", kind, ns, name, err)
	}
	label := fmt.Sprintf("Pulsar %s %s/%s", kind, ns, name)
	target := kind + "/" + ns.String() + "/" + name
	targetKind := componentKind(kind)
	stopped := true
	for _, in := range st.Instances {
		if in.Status.Running || in.Status.Error != "" {
			stopped = false
		}
	}
	allRunning := st.NumInstances > 0 && st.NumRunning >= st.NumInstances
	before := map[string]any{"instances": st.NumInstances, "running": st.NumRunning}
	pre := precondition(map[string]any{"tool": req.Tool, "target": target, "instances": instanceStates(st)})
	params := map[string]any{"kind": kind, "namespace": ns.String(), "name": name}

	var action, summary, undo string
	var after map[string]any
	switch req.Tool {
	case toolStopComponent:
		if stopped {
			return nil, refuse("%s is already stopped", label)
		}
		action, summary, undo = "stop", "Stop every instance of "+label, toolStartComponent
		after = map[string]any{"instances": st.NumInstances, "running": 0}
	case toolStartComponent:
		if allRunning {
			return nil, refuse("%s is already running", label)
		}
		action, summary, undo = "start", "Start every instance of "+label, toolStopComponent
		after = map[string]any{"instances": st.NumInstances, "running": st.NumInstances}
	default:
		if stopped {
			return nil, refuse("%s is stopped; start it instead", label)
		}
		action, summary = "restart", "Restart every instance of "+label
		after = before
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: targetKind, Summary: summary,
			Before: raw(before), After: raw(after), Precondition: pre,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := c.componentAction(ctx, kind, ns, name, action); err != nil {
				return nil, fmt.Errorf("asking Pulsar to %s %s: %w", action, label, err)
			}
			result := &pluginsdk.ToolResult{Target: target, TargetKind: targetKind, Summary: summary, Before: raw(before), After: raw(after)}
			if undo != "" {
				result.Undo = &pluginsdk.ToolRequest{Tool: undo, Params: params}
			}
			return result, nil
		},
	}, nil
}

// describeRetention shows a namespace's retention, or that the broker's default applies.
func describeRetention(r *retentionPolicies) map[string]any {
	if r == nil {
		return map[string]any{"retention": "broker default"}
	}
	return map[string]any{"retention_minutes": r.RetentionTimeInMinutes, "retention_size_mb": r.RetentionSizeInMB}
}

func planRetention(ctx context.Context, c *client, scope ToolsConfig, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, err := scopedNamespace(scope, req.StringParam("namespace"))
	if err != nil {
		return nil, err
	}
	minutes, hasMinutes := req.IntParam("retention_minutes")
	size, hasSize := req.IntParam("retention_size_mb")
	useDefault := req.BoolParam("use_broker_default")
	var want *retentionPolicies
	switch {
	case useDefault && (hasMinutes || hasSize):
		return nil, refuse("give either use_broker_default or retention values, not both")
	case useDefault:
	case !hasMinutes || !hasSize:
		return nil, refuse("give both retention_minutes and retention_size_mb, or use_broker_default")
	case (minutes == 0) != (size == 0):
		return nil, refuse("retention_minutes and retention_size_mb must both be 0 or both be non-zero")
	default:
		want = &retentionPolicies{RetentionTimeInMinutes: int(minutes), RetentionSizeInMB: size}
	}

	current, err := c.getRetention(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("reading the retention of namespace %s: %w", ns, err)
	}
	if (current == nil && want == nil) || (current != nil && want != nil && *current == *want) {
		return nil, refuse("namespace %s already has that retention", ns)
	}
	var warnings []string
	if want != nil && current != nil && (shorter(int64(want.RetentionTimeInMinutes), int64(current.RetentionTimeInMinutes)) || shorter(want.RetentionSizeInMB, current.RetentionSizeInMB)) {
		warnings = append(warnings, "the new retention is shorter, and acknowledged messages beyond it are deleted and cannot be restored")
	}
	if want != nil && current == nil {
		warnings = append(warnings, "a namespace retention shorter than the broker's default deletes acknowledged messages beyond it")
	}
	undo := map[string]any{"namespace": ns.String()}
	if current == nil {
		undo["use_broker_default"] = true
	} else {
		undo["retention_minutes"] = current.RetentionTimeInMinutes
		undo["retention_size_mb"] = current.RetentionSizeInMB
	}
	summary := fmt.Sprintf("Set the retention of namespace %s to %s", ns, retentionText(want))
	target := "namespace/" + ns.String()
	before, after := describeRetention(current), describeRetention(want)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindNamespace, Summary: summary,
			Before: raw(before), After: raw(after),
			Diff:         fmt.Sprintf("- retention: %s\n+ retention: %s\n", retentionText(current), retentionText(want)),
			Precondition: precondition(map[string]any{"tool": toolSetRetention, "namespace": ns.String(), "retention": current}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var err error
			if want == nil {
				err = c.removeRetention(ctx, ns)
			} else {
				err = c.setRetention(ctx, ns, *want)
			}
			if err != nil {
				return nil, fmt.Errorf("setting the retention of namespace %s: %w", ns, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindNamespace, Summary: summary, Before: raw(before), After: raw(after), Warnings: warnings,
				Undo: &pluginsdk.ToolRequest{Tool: toolSetRetention, Params: undo},
			}, nil
		},
	}, nil
}

// shorter reports whether a retention limit is tighter than the current one, where -1 means no limit.
func shorter(next, current int64) bool {
	if next == -1 {
		return false
	}
	return current == -1 || next < current
}

func retentionText(r *retentionPolicies) string {
	if r == nil {
		return "the broker default"
	}
	return fmt.Sprintf("%d minutes and %d MB", r.RetentionTimeInMinutes, r.RetentionSizeInMB)
}

func ttlText(ttl *int) string {
	if ttl == nil {
		return "the broker default"
	}
	return fmt.Sprintf("%d seconds", *ttl)
}

func planTTL(ctx context.Context, c *client, scope ToolsConfig, req pluginsdk.ToolRequest) (*toolPlan, error) {
	ns, err := scopedNamespace(scope, req.StringParam("namespace"))
	if err != nil {
		return nil, err
	}
	seconds, hasSeconds := req.IntParam("ttl_seconds")
	useDefault := req.BoolParam("use_broker_default")
	var want *int
	switch {
	case useDefault && hasSeconds:
		return nil, refuse("give either use_broker_default or ttl_seconds, not both")
	case useDefault:
	case !hasSeconds:
		return nil, refuse("give ttl_seconds, or use_broker_default")
	default:
		v := int(seconds)
		want = &v
	}
	current, err := c.getTTL(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("reading the message TTL of namespace %s: %w", ns, err)
	}
	if (current == nil && want == nil) || (current != nil && want != nil && *current == *want) {
		return nil, refuse("namespace %s already has that message TTL", ns)
	}
	var warnings []string
	if want != nil && *want > 0 && (current == nil || *current == 0 || *want < *current) {
		warnings = append(warnings, "messages left unacknowledged longer than the new TTL are acknowledged for every subscription, and their consumers never receive them")
	}
	undo := map[string]any{"namespace": ns.String()}
	if current == nil {
		undo["use_broker_default"] = true
	} else {
		undo["ttl_seconds"] = *current
	}
	describe := func(v *int) map[string]any {
		if v == nil {
			return map[string]any{"message_ttl": "broker default"}
		}
		return map[string]any{"message_ttl_seconds": *v}
	}
	summary := fmt.Sprintf("Set the message TTL of namespace %s to %s", ns, ttlText(want))
	target := "namespace/" + ns.String()
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindNamespace, Summary: summary,
			Before: raw(describe(current)), After: raw(describe(want)),
			Diff:         fmt.Sprintf("- message_ttl: %s\n+ message_ttl: %s\n", ttlText(current), ttlText(want)),
			Precondition: precondition(map[string]any{"tool": toolSetTTL, "namespace": ns.String(), "ttl": current}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var err error
			if want == nil {
				err = c.removeTTL(ctx, ns)
			} else {
				err = c.setTTL(ctx, ns, *want)
			}
			if err != nil {
				return nil, fmt.Errorf("setting the message TTL of namespace %s: %w", ns, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindNamespace, Summary: summary, Before: raw(describe(current)), After: raw(describe(want)), Warnings: warnings,
				Undo: &pluginsdk.ToolRequest{Tool: toolSetTTL, Params: undo},
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, c *client, scope ToolsConfig, req pluginsdk.ToolRequest, now time.Time) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolTopicStats:
		return readTopicStats(ctx, c, scope, req.StringParam("topic"))
	case toolSubscriptionStats:
		return readSubscription(ctx, c, scope, req.StringParam("topic"), req.StringParam("subscription"))
	}

	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, scope, req, now)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Pulsar records no reason with an admin call: the run is in the User-Agent, and the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Pulsar tool")
	return p.apply(ctx)
}

// subscriptionSummary is what the reads return for one subscription: counts and rates only, never consumer names or addresses.
func subscriptionSummary(s subscriptionStats) map[string]any {
	return map[string]any{
		"msg_backlog":                        s.MsgBacklog,
		"backlog_size_bytes":                 s.BacklogSize,
		"oldest_backlog_message_age_seconds": s.OldestBacklogMessageAgeSeconds,
		"unacked_messages":                   s.UnackedMessages,
		"msg_rate_out":                       s.MsgRateOut,
		"msg_rate_redeliver":                 s.MsgRateRedeliver,
		"msg_rate_expired":                   s.MsgRateExpired,
		"type":                               s.Type,
		"durable":                            s.IsDurable,
		"consumers":                          len(s.Consumers),
		"blocked_on_unacked_messages":        s.BlockedOnUnackedMsgs,
		"last_acked_timestamp_ms":            s.LastAckedTimestamp,
		"last_consumed_timestamp_ms":         s.LastConsumedTimestamp,
	}
}

func topicStatsFor(ctx context.Context, c *client, t topicName) (*topicStats, int, error) {
	partitions, err := c.getPartitions(ctx, t)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the partitions of %s: %w", t, err)
	}
	stats, err := c.stats(ctx, t, partitions > 0)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the stats of %s: %w", t, err)
	}
	return stats, partitions, nil
}

func readTopicStats(ctx context.Context, c *client, scope ToolsConfig, rawTopic string) (*pluginsdk.ToolResult, error) {
	t, err := scopedTopic(scope, rawTopic)
	if err != nil {
		return nil, err
	}
	stats, partitions, err := topicStatsFor(ctx, c, t)
	if err != nil {
		return nil, err
	}
	subs := map[string]any{}
	for _, name := range sortedKeys(stats.Subscriptions) {
		subs[name] = subscriptionSummary(stats.Subscriptions[name])
	}
	out, err := json.Marshal(map[string]any{
		"topic":                   t.String(),
		"partitions":              partitions,
		"msg_rate_in":             stats.MsgRateIn,
		"msg_rate_out":            stats.MsgRateOut,
		"msg_throughput_in":       stats.MsgThroughputIn,
		"msg_throughput_out":      stats.MsgThroughputOut,
		"average_msg_size":        stats.AverageMsgSize,
		"storage_size_bytes":      stats.StorageSize,
		"backlog_size_bytes":      stats.BacklogSize,
		"publishers":              len(stats.Publishers),
		"deduplication_status":    stats.DeduplicationStat,
		"subscriptions":           subs,
		"subscription_count":      len(subs),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: "topic/" + t.String(), TargetKind: kindTopic,
		Summary: fmt.Sprintf("Stats of Pulsar topic %s", t),
		Output:  out,
		// Subscription names are chosen by clients.
		Untrusted: true,
	}, nil
}

func readSubscription(ctx context.Context, c *client, scope ToolsConfig, rawTopic, sub string) (*pluginsdk.ToolResult, error) {
	t, err := scopedTopic(scope, rawTopic)
	if err != nil {
		return nil, err
	}
	stats, partitions, err := topicStatsFor(ctx, c, t)
	if err != nil {
		return nil, err
	}
	s, ok := stats.Subscriptions[sub]
	if !ok {
		return nil, status.Error(codes.NotFound, fmt.Sprintf("%s has no subscription %q", t, sub))
	}
	summary := subscriptionSummary(s)
	summary["topic"] = t.String()
	summary["subscription"] = sub
	summary["partitions"] = partitions
	out, err := json.Marshal(summary)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: "subscription/" + t.String() + "/" + sub, TargetKind: kindSubscription,
		Summary:   fmt.Sprintf("Backlog of subscription %s on %s", sub, t),
		Output:    out,
		Untrusted: true,
	}, nil
}
