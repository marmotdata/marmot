package lambda

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the tools may touch, on top of what the AWS principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Every tool, reads included, needs its function listed; an empty list allows none.
type ToolsConfig struct {
	Functions []string `json:"functions,omitempty" label:"Functions" description:"Function names, or glob patterns such as orders-*, that tools may read and whose reserved concurrency they may set. Empty allows none"`
}

func (t ToolsConfig) validate() error {
	for _, e := range t.Functions {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("tools.functions: an entry is empty")
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.functions: %q is not a name or glob pattern: %w", e, err)
		}
	}
	return nil
}

func (t ToolsConfig) allows(function string) bool {
	for _, e := range t.Functions {
		if ok, _ := path.Match(strings.TrimSpace(e), function); ok {
			return true
		}
	}
	return false
}

// kindFunction is the one kind of object the tools and the trigger name.
const kindFunction pluginsdk.TargetKind = "lambda/function"

// Tool names.
const (
	toolFunctionErrors    = "get_function_errors"
	toolReservedConc      = "set_reserved_concurrency"
	functionNamePattern   = `[A-Za-z0-9_-]{1,64}`
	maxReservedConcurrent = 10000
	maxMappingsOut        = 100
)

var functionParam = pluginsdk.ToolParam{
	Name: "function", Description: "Name of the Lambda function, as the function asset's name shows", Type: pluginsdk.ParamString,
	Required: true, MaxLength: 64, Pattern: functionNamePattern,
}

