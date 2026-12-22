package posthog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the PostHog key itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	EventProjects []string `json:"event_projects,omitempty" label:"Projects whose events tools may edit" description:"IDs of the projects whose event descriptions and verified state tools may change. Empty allows none."`
	FeatureFlags  []string `json:"feature_flags,omitempty" label:"Feature flags tools may switch" description:"Feature flags tools may switch on and off, each as project ID and flag key, such as 12345/new-checkout. Empty allows none."`
}

var (
	digits      = regexp.MustCompile(`^[0-9]{1,18}$`)
	flagKeyChar = `[A-Za-z0-9_-]`
	flagEntry   = regexp.MustCompile(`^[0-9]{1,18}/` + flagKeyChar + `{1,400}$`)
)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, v := range c.EventProjects {
		if !digits.MatchString(v) {
			return fmt.Errorf("tools.event_projects: %q is not a PostHog project ID", v)
		}
	}
	for _, v := range c.FeatureFlags {
		if !flagEntry.MatchString(v) {
			return fmt.Errorf("tools.feature_flags: %q is not a project ID and flag key such as 12345/new-checkout", v)
		}
	}
	return nil
}

func (c *ToolsConfig) allowedEventProject(projectID int64) bool {
	return slices.Contains(c.EventProjects, strconv.FormatInt(projectID, 10))
}

func (c *ToolsConfig) allowedFlag(projectID int64, key string) bool {
	return slices.Contains(c.FeatureFlags, fmt.Sprintf("%d/%s", projectID, key))
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindInsight     pluginsdk.TargetKind = "posthog/insight"
	kindEvent       pluginsdk.TargetKind = "posthog/event"
	kindFeatureFlag pluginsdk.TargetKind = "posthog/featureflag"
)

// Tool names.
const (
	toolInsightResult    = "get_insight_result"
	toolEventDescription = "set_event_description"
	toolVerifyEvent      = "set_event_verified"
	toolUnverifyEvent    = "unset_event_verified"
	toolEnableFlag       = "enable_feature_flag"
	toolDisableFlag      = "disable_feature_flag"
)

const (
	defaultResultRows = 100
	maxResultRows     = 1000
	// maxResultBytes keeps a result well inside what Serve lets a read return.
	maxResultBytes     = pluginsdk.MaxReadOutputBytes - 16<<10
	maxDescriptionSize = 4096
)

var (
	projectParam = pluginsdk.ToolParam{
		Name: "project_id", Description: "PostHog project ID, as the asset's project_id metadata shows", Type: pluginsdk.ParamInt,
		Required: true, Min: 1, Max: 1<<53 - 1,
	}
	definitionParam = pluginsdk.ToolParam{
		Name: "definition_id", Description: "ID of the event definition, as the event's definition_id metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: `[0-9a-fA-F-]{1,64}`,
	}
	flagKeyParam = pluginsdk.ToolParam{
		Name: "flag_key", Description: "Key of the feature flag, as the flag's key metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 400, Pattern: flagKeyChar + `+`,
	}
)

