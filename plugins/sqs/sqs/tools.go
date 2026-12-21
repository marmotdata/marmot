package sqs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the tools may touch, on top of what the AWS principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Every tool, reads included, needs its queue listed; an empty list allows none.
type ToolsConfig struct {
	Queues     []string `json:"queues,omitempty" label:"Queues" description:"Queue names, or glob patterns such as orders-*, that tools may read, redrive and purge. A redrive needs both the dead letter queue and the queue it moves messages to listed. Empty allows none"`
	AllowPurge bool     `json:"allow_purge,omitempty" label:"Allow purge" description:"Let tools purge the listed queues, which deletes their messages for good" default:"false"`
}

func (t ToolsConfig) validate() error {
	for _, e := range t.Queues {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("tools.queues: an entry is empty")
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.queues: %q is not a name or glob pattern: %w", e, err)
		}
	}
	return nil
}

// allows reports whether a queue is listed or matches a listed glob pattern.
func (t ToolsConfig) allows(queue string) bool {
	for _, e := range t.Queues {
		if ok, _ := path.Match(strings.TrimSpace(e), queue); ok {
			return true
		}
	}
	return false
}

// kindQueue is the one kind of object the tools and the trigger name.
const kindQueue pluginsdk.TargetKind = "sqs/queue"

// Tool names.
const (
	toolQueueDepth = "get_queue_depth"
	toolRedriveDLQ = "redrive_dlq"
	toolPurgeQueue = "purge_queue"
	// queueNamePattern is an SQS queue name: up to 80 letters, digits, hyphens and underscores, with .fifo on a FIFO queue.
	queueNamePattern = `[A-Za-z0-9_-]{1,80}(\.fifo)?`
	maxQueueName     = 85
	// maxMoveRate is the most messages a second SQS moves in one task.
	maxMoveRate = 500
)

var queueParam = pluginsdk.ToolParam{
	Name: "queue", Description: "Name of the SQS queue, as the queue asset's name shows", Type: pluginsdk.ParamString,
	Required: true, MaxLength: maxQueueName, Pattern: queueNamePattern,
}

