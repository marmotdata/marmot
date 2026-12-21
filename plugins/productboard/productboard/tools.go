package productboard

import (
	"context"
	"errors"
	"net/http"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Products   []string `json:"products,omitempty" label:"Products tools may change" description:"IDs of the products under which tools may create features, delete the features they created and change feature statuses, in any of their components. Empty allows none."`
	Components []string `json:"components,omitempty" label:"Components tools may change" description:"IDs of the components, and the components nested in them, in which tools may create features, delete the features they created and change feature statuses. Empty allows none."`
}

// Validate checks the tools settings and lower-cases their IDs.
func (c *ToolsConfig) Validate() error {
	var err error
	if c.Products, err = checkIDs("tools.products", c.Products); err != nil {
		return err
	}
	if c.Components, err = checkIDs("tools.components", c.Components); err != nil {
		return err
	}
	return nil
}

// writable says whether any entity on a chain, the target itself included, is a product or component the tools may change.
func (c *ToolsConfig) writable(chain []*entity) bool {
	for _, e := range chain {
		switch e.Type {
		case apiProduct:
			if slices.Contains(c.Products, e.ID) {
				return true
			}
		case apiComponent:
			if slices.Contains(c.Components, e.ID) {
				return true
			}
		}
	}
	return false
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindParent  pluginsdk.TargetKind = "productboard/parent"
	kindFeature pluginsdk.TargetKind = "productboard/feature"
)

// Tool names and bounds.
const (
	toolCreateFeature = "create_feature"
	toolDeleteFeature = "delete_feature"
	toolUpdateStatus  = "update_feature_status"
	uuidChars         = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	maxFeatureName    = 255
	maxStatusLength   = 255
	receiptHexLen     = 32
)

var featureIDParam = pluginsdk.ToolParam{
	Name: "feature_id", Description: "Productboard ID of the feature", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars,
}

// ToolSpecs is the plugin's tool manifest. The writes create and delete the plugin's own features and change a feature's status, each only under a product or component the runner allows. None changes a product, a component, a description, an owner, a note or a customer.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolCreateFeature,
			Version:     1,
			Title:       "Create a feature",
			Description: "Creates a feature with the given name under an allowed product or component, with one of the workspace's feature statuses or its default. Undone by deleting the feature, which only a feature this tool created allows.",
			Targets:     []pluginsdk.TargetKind{kindParent},
			Params: []pluginsdk.ToolParam{
				{Name: "parent_id", Description: "ID of the product or component to create the feature under", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars},
				{Name: "name", Description: "Name of the feature", Type: pluginsdk.ParamString, Required: true, MaxLength: maxFeatureName},
				{Name: "status", Description: "Status to create the feature with, exactly as the workspace names it. Leave empty for the workspace's default", Type: pluginsdk.ParamString, MaxLength: maxStatusLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteFeature,
		},
		{
			// Here as create_feature's inverse. It deletes only a feature create_feature made, proven by the receipt it returned, which nothing else can make.
			Name:        toolDeleteFeature,
			Version:     1,
			Title:       "Delete a created feature",
			Description: "Deletes a feature create_feature made under an allowed product or component, named by the feature and the receipt create_feature returned, so it cannot delete anyone else's feature. A feature made before the token changed must be deleted in Productboard. Undone by creating a feature with the same name and status under the same parent.",
			Targets:     []pluginsdk.TargetKind{kindFeature},
			Params: []pluginsdk.ToolParam{
				featureIDParam,
				{Name: "receipt", Description: "The receipt create_feature returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCreateFeature,
		},
		{
			Name:        toolUpdateStatus,
			Version:     1,
			Title:       "Change a feature's status",
			Description: "Sets the status of a feature or subfeature under an allowed product or component to another of the workspace's statuses for it. Undone by setting the status it had before.",
			Targets:     []pluginsdk.TargetKind{kindFeature},
			Params: []pluginsdk.ToolParam{
				featureIDParam,
				{Name: "status", Description: "Status to set, exactly as the workspace names it", Type: pluginsdk.ParamString, Required: true, MaxLength: maxStatusLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateStatus,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a product or component the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a feature create_feature did not make with this token.
	ErrNotOurs = errors.New("not created by create_feature with this token")
	// ErrState refuses a change the target's state does not allow, such as setting the status a feature already has.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for an entity the token cannot see.
	ErrNotFound = errors.New("not found")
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
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusTooManyRequests:
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	return err
}
