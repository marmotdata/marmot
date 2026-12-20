package redshift

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the AWS identity and database user may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Clusters []string `json:"clusters,omitempty" label:"Clusters tools may pause and resume" description:"Identifiers of the provisioned clusters tools may pause and resume. Empty allows neither."`
	Schemas  []string `json:"schemas,omitempty" label:"Schemas whose materialised views tools may refresh" description:"Schemas, as database.schema, whose materialised views tools may refresh. Empty allows no refresh; the reads need no entry here."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range c.Clusters {
		if !clusterIDPattern.MatchString(id) {
			return invalid("tools.clusters", fmt.Sprintf("%q is not a cluster identifier", id))
		}
	}
	for _, s := range c.Schemas {
		db, schema, ok := strings.Cut(s, ".")
		if !ok || !identPattern.MatchString(db) || !identPattern.MatchString(schema) {
			return invalid("tools.schemas", fmt.Sprintf("%q is not database.schema", s))
		}
	}
	return nil
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindCluster          pluginsdk.TargetKind = "redshift/cluster"
	kindMaterializedView pluginsdk.TargetKind = "redshift/materializedview"
	kindTable            pluginsdk.TargetKind = "redshift/table"
	kindStatement        pluginsdk.TargetKind = "redshift/statement"
)

// Tool names.
const (
	toolPauseCluster      = "pause_cluster"
	toolResumeCluster     = "resume_cluster"
	toolRefreshMV         = "refresh_materialized_view"
	toolGetStatement      = "get_statement"
	toolListLoadErrors    = "list_load_errors"
	defaultLoadErrorLimit = 20
	maxLoadErrorLimit     = 100
)

const identChars = `[A-Za-z_][A-Za-z0-9_$]{0,126}`

var (
	clusterParam = pluginsdk.ToolParam{
		Name: "cluster_identifier", Description: "Identifier of the provisioned cluster, such as analytics-prod", Type: pluginsdk.ParamString, Required: true, MaxLength: 63, Pattern: `[a-z][a-z0-9-]{0,62}`,
	}
	databaseParam = pluginsdk.ToolParam{
		Name: "database", Description: "Database holding the object", Type: pluginsdk.ParamString, Required: true, MaxLength: 127, Pattern: identChars,
	}
	schemaParam = pluginsdk.ToolParam{
		Name: "schema", Description: "Schema holding the object", Type: pluginsdk.ParamString, Required: true, MaxLength: 127, Pattern: identChars,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes pause and resume a provisioned cluster the runner allows and refresh a materialised view in a schema it allows; none changes data, a table's definition, a user or a grant. The reads, at the end, return a Data API statement's state and a table's recent load errors and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolPauseCluster,
			Version:     1,
			Title:       "Pause a cluster",
			Description: "Pauses an available provisioned cluster on the allowed list, which stops compute billing and refuses every connection and query until it is resumed. Undone by resuming the cluster.",
			Targets:     []pluginsdk.TargetKind{kindCluster},
			Params:      []pluginsdk.ToolParam{clusterParam},
			// Reversible but costly: resume_cluster brings it back, yet everything that reads the cluster fails while it is paused.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolResumeCluster,
		},
		{
			Name:        toolResumeCluster,
			Version:     1,
			Title:       "Resume a cluster",
			Description: "Resumes a paused provisioned cluster on the allowed list, which starts compute billing again. Undone by pausing the cluster.",
			Targets:     []pluginsdk.TargetKind{kindCluster},
			Params:      []pluginsdk.ToolParam{clusterParam},
			// Reversible but costly: it spends money from the moment the cluster is back.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolPauseCluster,
		},
		{
			Name:        toolRefreshMV,
			Version:     1,
			Title:       "Refresh a materialised view",
			Description: "Refreshes a materialised view in an allowed schema from its base tables, so it holds what they hold now. The view's earlier rows cannot be put back, but they were only a copy of what the base tables held then.",
			Targets:     []pluginsdk.TargetKind{kindMaterializedView},
			Params: []pluginsdk.ToolParam{
				databaseParam, schemaParam,
				{Name: "name", Description: "Name of the materialised view", Type: pluginsdk.ParamString, Required: true, MaxLength: 127, Pattern: identChars},
			},
			// Self-healing: a materialised view is derived from its base tables, and a refresh moves it to the state its next automatic or scheduled refresh would reach anyway.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name:        toolGetStatement,
			Version:     1,
			Title:       "Read a statement's state",
			Description: "Returns a Data API statement's status, error, timings, row count and SQL text, capped at 4 KiB. The SQL and error are text people and programs wrote.",
			Targets:     []pluginsdk.TargetKind{kindStatement},
			Params: []pluginsdk.ToolParam{
				{Name: "statement_id", Description: "ID of the Data API statement, a UUID, with :n for one statement of a batch", Type: pluginsdk.ParamString, Required: true, MaxLength: 41, Pattern: `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}(:[0-9]{1,3})?`},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListLoadErrors,
			Version:     1,
			Title:       "List a table's load errors",
			Description: "Returns the most recent errors COPY recorded while loading a table, newest first: when, the load's query ID, file, line, column, error code and reason. The raw values that failed are left out. File names and reasons come from the loaded data.",
			Targets:     []pluginsdk.TargetKind{kindTable},
			Params: []pluginsdk.ToolParam{
				databaseParam, schemaParam,
				{Name: "table", Description: "Name of the table", Type: pluginsdk.ParamString, Required: true, MaxLength: 127, Pattern: identChars},
				{Name: "limit", Description: "Most errors to return. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: maxLoadErrorLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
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

// ExecuteTool runs a read, or a write against the state its plan saw.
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
	// ErrOutOfScope is returned for a cluster or schema the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as pausing a paused cluster.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for an object Redshift does not have.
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
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		switch {
		case code == "AccessDenied" || code == "AccessDeniedException" || code == "UnauthorizedOperation":
			return status.Error(codes.PermissionDenied, err.Error())
		case strings.HasSuffix(code, "NotFound") || strings.HasSuffix(code, "NotFoundFault") || code == "ResourceNotFoundException":
			return status.Error(codes.NotFound, err.Error())
		case strings.HasPrefix(code, "InvalidClusterState") || code == "ValidationException":
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

func (c *ToolsConfig) clusterAllowed(id string) bool { return slices.Contains(c.Clusters, id) }

func (c *ToolsConfig) schemaAllowed(database, schema string) bool {
	return slices.Contains(c.Schemas, database+"."+schema)
}