// ToolSpecs is the plugin's tool manifest. The read returns a queue's approximate message counts. The writes each make one SQS call on queues the runner lists: a redrive moves a dead letter queue's messages back to the queue that sends it failures, and a purge, which needs its own opt-in, deletes a queue's messages. No tool reads, sends or deletes single messages, or changes a queue's attributes.
func ToolSpecs() []pluginsdk.ToolSpec {
	dlq := queueParam
	dlq.Description = "Name of the dead letter queue to move messages out of"
	return []pluginsdk.ToolSpec{
		{
			Name: toolQueueDepth, Version: 1,
			Title:         "Read a queue's depth",
			Description:   "Returns an SQS queue's approximate number of messages waiting, in flight and delayed, and the dead letter queue its redrive policy names. It never reads messages.",
			Targets:       []pluginsdk.TargetKind{kindQueue},
			Params:        []pluginsdk.ToolParam{queueParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolRedriveDLQ, Version: 1,
			Title:       "Redrive a dead letter queue",
			Description: "Starts an SQS message move task that moves the messages in a dead letter queue back to a queue whose redrive policy names it, so its consumers process them again. Refused when the dead letter queue is empty. Moved messages cannot be moved back; SQS's CancelMessageMoveTask stops a task still running, with the task handle the result returns.",
			Targets:     []pluginsdk.TargetKind{kindQueue},
			Params: []pluginsdk.ToolParam{dlq,
				{Name: "destination", Description: "Name of the queue to move the messages to, which must send its failed messages to the dead letter queue", Type: pluginsdk.ParamString, Required: true, MaxLength: maxQueueName, Pattern: queueNamePattern},
				{Name: "max_messages_per_second", Description: "Most messages SQS moves a second, to spare the consumers. Leave it out for SQS's own rate", Type: pluginsdk.ParamInt, Min: 1, Max: maxMoveRate}},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolPurgeQueue, Version: 1,
			Title:         "Purge a queue",
			Description:   "Deletes every message in an SQS queue, including messages in flight and messages sent after the plan but before the purge. Needs allow_purge in the tools settings. SQS allows one purge of a queue a minute.",
			Targets:       []pluginsdk.TargetKind{kindQueue},
			Params:        []pluginsdk.ToolParam{queueParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskDestructive,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errStale is a write whose target changed after it was planned.
	errStale = errors.New("the target has changed since the tool was planned; plan it again")
	// errOutOfScope is a queue the runner's tools config does not allow.
	errOutOfScope = errors.New("outside the tools settings")
	// errRefused is a tool that cannot run against the target as it is, such as redriving an empty queue.
	errRefused = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, c, err := s.toolSession(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, c, config.Tools, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, c, err := s.toolSession(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, c, config.Tools, req)
	return result, wireError(err)
}

func (s *Source) toolSession(ctx context.Context, rawConfig pluginsdk.RawConfig) (*Config, sqsAPI, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.clientFor(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	return config, c, nil
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "AWS.SimpleQueueService.NonExistentQueue", "QueueDoesNotExist", "ResourceNotFoundException":
			return status.Error(codes.NotFound, err.Error())
		case "AccessDenied", "AccessDeniedException", "KMS.AccessDeniedException":
			return status.Error(codes.PermissionDenied, err.Error())
		case "AWS.SimpleQueueService.PurgeQueueInProgress", "PurgeQueueInProgress", "UnsupportedOperation":
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: SQS keeps no version on a queue, so it is a digest of the fields the tool depends on.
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

func queueTarget(name string) string { return "queue/" + name }

// queueState is what the tools read about one queue.
type queueState struct {
	URL        string
	Arn        string
	Created    string
	Visible    int64
	InFlight   int64
	Delayed    int64
	DLQArn     string
	MaxReceive int64
}

var stateAttributes = []types.QueueAttributeName{
	types.QueueAttributeNameQueueArn,
	types.QueueAttributeNameCreatedTimestamp,
	types.QueueAttributeNameApproximateNumberOfMessages,
	types.QueueAttributeNameApproximateNumberOfMessagesNotVisible,
	types.QueueAttributeNameApproximateNumberOfMessagesDelayed,
	types.QueueAttributeNameRedrivePolicy,
}

// readQueue resolves a queue by name and reads its state.
func readQueue(ctx context.Context, c sqsAPI, name string) (*queueState, error) {
	u, err := c.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(name)})
	if err != nil {
		return nil, fmt.Errorf("finding queue %s: %w", name, err)
	}
	out, err := c.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: u.QueueUrl, AttributeNames: stateAttributes})
	if err != nil {
		return nil, fmt.Errorf("reading the attributes of queue %s: %w", name, err)
	}
	a := out.Attributes
	q := &queueState{
		URL:      aws.ToString(u.QueueUrl),
		Arn:      a[string(types.QueueAttributeNameQueueArn)],
		Created:  a[string(types.QueueAttributeNameCreatedTimestamp)],
		Visible:  atoi(a[string(types.QueueAttributeNameApproximateNumberOfMessages)]),
		InFlight: atoi(a[string(types.QueueAttributeNameApproximateNumberOfMessagesNotVisible)]),
		Delayed:  atoi(a[string(types.QueueAttributeNameApproximateNumberOfMessagesDelayed)]),
	}
	if rp := a[string(types.QueueAttributeNameRedrivePolicy)]; rp != "" {
		q.DLQArn, q.MaxReceive = parseRedrivePolicy(rp)
	}
	return q, nil
}

// parseRedrivePolicy reads a redrive policy's dead letter queue and receive count. AWS writes maxReceiveCount as a string and some emulators as a number, so both are read.
func parseRedrivePolicy(policy string) (string, int64) {
	var p struct {
		DeadLetterTargetArn string          `json:"deadLetterTargetArn"`
		MaxReceiveCount     json.RawMessage `json:"maxReceiveCount"`
	}
	if err := json.Unmarshal([]byte(policy), &p); err != nil {
		return "", 0
	}
	return p.DeadLetterTargetArn, atoi(strings.Trim(string(p.MaxReceiveCount), `"`))
}

func atoi(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func plan(ctx context.Context, c sqsAPI, scope ToolsConfig, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("queue")
	if !scope.allows(name) {
		return nil, fmt.Errorf("%w: tools.queues does not list queue %s", errOutOfScope, name)
	}
	switch req.Tool {
	case toolRedriveDLQ:
		return planRedrive(ctx, c, scope, req, name)
	case toolPurgeQueue:
		return planPurge(ctx, c, scope, name)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func planRedrive(ctx context.Context, c sqsAPI, scope ToolsConfig, req pluginsdk.ToolRequest, name string) (*toolPlan, error) {
	destName := req.StringParam("destination")
	if destName == name {
		return nil, refuse("the destination is the dead letter queue itself")
	}
	if !scope.allows(destName) {
		return nil, fmt.Errorf("%w: tools.queues does not list queue %s", errOutOfScope, destName)
	}
	dlq, err := readQueue(ctx, c, name)
	if err != nil {
		return nil, err
	}
	dest, err := readQueue(ctx, c, destName)
	if err != nil {
		return nil, err
	}
	if dest.DLQArn != dlq.Arn {
		return nil, refuse("queue %s does not send its failed messages to %s, so it is not where they came from", destName, name)
	}
	if dlq.Visible == 0 {
		return nil, refuse("dead letter queue %s holds no messages to move", name)
	}
	rate, hasRate := req.IntParam("max_messages_per_second")
	target := queueTarget(name)
	summary := fmt.Sprintf("Move the messages in dead letter queue %s back to queue %s", name, destName)
	warnings := []string{
		fmt.Sprintf("the dead letter queue held about %d messages when planned; SQS's counts are approximate", dlq.Visible),
		"moved messages cannot be moved back, and the destination's consumers process them again",
	}
	// The counts move all the time, so the precondition binds the two queues' identities and the redrive policy that links them: a queue deleted and created again under the same name is a different queue.
	state := map[string]any{"dlq": dlq.Arn, "dlq_created": dlq.Created, "destination": dest.Arn, "destination_created": dest.Created, "destination_dlq": dest.DLQArn}
	before := raw(map[string]any{"dead_letter_queue_messages": dlq.Visible, "destination_messages": dest.Visible})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindQueue, Summary: summary,
			Before: before, After: raw(map[string]any{"dead_letter_queue_messages": 0}),
			Precondition: precondition(state), Warnings: warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			in := &sqs.StartMessageMoveTaskInput{SourceArn: aws.String(dlq.Arn), DestinationArn: aws.String(dest.Arn)}
			if hasRate {
				in.MaxNumberOfMessagesPerSecond = aws.Int32(int32(rate)) //nolint:gosec // G115: the manifest bounds it to 1-500
			}
			out, err := c.StartMessageMoveTask(ctx, in)
			if err != nil {
				return nil, fmt.Errorf("starting a message move task from %s to %s: %w", name, destName, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindQueue, Summary: summary, Warnings: warnings,
				Before: before,
				After:  raw(map[string]any{"task_handle": aws.ToString(out.TaskHandle), "source_arn": dlq.Arn, "destination_arn": dest.Arn}),
			}, nil
		},
	}, nil
}

func planPurge(ctx context.Context, c sqsAPI, scope ToolsConfig, name string) (*toolPlan, error) {
	if !scope.AllowPurge {
		return nil, fmt.Errorf("%w: purging needs tools.allow_purge", errOutOfScope)
	}
	q, err := readQueue(ctx, c, name)
	if err != nil {
		return nil, err
	}
	target := queueTarget(name)
	summary := "Delete every message in queue " + name
	warnings := []string{fmt.Sprintf("the queue held about %d messages waiting and %d in flight when planned, and messages sent before the purge runs are deleted too", q.Visible, q.InFlight)}
	state := map[string]any{"queue": q.Arn, "created": q.Created}
	counts := raw(map[string]any{"messages_visible": q.Visible, "messages_in_flight": q.InFlight, "messages_delayed": q.Delayed})
	empty := raw(map[string]any{"messages_visible": 0, "messages_in_flight": 0, "messages_delayed": 0})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindQueue, Summary: summary,
			Before: counts, After: empty,
			Precondition: precondition(state), Warnings: warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if _, err := c.PurgeQueue(ctx, &sqs.PurgeQueueInput{QueueUrl: aws.String(q.URL)}); err != nil {
				return nil, fmt.Errorf("purging queue %s: %w", name, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindQueue, Summary: summary, Warnings: warnings,
				Before: counts, After: empty,
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, c sqsAPI, scope ToolsConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolQueueDepth {
		name := req.StringParam("queue")
		if !scope.allows(name) {
			return nil, fmt.Errorf("%w: tools.queues does not list queue %s", errOutOfScope, name)
		}
		return readDepth(ctx, c, name)
	}

	// A write: plan again against the queue as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, scope, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// SQS records no reason with a call, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running SQS tool")
	return p.apply(ctx)
}

func readDepth(ctx context.Context, c sqsAPI, name string) (*pluginsdk.ToolResult, error) {
	q, err := readQueue(ctx, c, name)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"queue":              name,
		"queue_arn":          q.Arn,
		"messages_visible":   q.Visible,
		"messages_in_flight": q.InFlight,
		"messages_delayed":   q.Delayed,
	}
	if q.DLQArn != "" {
		out["dead_letter_queue"] = extractQueueNameFromArn(q.DLQArn)
		out["max_receive_count"] = q.MaxReceive
	}
	return &pluginsdk.ToolResult{
		Target: queueTarget(name), TargetKind: kindQueue,
		Summary: fmt.Sprintf("Queue %s holds about %d messages waiting, %d in flight and %d delayed", name, q.Visible, q.InFlight, q.Delayed),
		Output:  raw(out),
	}, nil
}
