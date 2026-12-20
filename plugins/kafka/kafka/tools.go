package kafka

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/sr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the write tools may change, on top of what the Kafka principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry; every list empty allows no writes.
type ToolsConfig struct {
	Topics            []string `json:"topics,omitempty" label:"Topics" description:"Topic names, or glob patterns such as orders.*, whose retention and partition count the write tools may change. Empty allows none"`
	ConsumerGroups    []string `json:"consumer_groups,omitempty" label:"Consumer groups" description:"Consumer group IDs, or glob patterns such as billing-*, whose committed offsets the write tools may reset. Resets also need allow_offset_resets. Empty allows none"`
	AllowOffsetResets bool     `json:"allow_offset_resets,omitempty" label:"Offset resets" description:"Let tools reset the committed offsets of the consumer groups listed, which makes them read messages again or skip them and cannot be undone" default:"false"`
	MaxPartitions     int      `json:"max_partitions,omitempty" label:"Partition limit" description:"Most partitions a tool may grow a listed topic to. Defaults to 100" default:"100" validate:"omitempty,min=1,max=10000"`
	Subjects          []string `json:"subjects,omitempty" label:"Schema Registry subjects" description:"Schema Registry subjects, or glob patterns such as orders-*, whose compatibility level the write tools may change. Empty allows none"`
}

const defaultMaxPartitions = 100

func (t ToolsConfig) validate() error {
	for field, entries := range map[string][]string{"topics": t.Topics, "consumer_groups": t.ConsumerGroups, "subjects": t.Subjects} {
		for _, e := range entries {
			if strings.TrimSpace(e) == "" {
				return fmt.Errorf("tools.%s: an entry is empty", field)
			}
			if _, err := path.Match(e, ""); err != nil {
				return fmt.Errorf("tools.%s: %q is not a name or glob pattern: %w", field, e, err)
			}
		}
	}
	return nil
}

// matches reports whether a name is listed or matches a listed glob pattern.
func matches(allowed []string, name string) bool {
	for _, e := range allowed {
		if ok, _ := path.Match(strings.TrimSpace(e), name); ok {
			return true
		}
	}
	return false
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindTopic   pluginsdk.TargetKind = "kafka/topic"
	kindGroup   pluginsdk.TargetKind = "kafka/consumergroup"
	kindSubject pluginsdk.TargetKind = "kafka/subject"
)

// Tool names.
const (
	toolTopicConfig       = "get_topic_config"
	toolGroupLag          = "get_consumer_group_lag"
	toolSetRetention      = "set_topic_retention"
	toolResetOffsets      = "reset_consumer_group_offsets"
	toolAddPartitions     = "add_partitions"
	toolSubjectCompat     = "get_subject_compatibility"
	toolSetSubjectCompat  = "set_subject_compatibility"
	maxRetentionMs        = 10 * 365 * 24 * 60 * 60 * 1000
	maxPartitionsParam    = 10000
	maxLagPartitions      = 1000
	maxPlanPartitions     = 200
	minTimestampMs        = 1_000_000_000_000
	maxTimestampMs        = 9_999_999_999_999
	resetEarliest         = "earliest"
	resetLatest           = "latest"
	resetTimestamp        = "timestamp"
	retentionKey          = "retention.ms"
	groupStateEmpty       = "Empty"
	groupStateDead        = "Dead"
	topicNamePattern      = `[A-Za-z0-9._-]+`
	groupOrSubjectPattern = `[A-Za-z0-9._:@/+=-]+`
)

var compatibilityLevels = []string{"BACKWARD", "BACKWARD_TRANSITIVE", "FORWARD", "FORWARD_TRANSITIVE", "FULL", "FULL_TRANSITIVE", "NONE"}