// ToolSpecs is the plugin's tool manifest. The read returns an insight's cached result. The writes change one event definition's description or verified state in an allowed project, or switch one allowed feature flag on or off; none creates or deletes anything, changes a flag's conditions or rollout, or touches a person.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolInsightResult, Version: 1,
			Title:       "Read an insight's result",
			Description: "Returns the result PostHog last calculated for a saved insight, cut to at most max_rows rows. It never starts a calculation, so an insight nobody has opened lately may have no result.",
			Targets:     []pluginsdk.TargetKind{kindInsight},
			Params: []pluginsdk.ToolParam{
				projectParam,
				{Name: "short_id", Description: "Short ID of the insight, as the insight's short_id metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 16, Pattern: `[A-Za-z0-9]+`},
				{Name: "max_rows", Description: "Most rows or series to return. Defaults to 100", Type: pluginsdk.ParamInt, Min: 1, Max: maxResultRows},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolEventDescription, Version: 1,
			Title:       "Set an event's description",
			Description: "Replaces the description of an event definition in an allowed project. Undone by setting back the description the result names. Needs a PostHog plan with event descriptions.",
			Targets:     []pluginsdk.TargetKind{kindEvent},
			Params: []pluginsdk.ToolParam{
				projectParam, definitionParam,
				{Name: "description", Description: "The new description. Empty clears it", Type: pluginsdk.ParamString, Required: true, MaxLength: maxDescriptionSize, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEventDescription,
		},
		{
			Name: toolVerifyEvent, Version: 1,
			Title:         "Mark an event verified",
			Description:   "Marks an event definition in an allowed project as verified, so PostHog shows it as a trusted event. Undone by unset_event_verified.",
			Targets:       []pluginsdk.TargetKind{kindEvent},
			Params:        []pluginsdk.ToolParam{projectParam, definitionParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnverifyEvent,
		},
		{
			Name: toolUnverifyEvent, Version: 1,
			Title:         "Remove an event's verified mark",
			Description:   "Removes the verified mark from an event definition in an allowed project. Undone by set_event_verified.",
			Targets:       []pluginsdk.TargetKind{kindEvent},
			Params:        []pluginsdk.ToolParam{projectParam, definitionParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolVerifyEvent,
		},
		{
			Name: toolEnableFlag, Version: 1,
			Title:         "Switch a feature flag on",
			Description:   "Switches on an allowed feature flag, so it is served to the people its release conditions match. Its conditions and rollout are left as they are. Undone by disable_feature_flag.",
			Targets:       []pluginsdk.TargetKind{kindFeatureFlag},
			Params:        []pluginsdk.ToolParam{projectParam, flagKeyParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDisableFlag,
		},
		{
			Name: toolDisableFlag, Version: 1,
			Title:         "Switch a feature flag off",
			Description:   "Switches off an allowed feature flag, so it evaluates to false for everyone. Its conditions and rollout are kept. Undone by enable_feature_flag.",
			Targets:       []pluginsdk.TargetKind{kindFeatureFlag},
			Params:        []pluginsdk.ToolParam{projectParam, flagKeyParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEnableFlag,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errRefused is a tool that cannot run against the target as it is, such as verifying an event already verified.
	errRefused = errors.New("refused")
	// errOutOfScope is a target the runner's tools settings do not allow.
	errOutOfScope = errors.New("not allowed by the pipeline's tools settings")
	// errStale is a target that has moved on since its tool was planned.
	errStale = errors.New("the target has changed since the tool was planned; plan it again")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, config, c, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs the read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, c, err := s.toolClient(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, config, c, req)
	return result, wireError(err)
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig) (*Config, *client, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.client(ctx, config)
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
	var ae *apiError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized || ae.Status == http.StatusPaymentRequired):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on.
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

func projectID(req pluginsdk.ToolRequest) int64 {
	n, _ := req.IntParam("project_id")
	return n
}

func plan(ctx context.Context, config *Config, c *client, req pluginsdk.ToolRequest) (*toolPlan, error) {
	pid := projectID(req)
	switch req.Tool {
	case toolEventDescription, toolVerifyEvent, toolUnverifyEvent:
		if !config.Tools.allowedEventProject(pid) {
			return nil, fmt.Errorf("project %d is %w: allow it in tools.event_projects", pid, errOutOfScope)
		}
		return planEvent(ctx, c, req, pid)
	case toolEnableFlag, toolDisableFlag:
		key := req.StringParam("flag_key")
		if !config.Tools.allowedFlag(pid, key) {
			return nil, fmt.Errorf("feature flag %d/%s is %w: allow it in tools.feature_flags", pid, key, errOutOfScope)
		}
		return planFlag(ctx, c, req, pid, key)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func planEvent(ctx context.Context, c *client, req pluginsdk.ToolRequest, pid int64) (*toolPlan, error) {
	id := req.StringParam("definition_id")
	ev, err := c.getEventDefinition(ctx, pid, id)
	if err != nil {
		return nil, fmt.Errorf("reading event definition %s in PostHog project %d: %w", id, pid, err)
	}
	label := fmt.Sprintf("event %q in PostHog project %d", ev.Name, pid)
	target := fmt.Sprintf("event/%d/%s", pid, ev.ID)
	undoParams := map[string]any{"project_id": pid, "definition_id": ev.ID}

	if req.Tool == toolEventDescription {
		before := deref(ev.Description)
		after := strings.TrimSpace(req.StringParam("description"))
		if before == after {
			return nil, refuse("%s already has that description", label)
		}
		summary := fmt.Sprintf("Set the description of %s", label)
		undo := map[string]any{"project_id": pid, "definition_id": ev.ID, "description": before}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindEvent, Summary: summary,
				Before:       raw(map[string]any{"description": before}),
				After:        raw(map[string]any{"description": after}),
				Diff:         lineDiff("description", before, after),
				Precondition: precondition(map[string]any{"description": before}),
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				updated, err := c.patchEventDefinition(ctx, pid, ev.ID, map[string]any{"description": after})
				if err != nil {
					return nil, fmt.Errorf("changing %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindEvent, Summary: summary,
					Before: raw(map[string]any{"description": before}),
					After:  raw(map[string]any{"description": deref(updated.Description)}),
					Undo:   &pluginsdk.ToolRequest{Tool: toolEventDescription, Params: undo},
				}, nil
			},
		}, nil
	}

	verify := req.Tool == toolVerifyEvent
	if ev.Verified == verify {
		word := "not verified"
		if verify {
			word = "verified"
		}
		return nil, refuse("%s is already %s", label, word)
	}
	undo, summary := toolUnverifyEvent, fmt.Sprintf("Mark %s as verified", label)
	if !verify {
		undo, summary = toolVerifyEvent, fmt.Sprintf("Remove the verified mark from %s", label)
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindEvent, Summary: summary,
			Before:       raw(map[string]any{"verified": ev.Verified}),
			After:        raw(map[string]any{"verified": verify}),
			Diff:         fmt.Sprintf("- verified: %t\n+ verified: %t\n", ev.Verified, verify),
			Precondition: precondition(map[string]any{"verified": ev.Verified}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			updated, err := c.patchEventDefinition(ctx, pid, ev.ID, map[string]any{"verified": verify})
			if err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindEvent, Summary: summary,
				Before: raw(map[string]any{"verified": ev.Verified}),
				After:  raw(map[string]any{"verified": updated.Verified}),
				Undo:   &pluginsdk.ToolRequest{Tool: undo, Params: undoParams},
			}, nil
		},
	}, nil
}

func planFlag(ctx context.Context, c *client, req pluginsdk.ToolRequest, pid int64, key string) (*toolPlan, error) {
	flag, err := c.findFeatureFlag(ctx, pid, key)
	if err != nil {
		return nil, fmt.Errorf("reading feature flag %s in PostHog project %d: %w", key, pid, err)
	}
	label := fmt.Sprintf("feature flag %s in PostHog project %d", key, pid)
	enable := req.Tool == toolEnableFlag
	if flag.Archived {
		return nil, refuse("%s is archived", label)
	}
	if flag.Active == enable {
		word := "off"
		if enable {
			word = "on"
		}
		return nil, refuse("%s is already %s", label, word)
	}
	undo, summary := toolDisableFlag, fmt.Sprintf("Switch on %s, served as: %s", label, rolloutSummary(flag.Filters))
	warnings := []string{"the change reaches every app that evaluates the flag within moments"}
	if !enable {
		undo, summary = toolEnableFlag, fmt.Sprintf("Switch off %s, so it evaluates to false for everyone", label)
	}
	target := fmt.Sprintf("feature_flag/%d/%s", pid, key)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindFeatureFlag, Summary: summary,
			Before:       raw(map[string]any{"active": flag.Active}),
			After:        raw(map[string]any{"active": enable}),
			Diff:         fmt.Sprintf("- active: %t\n+ active: %t\n", flag.Active, enable),
			Precondition: precondition(map[string]any{"active": flag.Active, "version": flag.Version, "id": flag.ID}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			updated, err := c.setFlagActive(ctx, pid, flag.ID, enable)
			if err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindFeatureFlag, Summary: summary,
				Before: raw(map[string]any{"active": flag.Active}),
				After:  raw(map[string]any{"active": updated.Active}),
				Undo:   &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"project_id": pid, "flag_key": key}},
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, config *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolInsightResult {
		rows, ok := req.IntParam("max_rows")
		if !ok {
			rows = defaultResultRows
		}
		return readInsightResult(ctx, config, c, projectID(req), req.StringParam("short_id"), int(rows))
	}

	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, config, c, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// PostHog records the key's owner as who made the change; the task run and the person behind it go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running PostHog tool")
	return p.apply(ctx)
}

// readInsightResult returns an insight's cached result with only the fields that describe it: who made it is left out.
func readInsightResult(ctx context.Context, config *Config, c *client, pid int64, shortID string, maxRows int) (*pluginsdk.ToolResult, error) {
	if len(config.Projects) > 0 {
		ps, _, err := projects(ctx, c, config.PageSize, config.Projects)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(ps, func(p project) bool { return p.ID == pid }) {
			return nil, fmt.Errorf("project %d is %w: it is not one of the pipeline's projects", pid, errOutOfScope)
		}
	}
	in, err := c.getInsightResult(ctx, pid, shortID)
	if err != nil {
		return nil, fmt.Errorf("reading insight %s in PostHog project %d: %w", shortID, pid, err)
	}
	str := func(key string) string {
		var s string
		_ = json.Unmarshal(in[key], &s)
		return s
	}
	out := map[string]any{
		"short_id":     shortID,
		"name":         orDefault(str("name"), str("derived_name")),
		"query_kind":   queryKind(in["query"]),
		"last_refresh": str("last_refresh"),
	}
	if cols := in["columns"]; len(cols) > 0 && string(cols) != "null" {
		out["columns"] = cols
	}
	result := in["result"]
	summary := fmt.Sprintf("Cached result of PostHog insight %s", shortID)
	if len(result) == 0 || string(result) == "null" {
		out["result"] = nil
		out["note"] = "PostHog has no cached result for this insight; opening it in PostHog calculates one"
		summary = fmt.Sprintf("PostHog insight %s has no cached result", shortID)
	} else {
		capped, total, truncated := capResult(result, maxRows, maxResultBytes)
		out["result"] = capped
		out["truncated"] = truncated
		if total >= 0 {
			out["total_rows"] = total
		}
	}
	data, err := jsonOutput(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: fmt.Sprintf("insight/%d/%s", pid, shortID), TargetKind: kindInsight,
		Summary: summary,
		Output:  data,
		// Series labels and breakdown values come from the events people's apps send.
		Untrusted: true,
	}, nil
}

// capResult cuts a result to at most maxRows rows and maxBytes of JSON. A result that is not a list is kept whole when it fits and dropped when it does not. total is the number of rows before the cut, or -1 for a result that is not a list.
func capResult(result json.RawMessage, maxRows, maxBytes int) (json.RawMessage, int, bool) {
	var rows []json.RawMessage
	if json.Unmarshal(result, &rows) != nil {
		if len(result) <= maxBytes {
			return result, -1, false
		}
		return nil, -1, true
	}
	total := len(rows)
	truncated := false
	if len(rows) > maxRows {
		rows, truncated = rows[:maxRows], true
	}
	size := 2
	for i, r := range rows {
		size += len(r) + 1
		if size > maxBytes {
			rows, truncated = rows[:i], true
			break
		}
	}
	data, _ := json.Marshal(rows)
	return data, total, truncated
}

// lineDiff renders a changed text field for people.
func lineDiff(field, before, after string) string {
	var b strings.Builder
	for _, l := range strings.Split(before, "\n") {
		fmt.Fprintf(&b, "- %s: %s\n", field, l)
	}
	for _, l := range strings.Split(after, "\n") {
		fmt.Fprintf(&b, "+ %s: %s\n", field, l)
	}
	return b.String()
}

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
