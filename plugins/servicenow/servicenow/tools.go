package servicenow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the ServiceNow user itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	CIs              []string `json:"cis,omitempty" label:"CIs tools may change" description:"sys_ids of the CIs and services whose incidents tools may change or open. Empty allows no changes; reads need no entry here."`
	AssignmentGroups []string `json:"assignment_groups,omitempty" label:"Assignment groups tools may assign to" description:"sys_ids of the assignment groups tools may give an incident to."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range c.CIs {
		if !sysIDPattern.MatchString(id) {
			return fmt.Errorf("tools.cis: %q is not a sys_id", id)
		}
	}
	for _, id := range c.AssignmentGroups {
		if !sysIDPattern.MatchString(id) {
			return fmt.Errorf("tools.assignment_groups: %q is not a sys_id", id)
		}
	}
	return nil
}

func (c *ToolsConfig) writableCI(ids ...string) bool {
	for _, id := range ids {
		if id != "" && slices.Contains(c.CIs, id) {
			return true
		}
	}
	return false
}

func (c *ToolsConfig) allowedGroup(id string) bool {
	return slices.Contains(c.AssignmentGroups, id)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindIncident pluginsdk.TargetKind = "servicenow/incident"
	kindCI       pluginsdk.TargetKind = "servicenow/ci"
)

// Tool names.
const (
	toolListOpenIncidents = "list_open_incidents"
	toolGetIncident       = "get_incident"
	toolListChanges       = "list_change_requests"
	toolAddWorkNote       = "add_work_note"
	toolCreateIncident    = "create_incident"
	toolAssignIncident    = "assign_incident"
	toolResolveIncident   = "resolve_incident"
)

const (
	sysIDChars = `[0-9a-f]{32}`
	// noGroup is the assignment_group value that leaves an incident with no group, which only an undo needs.
	noGroup = "none"
	// maxNoteLength bounds text a tool writes, well inside ServiceNow's own field limits with the footer added.
	maxNoteLength = 4000
)

// closeCodes are the resolution codes of a base instance's incident close_code choice list.
var closeCodes = []string{
	"Duplicate", "Known error", "No resolution provided", "Resolved by caller", "Resolved by change",
	"Resolved by problem", "Resolved by request", "Solution provided", "Workaround provided", "User error",
}

var (
	ciParam = pluginsdk.ToolParam{
		Name: "ci_sys_id", Description: "sys_id of the CI or service, as the catalog shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: sysIDChars,
	}
	incidentParam = pluginsdk.ToolParam{
		Name: "incident_number", Description: "Incident number, such as INC0010023", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: `[A-Z]{2,8}[0-9]{4,12}`,
	}
	limitParam = pluginsdk.ToolParam{
		Name: "limit", Description: "Most records to return. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: 50,
	}
	levelEnum = []string{"1", "2", "3"}
)

// ToolSpecs is the plugin's tool manifest. The writes add a work note to an incident, open an incident under a correlation ID, give an incident to an assignment group and resolve an incident, each only on a CI the runner allows. None changes a CI, a change request, a user or a group. The reads, at the end, return incidents and change requests and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddWorkNote,
			Version:     1,
			Title:       "Add a work note to an incident",
			Description: "Adds a work note, visible to the people working the incident and not to its caller, to an incident on an allowed CI, with a line naming the task run. ServiceNow keeps work notes in the incident's journal and offers no way to remove one.",
			Targets:     []pluginsdk.TargetKind{kindIncident},
			Params: []pluginsdk.ToolParam{incidentParam, {
				Name: "note", Description: "Text of the work note: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNoteLength, Multiline: true,
			}},
			// Irreversible, which the SDK ranks costly at least: a journal entry stays, though it changes nothing but the record of the incident.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolCreateIncident,
			Version:     1,
			Title:       "Open an incident",
			Description: "Opens an incident on an allowed CI or service. The correlation ID names the problem: while an active incident carries it, the request returns that incident and nothing changes, so one problem never opens two incidents.",
			Targets:     []pluginsdk.TargetKind{kindIncident},
			Params: []pluginsdk.ToolParam{
				ciParam,
				{Name: "short_description", Description: "Short statement of the problem", Type: pluginsdk.ParamString, Required: true, MaxLength: 160},
				{Name: "correlation_id", Description: "Stable name for the problem, such as orders-daily-late. Every request for one problem uses the same ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: `[A-Za-z0-9][A-Za-z0-9._:-]{7,99}`},
				{Name: "impact", Description: "Impact: 1 high, 2 medium, 3 low", Type: pluginsdk.ParamEnum, Required: true, Enum: levelEnum},
				{Name: "urgency", Description: "Urgency: 1 high, 2 medium, 3 low. ServiceNow works out the priority from impact and urgency", Type: pluginsdk.ParamEnum, Required: true, Enum: levelEnum},
				{Name: "assignment_group", Description: "sys_id of an allowed assignment group to give the incident to", Type: pluginsdk.ParamString, MaxLength: 32, Pattern: sysIDChars},
				{Name: "description", Description: "What was found and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, MaxLength: maxNoteLength, Multiline: true},
			},
			// Irreversible: an incident is a record people are notified of and act on, and resolving it later does not take that back.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolAssignIncident,
			Version:       1,
			Title:         "Assign an incident to a group",
			Description:   "Gives an open incident on an allowed CI to an allowed assignment group. Undone by giving it back to the group it had, which the result names.",
			Targets:       []pluginsdk.TargetKind{kindIncident},
			Params:        []pluginsdk.ToolParam{incidentParam, {Name: "assignment_group", Description: "sys_id of the assignment group, or none to leave the incident with no group", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: sysIDChars + "|" + noGroup}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssignIncident,
		},
		{
			Name:        toolResolveIncident,
			Version:     1,
			Title:       "Resolve an incident",
			Description: "Resolves an open incident on an allowed CI with a resolution code and notes, which tells its caller it is fixed.",
			Targets:     []pluginsdk.TargetKind{kindIncident},
			Params: []pluginsdk.ToolParam{
				incidentParam,
				{Name: "close_code", Description: "Resolution code", Type: pluginsdk.ParamEnum, Required: true, Enum: closeCodes},
				{Name: "close_notes", Description: "Resolution notes: what fixed it. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNoteLength, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolListOpenIncidents,
			Version:       1,
			Title:         "List open incidents",
			Description:   "Returns the active incidents whose CI or service is the given one, newest first: number, short description, state, priority, assignment group, assignee and caller by name, and when each was opened. Short descriptions are text people and monitoring tools wrote.",
			Targets:       []pluginsdk.TargetKind{kindCI},
			Params:        []pluginsdk.ToolParam{ciParam, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetIncident,
			Version:       1,
			Title:         "Read an incident",
			Description:   "Returns one incident with its description, resolution and its 20 most recent work notes. Descriptions and notes are text people and monitoring tools wrote.",
			Targets:       []pluginsdk.TargetKind{kindIncident},
			Params:        []pluginsdk.ToolParam{incidentParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListChanges,
			Version:     1,
			Title:       "List change requests for a CI",
			Description: "Returns the change requests whose CI is the given one or that list it as an affected CI, most recently updated first: number, short description, type, state, risk, planned window and assignment group. Short descriptions are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindCI},
			Params: []pluginsdk.ToolParam{ciParam, limitParam, {
				Name: "include_closed", Description: "Also return closed and cancelled change requests", Type: pluginsdk.ParamBool,
			}},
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
	// ErrOutOfScope is returned for a CI or group the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as resolving a closed incident.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for an incident or CI ServiceNow does not return.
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
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusBadRequest, http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
