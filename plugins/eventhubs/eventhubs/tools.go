package eventhubs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The one tool reads an event hub's partition sequence numbers and offsets from the AMQP management node. It never reads an event, and it changes nothing: Event Hubs has no change the plugin could make and undo without rewriting the event hub's whole definition, so the plugin offers no write.

const (
	kindEventHub   pluginsdk.TargetKind = "eventhubs/eventhub"
	toolHubRuntime                      = "get_event_hub_runtime"
	// maxPartitions bounds the partitions one call reads, the most an event hub can have.
	maxPartitions = 1024
)

// ErrOutOfScope is returned for a namespace the config does not read.
var ErrOutOfScope = errors.New("outside the plugin's scope: the config does not read this namespace")

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{{
		Name: toolHubRuntime, Version: 1, Title: "Read an event hub's partitions",
		Description: "Returns each partition of an event hub with its first and last retained sequence numbers, last offset, when its last event arrived and how many events it holds, with the total. It reads no event.",
		Targets:     []pluginsdk.TargetKind{kindEventHub},
		Params: []pluginsdk.ToolParam{
			{Name: "namespace", Description: "Name of the namespace", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: namespaceChars},
			{Name: "event_hub", Description: "Name of the event hub", Type: pluginsdk.ParamString, Required: true, MaxLength: 256, Pattern: hubChars},
		},
		Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
	}}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool has nothing to plan: the plugin's only tool reads.
func (s *Source) PlanTool(context.Context, pluginsdk.RawConfig, pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Error(codes.InvalidArgument, "the plugin's tools only read and have no plan")
}

// ExecuteTool runs a read.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolHubRuntime {
		return nil, status.Error(codes.InvalidArgument, "unknown tool "+req.Tool)
	}
	result, err := s.hubRuntime(ctx, rawConfig, req)
	return result, wireError(err)
}

// partitionOut is one partition in the tool's output. Retained is how many events the partition holds: sequence numbers are contiguous within a partition.
type partitionOut struct {
	partitionInfo
	Retained int64 `json:"retained_events"`
}

func (s *Source) hubRuntime(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	ns, hub := req.StringParam("namespace"), req.StringParam("event_hub")
	var c *client
	if config.signIn() == signInConnString {
		if !strings.EqualFold(ns, config.Namespace) {
			return nil, ErrOutOfScope
		}
	} else {
		if len(config.Namespaces) > 0 && !slices.ContainsFunc(config.Namespaces, func(n string) bool { return strings.EqualFold(n, ns) }) {
			return nil, ErrOutOfScope
		}
		// The run that asked is stamped on every call, so the namespace's logs trace a read back to it.
		if c, err = newClient(ctx, config, s, "marmot-plugin-eventhubs ("+req.Origin+")"); err != nil {
			return nil, err
		}
	}
	r, err := s.reader(config, c, ns)
	if err != nil {
		return nil, err
	}
	defer r.close(ctx)
	info, err := r.hub(ctx, hub)
	if err != nil {
		return nil, err
	}
	if len(info.PartitionIDs) > maxPartitions {
		return nil, fmt.Errorf("event hub %s has %d partitions, more than %d", hub, len(info.PartitionIDs), maxPartitions)
	}
	parts := make([]partitionOut, 0, len(info.PartitionIDs))
	var total int64
	for _, id := range info.PartitionIDs {
		p, err := r.partition(ctx, hub, id)
		if err != nil {
			return nil, err
		}
		out := partitionOut{partitionInfo: *p}
		if !p.IsEmpty && p.LastEnqueuedSequenceNumber >= p.BeginningSequenceNumber {
			out.Retained = p.LastEnqueuedSequenceNumber - p.BeginningSequenceNumber + 1
		}
		total += out.Retained
		parts = append(parts, out)
	}
	raw, err := json.Marshal(map[string]any{"namespace": ns, "event_hub": hub, "partitions": parts, "retained_events": total})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "eventhub/" + strings.ToLower(ns) + "/" + hub, TargetKind: kindEventHub,
		Summary: fmt.Sprintf("Event hub %s holds %d events over %d partitions", hub, total, len(parts)),
		Output:  raw,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if errors.Is(err, ErrOutOfScope) {
		return status.Error(codes.PermissionDenied, err.Error())
	}
	var ve pluginsdk.ValidationErrors
	if errors.As(err, &ve) {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}
