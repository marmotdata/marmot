package rabbitmq

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the user may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Queues     []QueueRef `json:"queues,omitempty" label:"Queues" description:"Queues that tools may bind, unbind and purge. Empty allows none."`
	AllowPurge bool       `json:"allow_purge,omitempty" label:"Allow purge" description:"Let tools purge the listed queues, which deletes their messages for good." default:"false"`
}

// QueueRef names one queue in one virtual host.
type QueueRef struct {
	VHost string `json:"vhost,omitempty" label:"Virtual host" description:"Virtual host of the queue. Defaults to /."`
	Queue string `json:"queue" label:"Queue" description:"Name of the queue."`
}

// Validate checks the tools settings and fills in the default virtual host.
func (c *ToolsConfig) Validate() error {
	for i := range c.Queues {
		if c.Queues[i].Queue == "" {
			return fmt.Errorf("tools.queues[%d]: queue is required", i)
		}
		if c.Queues[i].VHost == "" {
			c.Queues[i].VHost = "/"
		}
	}
	return nil
}

func (c *ToolsConfig) allows(vh, queue string) bool {
	return slices.Contains(c.Queues, QueueRef{VHost: vh, Queue: queue})
}

// Target kinds, for policy to scope tools by what they change.
const (
	kindQueue   pluginsdk.TargetKind = "rabbitmq/queue"
	kindBinding pluginsdk.TargetKind = "rabbitmq/binding"
)

// Tool names.
const (
	toolQueueStatus = "get_queue_status"
	toolBindQueue   = "bind_queue"
	toolUnbindQueue = "unbind_queue"
	toolPurgeQueue  = "purge_queue"
)

// maxNameLength is RabbitMQ's limit on exchange, queue and virtual host names, and on routing keys.
const maxNameLength = 255