var (
	topicParam = pluginsdk.ToolParam{
		Name: "topic", Description: "Name of the Kafka topic, as the topic's topic_name metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 249, Pattern: topicNamePattern,
	}
	groupParam = pluginsdk.ToolParam{
		Name: "group", Description: "ID of the Kafka consumer group", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 255, Pattern: groupOrSubjectPattern,
	}
	subjectParam = pluginsdk.ToolParam{
		Name: "subject", Description: "Name of the Schema Registry subject, such as orders-value for the value schema of the orders topic", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 255, Pattern: groupOrSubjectPattern,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return a topic's configuration, a consumer group's lag and a subject's compatibility level. Each write changes one topic setting, one group's offsets on one topic or one subject's compatibility level through one fixed admin call: none creates or deletes a topic, group, subject or record.
func ToolSpecs() []pluginsdk.ToolSpec {
	lagTopic := topicParam
	lagTopic.Required = false
	lagTopic.Description = "Only return the lag on this topic. Leave it out for every topic the group has offsets on"
	return []pluginsdk.ToolSpec{
		{
			Name: toolTopicConfig, Version: 1,
			Title:         "Read a topic's configuration",
			Description:   "Returns a Kafka topic's partition count, replication factor and every configuration entry with its value and where it is set: on the topic, on the broker or by default. Sensitive values are left out.",
			Targets:       []pluginsdk.TargetKind{kindTopic},
			Params:        []pluginsdk.ToolParam{topicParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolGroupLag, Version: 1,
			Title:         "Read a consumer group's lag",
			Description:   "Returns a Kafka consumer group's state, member count and total lag, and for each partition it has offsets on the committed offset, the end offset, the lag and whether a member is assigned it, up to 1,000 partitions. Member client IDs and hosts are left out.",
			Targets:       []pluginsdk.TargetKind{kindGroup},
			Params:        []pluginsdk.ToolParam{groupParam, lagTopic},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSetRetention, Version: 1,
			Title:       "Set a topic's retention",
			Description: "Sets how long a Kafka topic keeps messages, or removes the topic's own setting so the broker's default applies. Undone by setting the previous value back; messages a shorter retention deleted do not come back.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{topicParam,
				{Name: "retention_ms", Description: "Milliseconds the topic keeps each message; -1 keeps messages for ever", Type: pluginsdk.ParamInt, Min: -1, Max: maxRetentionMs},
				{Name: "use_broker_default", Description: "Remove the topic's own retention so the broker's default applies; give no retention_ms with it", Type: pluginsdk.ParamBool}},
			Reversibility: pluginsdk.ReversibilityReversible,
			// A shorter retention deletes data once it applies, so the setting is reversible but what it removes is not.
			Risk:    pluginsdk.RiskCostly,
			Inverse: toolSetRetention,
		},
		{
			Name: toolResetOffsets, Version: 1,
			Title:       "Reset a consumer group's offsets",
			Description: "Moves a Kafka consumer group's committed offsets on every partition of one topic to the earliest message, the latest, or the first message at or after a time, so its consumers read messages again or skip them. Refused while the group has members, and unless offset resets are allowed for the group.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params: []pluginsdk.ToolParam{groupParam, topicParam,
				{Name: "to", Description: "Where to move the offsets: the earliest message still kept, the latest so nothing is left to read, or the first message at or after timestamp_ms", Type: pluginsdk.ParamEnum, Required: true, Enum: []string{resetEarliest, resetLatest, resetTimestamp}},
				{Name: "timestamp_ms", Description: "Time to move the offsets to, in milliseconds since the Unix epoch; needed when to is timestamp and must not be in the future", Type: pluginsdk.ParamInt, Min: minTimestampMs, Max: maxTimestampMs}},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolAddPartitions, Version: 1,
			Title:       "Add partitions to a topic",
			Description: "Raises a Kafka topic's partition count to a new total, up to the limit in the tools settings. Partitions cannot be removed again, and messages with a key may go to a different partition afterwards.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{topicParam,
				{Name: "partitions", Description: "New total number of partitions, above the topic's current count", Type: pluginsdk.ParamInt, Required: true, Min: 2, Max: maxPartitionsParam}},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolSubjectCompat, Version: 1,
			Title:         "Read a subject's compatibility level",
			Description:   "Returns the compatibility level the Schema Registry applies to a subject, whether it is the subject's own or the registry's global level, and the subject's latest version. Needs Schema Registry turned on in the pipeline.",
			Targets:       []pluginsdk.TargetKind{kindSubject},
			Params:        []pluginsdk.ToolParam{subjectParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSetSubjectCompat, Version: 1,
			Title:       "Set a subject's compatibility level",
			Description: "Sets the compatibility level the Schema Registry checks new schema versions of a subject against, or removes the subject's own level so the global level applies. Registered versions are not changed. Undone by setting the previous level back.",
			Targets:     []pluginsdk.TargetKind{kindSubject},
			Params: []pluginsdk.ToolParam{subjectParam,
				{Name: "level", Description: "Compatibility level for the subject", Type: pluginsdk.ParamEnum, Enum: compatibilityLevels},
				{Name: "use_global_default", Description: "Remove the subject's own level so the registry's global level applies; give no level with it", Type: pluginsdk.ParamBool}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetSubjectCompat,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errRefused is a tool that cannot run against the target as it is, such as resetting an active group.
	errRefused = errors.New("refused")
	// errOutOfScope is a target the tools config does not allow.
	errOutOfScope = errors.New("outside the tools settings")
	// errNotFound is a target that does not exist.
	errNotFound = errors.New("not found")
	// errStale is returned when the target has moved on since its tool was planned.
	errStale = errors.New("the target has changed since the tool was planned; plan it again")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

func notFound(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errNotFound, fmt.Sprintf(format, args...))
}

func outOfScope(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOutOfScope, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	sess, err := openSession(ctx, rawConfig, needsRegistry(req.Tool))
	if err != nil {
		return nil, wireError(err)
	}
	defer sess.closeClient()
	p, err := sess.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	sess, err := openSession(ctx, rawConfig, needsRegistry(req.Tool))
	if err != nil {
		return nil, wireError(err)
	}
	defer sess.closeClient()
	result, err := sess.execute(ctx, req)
	return result, wireError(err)
}

func needsRegistry(tool string) bool {
	return tool == toolSubjectCompat || tool == toolSetSubjectCompat
}

// session is a Source of its own for one tool call or watch, so it never shares clients with a discovery the same process runs.
type session struct {
	*Source
}

// openSession connects to the cluster, or for a Schema Registry tool to the registry only.
func openSession(ctx context.Context, rawConfig pluginsdk.RawConfig, registry bool) (*session, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	sess := &session{&Source{config: config}}
	if registry {
		if config.SchemaRegistry == nil || !config.SchemaRegistry.Enabled {
			return nil, refuse("Schema Registry is not turned on in this pipeline's settings")
		}
		if err := sess.initSchemaRegistry(); err != nil {
			return nil, err
		}
		return sess, nil
	}
	if err := sess.initClient(ctx); err != nil {
		return nil, fmt.Errorf("connecting to Kafka: %w", err)
	}
	return sess, nil
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var authErr *kadm.AuthError
	var srErr *sr.ResponseError
	switch {
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errNotFound), errors.Is(err, kerr.UnknownTopicOrPartition), errors.Is(err, kerr.GroupIDNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &authErr), errors.Is(err, kerr.TopicAuthorizationFailed), errors.Is(err, kerr.GroupAuthorizationFailed), errors.Is(err, kerr.ClusterAuthorizationFailed):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &srErr) && srErr.StatusCode == 404:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &srErr) && (srErr.StatusCode == 401 || srErr.StatusCode == 403):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: Kafka keeps no version on a topic config or a group's offsets, so it is a digest of the fields the tool depends on.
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

func (s *session) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolSetRetention:
		return s.planRetention(ctx, req)
	case toolResetOffsets:
		return s.planReset(ctx, req, nowMilli())
	case toolAddPartitions:
		return s.planPartitions(ctx, req)
	case toolSetSubjectCompat:
		return s.planSubjectCompat(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (s *session) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolTopicConfig:
		return s.readTopicConfig(ctx, req.StringParam("topic"))
	case toolGroupLag:
		return s.readGroupLag(ctx, req.StringParam("group"), req.StringParam("topic"))
	case toolSubjectCompat:
		return s.readSubjectCompat(ctx, req.StringParam("subject"))
	}

	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := s.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Kafka records no reason with an admin call: the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Kafka tool")
	return p.apply(ctx)
}

func writableTopic(tools ToolsConfig, topic string) error {
	if !matches(tools.Topics, topic) {
		return outOfScope("tools.topics does not let tools change Kafka topic %s", topic)
	}
	return nil
}

// partitionCount reads how many partitions a topic has, or that it does not exist.
func (s *session) partitionCount(ctx context.Context, topic string) (int, int, error) {
	details, err := s.admin.ListTopics(ctx, topic)
	if err != nil {
		return 0, 0, fmt.Errorf("describing topic %s: %w", topic, err)
	}
	d, ok := details[topic]
	if !ok || errors.Is(d.Err, kerr.UnknownTopicOrPartition) {
		return 0, 0, notFound("Kafka has no topic %s", topic)
	}
	if d.Err != nil {
		return 0, 0, fmt.Errorf("describing topic %s: %w", topic, d.Err)
	}
	replicas := 0
	if p, ok := d.Partitions[0]; ok {
		replicas = len(p.Replicas)
	}
	return len(d.Partitions), replicas, nil
}

// topicConfigs reads every configuration entry of a topic.
func (s *session) topicConfigs(ctx context.Context, topic string) ([]kadm.Config, error) {
	configs, err := s.admin.DescribeTopicConfigs(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("describing the configuration of topic %s: %w", topic, err)
	}
	rc, err := configs.On(topic, nil)
	if err != nil {
		return nil, fmt.Errorf("describing the configuration of topic %s: %w", topic, err)
	}
	if errors.Is(rc.Err, kerr.UnknownTopicOrPartition) {
		return nil, notFound("Kafka has no topic %s", topic)
	}
	if rc.Err != nil {
		return nil, fmt.Errorf("describing the configuration of topic %s: %w", topic, rc.Err)
	}
	return rc.Configs, nil
}

// configSource names where a config entry is set, in words a reader knows.
func configSource(c kadm.Config) string {
	switch c.Source.String() {
	case "DYNAMIC_TOPIC_CONFIG":
		return "topic"
	case "DYNAMIC_BROKER_CONFIG", "DYNAMIC_DEFAULT_BROKER_CONFIG", "STATIC_BROKER_CONFIG", "DYNAMIC_BROKER_LOGGER_CONFIG", "DYNAMIC_CLIENT_METRICS_CONFIG", "DYNAMIC_GROUP_CONFIG":
		return "broker"
	}
	return "default"
}

func (s *session) readTopicConfig(ctx context.Context, topic string) (*pluginsdk.ToolResult, error) {
	partitions, replicas, err := s.partitionCount(ctx, topic)
	if err != nil {
		return nil, err
	}
	configs, err := s.topicConfigs(ctx, topic)
	if err != nil {
		return nil, err
	}
	entries := make([]map[string]any, 0, len(configs))
	for _, c := range configs {
		entry := map[string]any{"name": c.Key, "source": configSource(c)}
		if c.Sensitive {
			entry["sensitive"] = true
		} else if c.Value != nil {
			entry["value"] = *c.Value
		}
		entries = append(entries, entry)
	}
	out, err := json.Marshal(map[string]any{
		"topic":              topic,
		"partitions":         partitions,
		"replication_factor": replicas,
		"configs":            entries,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: "topic/" + topic, TargetKind: kindTopic,
		Summary: fmt.Sprintf("Configuration of Kafka topic %s", topic),
		Output:  out,
		// Topic names and config values are set by clients of the cluster.
		Untrusted: true,
	}, nil
}

func (s *session) readGroupLag(ctx context.Context, group, onlyTopic string) (*pluginsdk.ToolResult, error) {
	lags, err := s.admin.Lag(ctx, group)
	if err != nil {
		return nil, fmt.Errorf("reading the lag of consumer group %s: %w", group, err)
	}
	l, ok := lags[group]
	if !ok || l.State == groupStateDead {
		return nil, notFound("Kafka has no consumer group %s", group)
	}
	if err := l.Error(); err != nil {
		return nil, fmt.Errorf("reading the lag of consumer group %s: %w", group, err)
	}
	if onlyTopic != "" {
		if _, ok := l.Lag[onlyTopic]; !ok {
			return nil, notFound("consumer group %s has no offsets on topic %s", group, onlyTopic)
		}
	}

	var total int64
	var reported, all, failed int
	topics := []map[string]any{}
	var current map[string]any
	for _, ml := range l.Lag.Sorted() {
		if onlyTopic != "" && ml.Topic != onlyTopic {
			continue
		}
		if current == nil || current["topic"] != ml.Topic {
			current = map[string]any{"topic": ml.Topic, "lag": int64(0), "partitions": []map[string]any{}}
			topics = append(topics, current)
		}
		all++
		p := map[string]any{"partition": ml.Partition, "end": ml.End.Offset, "assigned": !ml.IsEmpty()}
		if ml.Commit.At >= 0 {
			p["committed"] = ml.Commit.At
		}
		if ml.Err != nil {
			failed++
			p["error"] = ml.Err.Error()
		} else {
			p["lag"] = ml.Lag
			current["lag"] = current["lag"].(int64) + ml.Lag
			total += ml.Lag
		}
		if reported < maxLagPartitions {
			current["partitions"] = append(current["partitions"].([]map[string]any), p)
			reported++
		}
	}
	out, err := json.Marshal(map[string]any{
		"group":                  group,
		"state":                  l.State,
		"protocol_type":          l.ProtocolType,
		"members":                len(l.Members),
		"total_lag":              total,
		"topics":                 topics,
		"partitions":             all,
		"partitions_shown":       reported,
		"partitions_with_errors": failed,
		"truncated":              reported < all,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: "group/" + group, TargetKind: kindGroup,
		Summary: fmt.Sprintf("Lag of Kafka consumer group %s: %d messages", group, total),
		Output:  out,
		// Group and topic names are chosen by clients.
		Untrusted: true,
	}, nil
}

// retentionState is a topic's retention: its own setting, or the broker's default it inherits.
type retentionState struct {
	Override bool   `json:"override"`
	Value    string `json:"value"`
}

func (r retentionState) text() string {
	if !r.Override {
		return fmt.Sprintf("the broker default (%s ms)", r.Value)
	}
	return r.Value + " ms"
}

func (r retentionState) describe() map[string]any {
	if !r.Override {
		return map[string]any{"retention": "broker default", "retention_ms": r.Value}
	}
	return map[string]any{"retention_ms": r.Value}
}

// shorterRetention reports whether next keeps messages for less time than current, where -1 means for ever.
func shorterRetention(next, current int64) bool {
	if next < 0 {
		return false
	}
	return current < 0 || next < current
}

func (s *session) planRetention(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	topic := req.StringParam("topic")
	if err := writableTopic(s.config.Tools, topic); err != nil {
		return nil, err
	}
	ms, hasMs := req.IntParam("retention_ms")
	useDefault := req.BoolParam("use_broker_default")
	switch {
	case useDefault && hasMs:
		return nil, refuse("give either use_broker_default or retention_ms, not both")
	case !useDefault && !hasMs:
		return nil, refuse("give retention_ms, or use_broker_default")
	}

	configs, err := s.topicConfigs(ctx, topic)
	if err != nil {
		return nil, err
	}
	var current retentionState
	found := false
	for _, c := range configs {
		if c.Key == retentionKey && c.Value != nil {
			current = retentionState{Override: configSource(c) == "topic", Value: *c.Value}
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("topic %s reported no %s", topic, retentionKey)
	}
	if useDefault && !current.Override {
		return nil, refuse("topic %s already uses the broker's default retention", topic)
	}
	want := fmt.Sprint(ms)
	if !useDefault && current.Override && current.Value == want {
		return nil, refuse("topic %s already keeps messages for %s ms", topic, want)
	}

	var warnings []string
	var currentMs int64
	_, scanErr := fmt.Sscan(current.Value, &currentMs)
	if !useDefault && scanErr == nil && shorterRetention(ms, currentMs) {
		warnings = append(warnings, "the new retention is shorter, and messages older than it are deleted and cannot be restored")
	}
	if useDefault {
		warnings = append(warnings, "if the broker's default is shorter than the topic's own retention, messages older than it are deleted and cannot be restored")
	}

	undo := map[string]any{"topic": topic}
	if current.Override {
		var prev int64
		if _, err := fmt.Sscan(current.Value, &prev); err != nil {
			return nil, fmt.Errorf("topic %s has retention %q, which is not a number", topic, current.Value)
		}
		undo["retention_ms"] = prev
	} else {
		undo["use_broker_default"] = true
	}
	afterText, after := want+" ms", map[string]any{"retention_ms": want}
	if useDefault {
		afterText, after = "the broker default", map[string]any{"retention": "broker default"}
	}
	summary := fmt.Sprintf("Set the retention of Kafka topic %s to %s", topic, afterText)
	target := "topic/" + topic
	before := current.describe()
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindTopic, Summary: summary,
			Before: raw(before), After: raw(after),
			Diff:         fmt.Sprintf("- retention.ms: %s\n+ retention.ms: %s\n", current.text(), afterText),
			Precondition: precondition(map[string]any{"tool": toolSetRetention, "topic": topic, "retention": current}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			alter := kadm.AlterConfig{Op: kadm.DeleteConfig, Name: retentionKey}
			if !useDefault {
				alter = kadm.AlterConfig{Op: kadm.SetConfig, Name: retentionKey, Value: &want}
			}
			if err := checkAlter(s.admin.AlterTopicConfigs(ctx, []kadm.AlterConfig{alter}, topic)); err != nil {
				return nil, fmt.Errorf("setting the retention of topic %s: %w", topic, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindTopic, Summary: summary, Before: raw(before), After: raw(after), Warnings: warnings,
				Undo: &pluginsdk.ToolRequest{Tool: toolSetRetention, Params: undo},
			}, nil
		},
	}, nil
}

func checkAlter(resps kadm.AlterConfigsResponses, err error) error {
	if err != nil {
		return err
	}
	for _, r := range resps {
		if r.Err != nil {
			if r.ErrMessage != "" {
				return fmt.Errorf("%w: %s", r.Err, r.ErrMessage)
			}
			return r.Err
		}
	}
	return nil
}

func (s *session) planPartitions(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	topic := req.StringParam("topic")
	if err := writableTopic(s.config.Tools, topic); err != nil {
		return nil, err
	}
	want, _ := req.IntParam("partitions")
	if int(want) > s.config.Tools.MaxPartitions {
		return nil, outOfScope("tools.max_partitions allows at most %d partitions, not %d", s.config.Tools.MaxPartitions, want)
	}
	current, _, err := s.partitionCount(ctx, topic)
	if err != nil {
		return nil, err
	}
	if int(want) <= current {
		return nil, refuse("topic %s already has %d partitions; a partition count can only grow", topic, current)
	}
	summary := fmt.Sprintf("Raise the partitions of Kafka topic %s from %d to %d", topic, current, want)
	target := "topic/" + topic
	before, after := map[string]any{"partitions": current}, map[string]any{"partitions": want}
	warnings := []string{
		"partitions cannot be removed again",
		"messages with a key may go to a different partition from now on, so per-key ordering across the change is lost",
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindTopic, Summary: summary,
			Before: raw(before), After: raw(after),
			Diff:         fmt.Sprintf("- partitions: %d\n+ partitions: %d\n", current, want),
			Precondition: precondition(map[string]any{"tool": toolAddPartitions, "topic": topic, "partitions": current}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			resps, err := s.admin.UpdatePartitions(ctx, int(want), topic)
			if err == nil {
				for _, r := range resps {
					if r.Err != nil {
						err = r.Err
						if r.ErrMessage != "" {
							err = fmt.Errorf("%w: %s", r.Err, r.ErrMessage)
						}
					}
				}
			}
			if err != nil {
				return nil, fmt.Errorf("adding partitions to topic %s: %w", topic, err)
			}
			return &pluginsdk.ToolResult{Target: target, TargetKind: kindTopic, Summary: summary, Before: raw(before), After: raw(after), Warnings: warnings}, nil
		},
	}, nil
}
