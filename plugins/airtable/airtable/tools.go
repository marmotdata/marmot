package airtable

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
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Bases []string `json:"bases,omitempty" label:"Bases tools may change" description:"IDs of the bases whose table and field descriptions tools may change. Changing them needs the schema.bases:write scope. Empty allows nothing."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	if len(c.Bases) > maxConfigListSize {
		return fmt.Errorf("tools.bases takes at most %d base IDs", maxConfigListSize)
	}
	for _, id := range c.Bases {
		if !baseIDPattern.MatchString(id) {
			return fmt.Errorf("tools.bases: %q is not an Airtable base ID", id)
		}
	}
	return nil
}

func (c *ToolsConfig) allowed(baseID string) bool {
	return slices.Contains(c.Bases, baseID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindTable pluginsdk.TargetKind = "airtable/table"
	kindField pluginsdk.TargetKind = "airtable/field"
	kindBase  pluginsdk.TargetKind = "airtable/base"
)

// Tool names and bounds.
const (
	toolSetTableDescription = "set_table_description"
	toolSetFieldDescription = "set_field_description"

	// maxDescriptionChars is the longest description Airtable takes for a table or a field.
	maxDescriptionChars = 20000
)

var (
	baseIDParam = pluginsdk.ToolParam{
		Name: "base_id", Description: "ID of the base, the part of its URL that starts with app", Type: pluginsdk.ParamString, Required: true, MaxLength: 17, Pattern: `app[A-Za-z0-9]{14}`,
	}
	tableIDParam = pluginsdk.ToolParam{
		Name: "table_id", Description: "ID of the table, starting with tbl, as the table's metadata in Marmot gives it", Type: pluginsdk.ParamString, Required: true, MaxLength: 17, Pattern: `tbl[A-Za-z0-9]{14}`,
	}
	fieldIDParam = pluginsdk.ToolParam{
		Name: "field_id", Description: "ID of the field, starting with fld, as the table's column in Marmot gives it", Type: pluginsdk.ParamString, Required: true, MaxLength: 17, Pattern: `fld[A-Za-z0-9]{14}`,
	}
	descriptionParam = pluginsdk.ToolParam{
		Name: "description", Description: "The new description, at most 20,000 characters. It cannot be empty", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxLongStringParamLength, Multiline: true,
	}
)

// ToolSpecs is the plugin's tool manifest. Both tools change one description in a base the runner allows, and each is undone by itself with the previous text; neither changes a record, a field's type or a name.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:          toolSetTableDescription,
			Version:       1,
			Title:         "Set a table description",
			Description:   "Replaces the description of a table in an allowed base. Undone by setting the previous description again; a table that had none cannot have it cleared through the API, so that change has no undo.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{baseIDParam, tableIDParam, descriptionParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetTableDescription,
		},
		{
			Name:          toolSetFieldDescription,
			Version:       1,
			Title:         "Set a field description",
			Description:   "Replaces the description of a field in a table of an allowed base. Undone by setting the previous description again; a field that had none cannot have it cleared through the API, so that change has no undo.",
			Targets:       []pluginsdk.TargetKind{kindField},
			Params:        []pluginsdk.ToolParam{baseIDParam, tableIDParam, fieldIDParam, descriptionParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetFieldDescription,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a base the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change that would change nothing.
	ErrState = errors.New("not in a state that allows this")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// PlanTool previews a change without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	c, config, err := s.toolClient(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := prepare(ctx, c, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// ExecuteTool makes a change only if its target is still in the state its plan saw. Airtable has no conditional writes, so the check is a fresh read just before the write.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	c, config, err := s.toolClient(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := prepare(ctx, c, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	if p.precondition != req.Precondition {
		return nil, wireError(fmt.Errorf("%s %w", p.target, ErrStale))
	}
	afterState, err := p.run(ctx)
	if err != nil {
		return nil, wireError(err)
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: p.undo, Warnings: p.warnings,
	}, nil
}

func (s *Source) toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*client, *Config, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-airtable/tools (origin %s)", origin))
	if err != nil {
		return nil, nil, err
	}
	return c, config, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

// prepared is what a change would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	undo         *pluginsdk.ToolRequest
	// run makes the change; only ExecuteTool calls it.
	run func(ctx context.Context) (after any, err error)
}

// descriptionState is a description as tools show it.
type descriptionState struct {
	Description string `json:"description"`
}

// digest names a description's current text, so a change refuses to run when it changed after its plan.
func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:32]
}

// checkDescription trims a new description and refuses one Airtable would not take.
func checkDescription(raw string) (string, error) {
	d := strings.TrimSpace(raw)
	if d == "" {
		return "", status.Error(codes.InvalidArgument, "description must not be empty")
	}
	if utf8.RuneCountInString(d) > maxDescriptionChars {
		return "", status.Errorf(codes.InvalidArgument, "description must be at most %d characters", maxDescriptionChars)
	}
	return d, nil
}

func prepare(ctx context.Context, c *client, config *Config, req pluginsdk.ToolRequest) (*prepared, error) {
	baseID, tableID := req.StringParam("base_id"), req.StringParam("table_id")
	if !config.Tools.allowed(baseID) {
		return nil, fmt.Errorf("base %s is %w: allow it in tools.bases", baseID, ErrOutOfScope)
	}
	desc, err := checkDescription(req.StringParam("description"))
	if err != nil {
		return nil, err
	}
	tables, err := readTables(ctx, c, baseID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(tables, func(t table) bool { return t.ID == tableID })
	if i < 0 {
		return nil, status.Errorf(codes.NotFound, "base %s has no table %s", baseID, tableID)
	}
	t := &tables[i]

	var (
		current, what, path, target string
		kind                        pluginsdk.TargetKind
		params                      map[string]any
	)
	switch req.Tool {
	case toolSetTableDescription:
		current, what = t.Description, fmt.Sprintf("table %q", oneLine(t.Name))
		path = basePath(baseID) + "/tables/" + tableID
		target, kind = "table/"+baseID+"/"+tableID, kindTable
		params = map[string]any{"base_id": baseID, "table_id": tableID}
	case toolSetFieldDescription:
		fieldID := req.StringParam("field_id")
		f := t.field(fieldID)
		if f == nil {
			return nil, status.Errorf(codes.NotFound, "table %s has no field %s", tableID, fieldID)
		}
		current, what = f.Description, fmt.Sprintf("field %q of table %q", oneLine(f.Name), oneLine(t.Name))
		path = basePath(baseID) + "/tables/" + tableID + "/fields/" + fieldID
		target, kind = "field/"+baseID+"/"+tableID+"/"+fieldID, kindField
		params = map[string]any{"base_id": baseID, "table_id": tableID, "field_id": fieldID}
	default:
		return nil, fmt.Errorf("unknown tool %q", req.Tool)
	}
	if strings.TrimSpace(current) == desc {
		return nil, fmt.Errorf("%s already has this description: %w", what, ErrState)
	}
	p := &prepared{
		target:       target,
		kind:         kind,
		summary:      fmt.Sprintf("Set the description of %s in base %s", what, baseID),
		before:       descriptionState{Description: current},
		after:        descriptionState{Description: desc},
		precondition: "description:" + digest(current),
	}
	switch {
	case strings.TrimSpace(current) == "":
		p.warnings = append(p.warnings, "It has no description now, and Airtable cannot clear one through the API, so this change has no undo.")
	case stripControl(current) != current:
		p.warnings = append(p.warnings, "The description now holds control characters a tool cannot write, so this change has no undo.")
	default:
		undo := map[string]any{"description": current}
		for k, v := range params {
			undo[k] = v
		}
		p.undo = &pluginsdk.ToolRequest{Tool: req.Tool, Params: undo}
	}
	p.run = func(ctx context.Context) (any, error) {
		var out struct {
			Description string `json:"description"`
		}
		if err := c.write(ctx, http.MethodPatch, path, map[string]string{"description": desc}, &out); err != nil {
			return nil, err
		}
		return descriptionState{Description: out.Description}, nil
	}
	return p, nil
}