// ToolSpecs is the plugin's tool manifest. The read returns what Lambda records about a function's health. The write sets or removes one function's reserved concurrency, with 0 as a kill switch, and is undone by setting the previous value back. No tool invokes, deploys or deletes a function.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolFunctionErrors, Version: 1,
			Title:         "Read a function's errors",
			Description:   "Returns what Lambda records about a Lambda function's health: its state and last update status with their reasons, its reserved concurrency, its dead letter queue, and each event source mapping's state and last processing result. Invocation errors are in CloudWatch, not the Lambda API, so they are not included.",
			Targets:       []pluginsdk.TargetKind{kindFunction},
			Params:        []pluginsdk.ToolParam{functionParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolReservedConc, Version: 1,
			Title:       "Set a function's reserved concurrency",
			Description: "Sets how many instances of a Lambda function may run at once, reserving them from the account's pool, or removes the reservation so the function shares the unreserved pool. 0 stops every invocation, a kill switch: event source mappings stop polling, asynchronous events wait and are retried, and synchronous callers are throttled. Undone by setting the previous value back.",
			Targets:     []pluginsdk.TargetKind{kindFunction},
			Params: []pluginsdk.ToolParam{functionParam,
				{Name: "reserved", Description: "Instances to reserve for the function; 0 stops every invocation", Type: pluginsdk.ParamInt, Min: 0, Max: maxReservedConcurrent},
				{Name: "unreserved", Description: "Remove the function's reservation so it shares the account's unreserved pool; give no reserved with it", Type: pluginsdk.ParamBool}},
			Reversibility: pluginsdk.ReversibilityReversible,
			// The setting comes back exactly, but 0 or a low value throttles the function until it does.
			Risk:    pluginsdk.RiskCostly,
			Inverse: toolReservedConc,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	errStale      = errors.New("the target has changed since the tool was planned; plan it again")
	errOutOfScope = errors.New("outside the tools settings")
	errRefused    = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

func (s *Source) toolSession(ctx context.Context, rawConfig pluginsdk.RawConfig, function string) (lambdaAPI, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if !config.Tools.allows(function) {
		return nil, fmt.Errorf("%w: tools.functions does not list function %s", errOutOfScope, function)
	}
	return s.clientFor(ctx, config)
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	c, err := s.toolSession(ctx, rawConfig, req.StringParam("function"))
	if err != nil {
		return nil, wireError(err)
	}
	p, err := plan(ctx, c, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	c, err := s.toolSession(ctx, rawConfig, req.StringParam("function"))
	if err != nil {
		return nil, wireError(err)
	}
	if req.Tool == toolFunctionErrors {
		result, err := readFunctionErrors(ctx, c, req.StringParam("function"))
		return result, wireError(err)
	}
	// A write: plan again against the function as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, wireError(fmt.Errorf("%w: %v", errStale, err))
		}
		return nil, wireError(err)
	}
	if p.Precondition != req.Precondition {
		return nil, wireError(errStale)
	}
	// Lambda records no reason with a call, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Lambda tool")
	result, err := p.apply(ctx)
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
	switch {
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "ResourceNotFoundException":
			return status.Error(codes.NotFound, err.Error())
		case "AccessDeniedException", "AccessDenied":
			return status.Error(codes.PermissionDenied, err.Error())
		case "ResourceConflictException", "InvalidParameterValueException", "LimitExceededException":
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw, as a digest of the fields the tool depends on.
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

func functionTarget(name string) string { return "function/" + name }

// reservation reads a function's reserved concurrency: nil when it has none, and 0 for the kill switch.
func reservation(ctx context.Context, c lambdaAPI, name string) (*int32, error) {
	out, err := c.GetFunctionConcurrency(ctx, &lambda.GetFunctionConcurrencyInput{FunctionName: aws.String(name)})
	if err != nil {
		return nil, fmt.Errorf("reading the reserved concurrency of function %s: %w", name, err)
	}
	return out.ReservedConcurrentExecutions, nil
}

func concurrencyState(r *int32) map[string]any {
	if r == nil {
		return map[string]any{"reserved": nil, "unreserved": true}
	}
	return map[string]any{"reserved": *r, "unreserved": false}
}

func plan(ctx context.Context, c lambdaAPI, req pluginsdk.ToolRequest) (*toolPlan, error) {
	if req.Tool != toolReservedConc {
		return nil, fmt.Errorf("unknown tool %q", req.Tool)
	}
	name := req.StringParam("function")
	reserved, hasReserved := req.IntParam("reserved")
	unreserved := req.BoolParam("unreserved")
	if hasReserved == unreserved {
		return nil, refuse("give either reserved or unreserved")
	}
	fn, err := c.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: aws.String(name)})
	if err != nil {
		return nil, fmt.Errorf("reading function %s: %w", name, err)
	}
	current, err := reservation(ctx, c, name)
	if err != nil {
		return nil, err
	}
	var want *int32
	if hasReserved {
		want = aws.Int32(int32(reserved)) //nolint:gosec // G115: the manifest bounds it to 0-10000
	}
	if (current == nil && want == nil) || (current != nil && want != nil && *current == *want) {
		return nil, refuse("function %s already has that reserved concurrency", name)
	}

	target := functionTarget(name)
	before, after := concurrencyState(current), concurrencyState(want)
	var summary string
	var warnings []string
	switch {
	case want == nil:
		summary = fmt.Sprintf("Remove the reserved concurrency of function %s so it shares the account's unreserved pool", name)
	case *want == 0:
		summary = fmt.Sprintf("Stop every invocation of function %s by reserving 0 concurrency", name)
		warnings = append(warnings, "event source mappings stop polling, asynchronous events wait and are retried until their maximum age, and synchronous callers are throttled until the reservation is raised or removed")
	default:
		summary = fmt.Sprintf("Reserve %d concurrency for function %s", *want, name)
		warnings = append(warnings, "a reservation caps the function and takes the same number out of the pool every other function in the account shares")
	}
	// The undo receipt is this tool with the value the function had before.
	undo := map[string]any{"function": name}
	if current == nil {
		undo["unreserved"] = true
	} else {
		undo["reserved"] = int64(*current)
	}
	state := map[string]any{"function": aws.ToString(fn.Configuration.FunctionArn), "current": before}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindFunction, Summary: summary,
			Before: raw(before), After: raw(after),
			Diff:         fmt.Sprintf("- reserved concurrency: %s\n+ reserved concurrency: %s\n", describe(current), describe(want)),
			Precondition: precondition(state), Warnings: warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if want == nil {
				if _, err := c.DeleteFunctionConcurrency(ctx, &lambda.DeleteFunctionConcurrencyInput{FunctionName: aws.String(name)}); err != nil {
					return nil, fmt.Errorf("removing the reserved concurrency of function %s: %w", name, err)
				}
			} else if _, err := c.PutFunctionConcurrency(ctx, &lambda.PutFunctionConcurrencyInput{FunctionName: aws.String(name), ReservedConcurrentExecutions: want}); err != nil {
				return nil, fmt.Errorf("setting the reserved concurrency of function %s: %w", name, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindFunction, Summary: summary, Warnings: warnings,
				Before: raw(before), After: raw(after),
				Undo: &pluginsdk.ToolRequest{Tool: toolReservedConc, Params: undo},
			}, nil
		},
	}, nil
}

