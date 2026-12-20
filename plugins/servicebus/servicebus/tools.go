package servicebus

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read a queue's or subscription's message counts, and disable and enable one, a reversible pair that changes the entity's status and nothing else. Writes reach only the entities tools.entities lists. No tool reads, sends or removes a message: message bodies are data.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindQueue        pluginsdk.TargetKind = "servicebus/queue"
	kindSubscription pluginsdk.TargetKind = "servicebus/subscription"
)

// Tool names.
const (
	toolRuntime = "get_entity_runtime"
	toolDisable = "disable_entity"
	toolEnable  = "enable_entity"
)

var (
	namespaceParam = pluginsdk.ToolParam{Name: "namespace", Description: "Name of the namespace", Type: pluginsdk.ParamString, Required: true, MaxLength: 50, Pattern: namespaceChars}
	entityParam    = pluginsdk.ToolParam{Name: "entity", Description: "The queue's name, or topic/Subscriptions/subscription for a subscription", Type: pluginsdk.ParamString, Required: true, MaxLength: 521, Pattern: entityChars}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	targets := []pluginsdk.TargetKind{kindQueue, kindSubscription}
	params := []pluginsdk.ToolParam{namespaceParam, entityParam}
	return []pluginsdk.ToolSpec{
		{
			Name: toolDisable, Version: 1, Title: "Disable a queue or subscription",
			Description: "Sets an active queue or subscription to Disabled, so it neither takes nor delivers messages, and changes nothing else. Messages already in it stay. Senders and receivers fail until it is enabled again, which undoes the change.",
			Targets:     targets, Params: params,
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolEnable,
		},
		{
			Name: toolEnable, Version: 1, Title: "Enable a queue or subscription",
			Description: "Sets a disabled queue or subscription back to Active, so it takes and delivers messages again. Undone by disabling it.",
			Targets:     targets, Params: params,
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDisable,
		},
		{
			Name: toolRuntime, Version: 1, Title: "Read a queue's or subscription's message counts",
			Description: "Returns a queue's or subscription's status and message counts: active, dead-lettered, scheduled and in transfer. A count Service Bus does not report is null. It reads no message.",
			Targets:     targets, Params: params,
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for an entity tools.entities does not list, or a namespace the config does not read.
	ErrOutOfScope = errors.New("outside the tools scope: the entity is not in tools.entities or the namespace is not read")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	plan, err := e.plan(ctx)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.execute(ctx)
	return result, wireError(err)
}

type engine struct {
	config *Config
	be     backend
	req    pluginsdk.ToolRequest
	ns     nsInfo
	entity entityRef
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	if req.Tool != toolRuntime && req.Tool != toolDisable && req.Tool != toolEnable {
		return nil, status.Error(codes.InvalidArgument, "unknown tool "+req.Tool)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	entity, ok := parseEntity(req.StringParam("entity"))
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "entity must be a queue name or topic/Subscriptions/subscription")
	}
	// The run that asked is stamped on every call, so the Azure activity log traces a change back to it.
	be, err := s.backend(ctx, config, "marmot-plugin-servicebus ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	e := &engine{config: config, be: be, req: req, entity: entity}
	name := req.StringParam("namespace")
	namespaces, err := be.namespaces(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(namespaces, func(n nsInfo) bool { return strings.EqualFold(n.Name, name) })
	if i < 0 {
		return nil, ErrOutOfScope
	}
	e.ns = namespaces[i]
	return e, nil
}

func (e *engine) kind() pluginsdk.TargetKind {
	if e.entity.isSubscription() {
		return kindSubscription
	}
	return kindQueue
}

func (e *engine) target() string {
	return strings.ToLower(e.ns.Name) + "/" + e.entity.path()
}

func (e *engine) noun() string {
	if e.entity.isSubscription() {
		return "subscription " + e.entity.path()
	}
	return "queue " + e.entity.path()
}

func (e *engine) inScope() error {
	want := e.ns.Name + "/" + e.entity.path()
	if !slices.ContainsFunc(e.config.Tools.Entities, func(entry string) bool { return strings.EqualFold(entry, want) }) {
		return ErrOutOfScope
	}
	return nil
}

func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func (e *engine) plan(ctx context.Context) (*pluginsdk.ToolPlan, error) {
	if e.req.Tool == toolRuntime {
		return nil, status.Error(codes.InvalidArgument, "tool "+toolRuntime+" only reads and has no plan")
	}
	if err := e.inScope(); err != nil {
		return nil, err
	}
	st, err := e.be.state(ctx, e.ns, e.entity)
	if err != nil {
		return nil, err
	}
	from, to, verb := statusActive, statusDisabled, "Disable"
	if e.req.Tool == toolEnable {
		from, to, verb = statusDisabled, statusActive, "Enable"
	}
	if st.Status != from {
		return nil, fmt.Errorf("%s is %s, not %s: %w", e.noun(), st.Status, from, ErrNotReady)
	}
	plan := &pluginsdk.ToolPlan{
		Target: e.target(), TargetKind: e.kind(),
		Summary:      verb + " " + e.noun() + " in namespace " + e.ns.Name,
		Before:       mustJSON(map[string]any{"status": from}),
		After:        mustJSON(map[string]any{"status": to}),
		Diff:         fmt.Sprintf("- status: %s\n+ status: %s\n", from, to),
		Precondition: fingerprint(e.req.Tool, e.ns.Name, e.entity.path(), st.Status, st.UpdatedAt),
	}
	if to == statusDisabled {
		plan.Warnings = []string{"Senders and receivers of the entity fail while it is disabled."}
	}
	return plan, nil
}

func (e *engine) execute(ctx context.Context) (*pluginsdk.ToolResult, error) {
	if e.req.Tool == toolRuntime {
		info, err := e.be.runtime(ctx, e.ns, e.entity)
		if err != nil {
			return nil, err
		}
		summary := fmt.Sprintf("%s is %s", e.noun(), info.Status)
		if info.DeadLetter != nil {
			summary += fmt.Sprintf(" with %d dead-lettered messages", *info.DeadLetter)
		}
		return &pluginsdk.ToolResult{Target: e.target(), TargetKind: e.kind(), Summary: summary, Output: mustJSON(info)}, nil
	}
	plan, err := e.plan(ctx)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != e.req.Precondition {
		return nil, ErrStale
	}
	to, inverse, verb := statusDisabled, toolEnable, "Disabled"
	if e.req.Tool == toolEnable {
		to, inverse, verb = statusActive, toolDisable, "Enabled"
	}
	if err := e.be.setStatus(ctx, e.ns, e.entity, to); err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: plan.Target, TargetKind: plan.TargetKind, Before: plan.Before, After: plan.After,
		Summary: verb + " " + e.noun() + " in namespace " + e.ns.Name,
		Undo: &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{
			"namespace": e.req.StringParam("namespace"), "entity": e.req.StringParam("entity"),
		}},
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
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
	case http.StatusConflict, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