var (
	vhostParam = pluginsdk.ToolParam{Name: "vhost", Description: "Virtual host of the queue, as the queue's vhost metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameLength}
	queueParam = pluginsdk.ToolParam{Name: "queue", Description: "Name of the queue", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameLength}
	// exchangeParam must name an exchange: the default exchange, "", has implicit bindings that cannot be changed.
	exchangeParam   = pluginsdk.ToolParam{Name: "exchange", Description: "Name of the exchange the queue is bound to", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameLength, Pattern: `.+`}
	routingKeyParam = pluginsdk.ToolParam{Name: "routing_key", Description: "Routing key of the binding. Leave it out for an empty routing key", Type: pluginsdk.ParamString, MaxLength: maxNameLength}
)

// ToolSpecs is the plugin's tool manifest. The read returns a queue's live status. The writes act on one queue the runner's tools config lists: binding and unbinding it are an exact inverse pair for bindings without arguments, and purging it, which needs its own opt-in, cannot be undone. No tool reads messages, deletes a queue or exchange, or changes a policy.
func ToolSpecs() []pluginsdk.ToolSpec {
	bindingParams := []pluginsdk.ToolParam{vhostParam, exchangeParam, queueParam, routingKeyParam}
	return []pluginsdk.ToolSpec{
		{
			Name: toolQueueStatus, Version: 1,
			Title:         "Read a queue's status",
			Description:   "Returns a queue's state, message counts, consumers, memory and message rates, and the policy in force on it. It never reads messages.",
			Targets:       []pluginsdk.TargetKind{kindQueue},
			Params:        []pluginsdk.ToolParam{vhostParam, queueParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolBindQueue, Version: 1,
			Title:         "Bind a queue to an exchange",
			Description:   "Binds a queue to an exchange with a routing key and no arguments, so the exchange routes matching messages to it. Undone by unbinding it.",
			Targets:       []pluginsdk.TargetKind{kindBinding},
			Params:        bindingParams,
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnbindQueue,
		},
		{
			Name: toolUnbindQueue, Version: 1,
			Title:       "Unbind a queue from an exchange",
			Description: "Removes the binding with this routing key and no arguments between an exchange and a queue; messages the exchange receives meanwhile are not routed to the queue. Undone by binding it again.",
			Targets:     []pluginsdk.TargetKind{kindBinding},
			Params:      bindingParams,
			// The binding comes back exactly, but messages published while it is gone are not routed to the queue.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolBindQueue,
		},
		{
			Name: toolPurgeQueue, Version: 1,
			Title:         "Purge a queue",
			Description:   "Deletes every ready message in a classic or quorum queue, including messages that arrive after the plan; messages delivered and not yet acknowledged stay. Needs allow_purge in the tools settings and is refused for streams.",
			Targets:       []pluginsdk.TargetKind{kindQueue},
			Params:        []pluginsdk.ToolParam{vhostParam, queueParam},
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
	errStale = errors.New("the target changed since the tool was planned; plan it again")
	// errOutOfScope is a write to a queue the runner's tools config does not list.
	errOutOfScope = errors.New("outside the tools scope")
	// errRefused is a tool that cannot run against the target as it is, such as unbinding a binding that does not exist.
	errRefused = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, newAPIClient(ctx, config), &config.Tools, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, newAPIClient(ctx, config), &config.Tools, req)
	return result, wireError(err)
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
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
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

// precondition binds an execution to the state a plan saw: RabbitMQ keeps no version on a queue or binding, so it is a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func queueTarget(vh, name string) string { return "queue/" + vh + "/" + name }

func bindingTarget(vh, exchange, queue, routingKey string) string {
	return fmt.Sprintf("binding/%s/%s/%s/%s", vh, exchange, queue, routingKey)
}

// plainBinding returns the binding between the pair with this routing key and no arguments, and whether one with arguments exists, which the typed tools cannot recreate.
func plainBinding(bindings []binding, routingKey string) (found *binding, withArguments bool) {
	for i, b := range bindings {
		if b.RoutingKey != routingKey {
			continue
		}
		if len(b.Arguments) == 0 {
			return &bindings[i], withArguments
		}
		withArguments = true
	}
	return nil, withArguments
}

func plan(ctx context.Context, c *client, scope *ToolsConfig, req pluginsdk.ToolRequest) (*toolPlan, error) {
	vh, queueName := req.StringParam("vhost"), req.StringParam("queue")
	if !scope.allows(vh, queueName) {
		return nil, fmt.Errorf("%w: queue %q in virtual host %q is not in tools.queues", errOutOfScope, queueName, vh)
	}

	switch req.Tool {
	case toolPurgeQueue:
		if !scope.AllowPurge {
			return nil, fmt.Errorf("%w: purging needs tools.allow_purge", errOutOfScope)
		}
		q, err := c.queueStatus(ctx, vh, queueName)
		if err != nil {
			return nil, fmt.Errorf("reading queue %q in virtual host %q: %w", queueName, vh, err)
		}
		if q.Type == "stream" {
			return nil, refuse("queue %q is a stream, which cannot be purged", queueName)
		}
		target := queueTarget(vh, queueName)
		// The message count moves all the time, so the precondition binds the queue's identity: a queue deleted and declared again under the same name is a different queue.
		state := map[string]any{"vhost": vh, "name": q.Name, "type": q.Type, "durable": q.Durable, "exclusive": q.Exclusive, "arguments": nonNilMap(q.Arguments)}
		summary := fmt.Sprintf("Delete every ready message in %s queue %q in virtual host %q", q.Type, queueName, vh)
		warnings := []string{fmt.Sprintf("the queue held %d ready messages when planned, and messages published before it runs are deleted too", q.MessagesReady)}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindQueue,
				Summary:      summary,
				Before:       raw(map[string]any{"messages_ready": q.MessagesReady}),
				After:        raw(map[string]any{"messages_ready": 0}),
				Precondition: precondition(state),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				if err := c.purge(ctx, vh, queueName); err != nil {
					return nil, fmt.Errorf("purging queue %q in virtual host %q: %w", queueName, vh, err)
				}
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindQueue, Summary: summary,
					Before: raw(map[string]any{"messages_ready": q.MessagesReady}),
					After:  raw(map[string]any{"messages_ready": 0}),
				}, nil
			},
		}, nil

	case toolBindQueue, toolUnbindQueue:
		exchangeName, routingKey := req.StringParam("exchange"), req.StringParam("routing_key")
		ex, err := c.exchange(ctx, vh, exchangeName)
		if err != nil {
			return nil, fmt.Errorf("reading exchange %q in virtual host %q: %w", exchangeName, vh, err)
		}
		q, err := c.queueStatus(ctx, vh, queueName)
		if err != nil {
			return nil, fmt.Errorf("reading queue %q in virtual host %q: %w", queueName, vh, err)
		}
		bindings, err := c.queueBindings(ctx, vh, exchangeName, queueName)
		if err != nil {
			return nil, fmt.Errorf("reading the bindings from exchange %q to queue %q: %w", exchangeName, queueName, err)
		}
		existing, withArguments := plainBinding(bindings, routingKey)
		label := fmt.Sprintf("exchange %q to queue %q in virtual host %q with routing key %q", exchangeName, queueName, vh, routingKey)
		target := bindingTarget(vh, exchangeName, queueName, routingKey)
		params := map[string]any{"vhost": vh, "exchange": exchangeName, "queue": queueName, "routing_key": routingKey}
		state := map[string]any{"exchange_type": ex.Type, "queue_type": q.Type, "queue_durable": q.Durable, "bound": existing != nil}

		if req.Tool == toolBindQueue {
			if existing != nil {
				return nil, refuse("a binding from %s already exists", label)
			}
			var warnings []string
			switch ex.Type {
			case "fanout":
				warnings = append(warnings, "a fanout exchange ignores the routing key and routes every message to the queue")
			case "headers":
				warnings = append(warnings, "a headers exchange binding without arguments matches every message")
			}
			summary := "Bind " + label
			return &toolPlan{
				ToolPlan: pluginsdk.ToolPlan{
					Target: target, TargetKind: kindBinding, Summary: summary,
					Before: raw(map[string]any{"bound": false}), After: raw(map[string]any{"bound": true}),
					Diff:         "+ binding " + label + "\n",
					Precondition: precondition(state), Warnings: warnings,
				},
				apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
					if err := c.bind(ctx, vh, exchangeName, queueName, routingKey); err != nil {
						return nil, fmt.Errorf("binding %s: %w", label, err)
					}
					return &pluginsdk.ToolResult{
						Target: target, TargetKind: kindBinding, Summary: summary, Warnings: warnings,
						Before: raw(map[string]any{"bound": false}), After: raw(map[string]any{"bound": true}),
						Undo: &pluginsdk.ToolRequest{Tool: toolUnbindQueue, Params: params},
					}, nil
				},
			}, nil
		}

		if existing == nil {
			if withArguments {
				return nil, refuse("the binding from %s has arguments, which binding it again could not restore", label)
			}
			return nil, refuse("there is no binding from %s", label)
		}
		state["properties_key"] = existing.PropertiesKey
		summary := "Unbind " + label
		warnings := []string{"messages the exchange receives while the binding is gone are not routed to the queue"}
		propertiesKey := existing.PropertiesKey
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindBinding, Summary: summary,
				Before: raw(map[string]any{"bound": true}), After: raw(map[string]any{"bound": false}),
				Diff:         "- binding " + label + "\n",
				Precondition: precondition(state), Warnings: warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				if err := c.unbind(ctx, vh, exchangeName, queueName, propertiesKey); err != nil {
					return nil, fmt.Errorf("unbinding %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindBinding, Summary: summary, Warnings: warnings,
					Before: raw(map[string]any{"bound": true}), After: raw(map[string]any{"bound": false}),
					Undo: &pluginsdk.ToolRequest{Tool: toolBindQueue, Params: params},
				}, nil
			},
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func execute(ctx context.Context, c *client, scope *ToolsConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolQueueStatus {
		return readQueueStatus(ctx, c, req.StringParam("vhost"), req.StringParam("queue"))
	}

	// A write: plan again against the broker as it is now, and refuse if that is not the state the caller approved.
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
	// RabbitMQ has nowhere to record why a change was made, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running RabbitMQ tool")
	return p.apply(ctx)
}

func readQueueStatus(ctx context.Context, c *client, vh, name string) (*pluginsdk.ToolResult, error) {
	q, err := c.queueStatus(ctx, vh, name)
	if err != nil {
		return nil, fmt.Errorf("reading queue %q in virtual host %q: %w", name, vh, err)
	}
	out := map[string]any{
		"vhost":                   q.VHost,
		"name":                    q.Name,
		"type":                    q.Type,
		"state":                   q.State,
		"durable":                 q.Durable,
		"messages":                q.Messages,
		"messages_ready":          q.MessagesReady,
		"messages_unacknowledged": q.MessagesUnacknowledged,
		"consumers":               q.Consumers,
		"memory_bytes":            q.Memory,
		"policy":                  deref(q.Policy),
		"effective_policy":        nonNilMap(q.EffectivePolicy),
	}
	if q.ConsumerCapacity != nil {
		out["consumer_capacity"] = *q.ConsumerCapacity
	}
	if q.IdleSince != "" {
		out["idle_since"] = q.IdleSince
	}
	if q.Leader != "" {
		out["leader"] = q.Leader
		out["members"] = q.Members
	} else if q.Node != "" {
		out["node"] = q.Node
	}
	rates := map[string]float64{}
	if ms := q.MessageStats; ms != nil {
		for key, r := range map[string]*rate{"publish": ms.Publish, "deliver_get": ms.DeliverGet, "ack": ms.Ack, "redeliver": ms.Redeliver} {
			if r != nil {
				rates[key] = r.Rate
			}
		}
	}
	out["rates_per_second"] = rates
	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the status of queue %q: %w", name, err)
	}
	return &pluginsdk.ToolResult{
		Target: queueTarget(q.VHost, q.Name), TargetKind: kindQueue,
		Summary: fmt.Sprintf("Status of %s queue %q in virtual host %q", q.Type, q.Name, q.VHost),
		Output:  data,
		// Queue, node and policy names are written by whoever declares them on the broker.
		Untrusted: true,
	}, nil
}