func describe(r *int32) string {
	if r == nil {
		return "none (unreserved pool)"
	}
	return fmt.Sprint(*r)
}

func readFunctionErrors(ctx context.Context, c lambdaAPI, name string) (*pluginsdk.ToolResult, error) {
	fn, err := c.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: aws.String(name)})
	if err != nil {
		return nil, fmt.Errorf("reading function %s: %w", name, err)
	}
	cfg := fn.Configuration
	if cfg == nil {
		cfg = &types.FunctionConfiguration{}
	}
	out := map[string]any{
		"function":     name,
		"function_arn": aws.ToString(cfg.FunctionArn),
		"state":        string(cfg.State),
	}
	for key, v := range map[string]string{
		"state_reason":                   aws.ToString(cfg.StateReason),
		"state_reason_code":              string(cfg.StateReasonCode),
		"last_update_status":             string(cfg.LastUpdateStatus),
		"last_update_status_reason":      aws.ToString(cfg.LastUpdateStatusReason),
		"last_update_status_reason_code": string(cfg.LastUpdateStatusReasonCode),
	} {
		if v != "" {
			out[key] = v
		}
	}
	r, err := reservation(ctx, c, name)
	if err != nil {
		return nil, err
	}
	if r != nil {
		out["reserved_concurrency"] = *r
	}
	if cfg.DeadLetterConfig != nil && cfg.DeadLetterConfig.TargetArn != nil {
		out["dead_letter_target_arn"] = *cfg.DeadLetterConfig.TargetArn
	}

	type mapping struct {
		EventSourceArn        string `json:"event_source_arn,omitempty"`
		State                 string `json:"state,omitempty"`
		StateTransitionReason string `json:"state_transition_reason,omitempty"`
		LastProcessingResult  string `json:"last_processing_result,omitempty"`
	}
	mappings := []mapping{}
	truncated := false
	paginator := lambda.NewListEventSourceMappingsPaginator(c, &lambda.ListEventSourceMappingsInput{FunctionName: aws.String(name)})
	for paginator.HasMorePages() && !truncated {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing the event source mappings of function %s: %w", name, err)
		}
		for _, m := range page.EventSourceMappings {
			if len(mappings) == maxMappingsOut {
				truncated = true
				break
			}
			mappings = append(mappings, mapping{
				EventSourceArn: aws.ToString(m.EventSourceArn), State: aws.ToString(m.State),
				StateTransitionReason: aws.ToString(m.StateTransitionReason), LastProcessingResult: aws.ToString(m.LastProcessingResult),
			})
		}
	}
	out["event_source_mappings"] = mappings
	out["event_source_mappings_truncated"] = truncated

	summary := fmt.Sprintf("Function %s is %s", name, describeState(cfg.State))
	if cfg.LastUpdateStatus != "" {
		summary += fmt.Sprintf(" and its last update is %s", cfg.LastUpdateStatus)
	}
	return &pluginsdk.ToolResult{
		Target: functionTarget(name), TargetKind: kindFunction,
		Summary: summary, Output: raw(out),
	}, nil
}

func describeState(s types.State) string {
	if s == "" {
		return "in an unknown state"
	}
	return string(s)
}
