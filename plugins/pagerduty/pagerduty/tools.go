package pagerduty

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the API key itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Services  []string `json:"services,omitempty" label:"Services tools may change" description:"IDs of the services whose incidents and maintenance windows tools may change, such as PWIXJZS. Empty allows no changes; reading incidents needs no entry here, except those of a private team's service."`
	FromEmail string   `json:"from_email,omitempty" label:"Acting user's email" description:"Email address of the PagerDuty user that changes are made as. PagerDuty requires one for every change made with an account API key."`
}

var emailPattern = regexp.MustCompile(`^[A-Za-z0-9._%+'-]{1,64}@[A-Za-z0-9.-]{1,180}\.[A-Za-z]{2,24}$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range c.Services {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("tools.services: %q is not a PagerDuty service ID", id)
		}
	}
	if c.FromEmail != "" && !emailPattern.MatchString(c.FromEmail) {
		return fmt.Errorf("tools.from_email: %q is not an email address", c.FromEmail)
	}
	return nil
}

func (c *ToolsConfig) writable(serviceID string) bool {
	return slices.Contains(c.Services, serviceID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindIncident    pluginsdk.TargetKind = "pagerduty/incident"
	kindNote        pluginsdk.TargetKind = "pagerduty/note"
	kindService     pluginsdk.TargetKind = "pagerduty/service"
	kindMaintenance pluginsdk.TargetKind = "pagerduty/maintenancewindow"
)

// Tool names.
const (
	toolListOpenIncidents = "list_open_incidents"
	toolGetIncident       = "get_incident"
	toolAcknowledge       = "acknowledge_incident"
	toolResolve           = "resolve_incident"
	toolAddNote           = "add_incident_note"
	toolDeleteNote        = "delete_incident_note"
	toolCreateIncident    = "create_incident"
	toolStartMaintenance  = "start_maintenance_window"
	toolEndMaintenance    = "end_maintenance_window"
)

const (
	idChars = `[A-Z0-9]{2,32}`
	// maxNoteLength bounds a note a tool writes, well inside PagerDuty's own limit with the footer added.
	maxNoteLength = 4096
	// maxMaintenanceMinutes bounds one maintenance window: long enough for a planned change, short enough that a forgotten one does not hide a service's incidents for a day.
	maxMaintenanceMinutes = 240
	minMaintenanceMinutes = 5
)

var (
	serviceIDParam = pluginsdk.ToolParam{
		Name: "service_id", Description: "PagerDuty service ID, such as PWIXJZS", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: idChars,
	}
	incidentIDParam = pluginsdk.ToolParam{
		Name: "incident_id", Description: "PagerDuty incident ID, such as Q2KEPM0ZQ3RV9E", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: idChars,
	}
	noteContentParam = pluginsdk.ToolParam{
		Name: "content", Description: "Text of the note: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNoteLength, Multiline: true,
	}
	maintenanceDescriptionParam = pluginsdk.ToolParam{
		Name: "description", Description: "Why the service is in maintenance, shown in PagerDuty", Type: pluginsdk.ParamString, Required: true, MaxLength: 512,
	}
	minutesParam = pluginsdk.ToolParam{
		Name: "minutes", Description: "How long the window lasts from when it starts", Type: pluginsdk.ParamInt, Required: true, Min: minMaintenanceMinutes, Max: maxMaintenanceMinutes,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes acknowledge and resolve incidents, add and delete the plugin's own notes, open an incident under a deduplication key and start and end maintenance windows, each only on a service the runner allows. None changes a service, a schedule, an escalation policy or a user. The reads, at the end, return incidents and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAcknowledge,
			Version:     1,
			Title:       "Acknowledge an incident",
			Description: "Acknowledges a triggered incident on an allowed service, which stops it escalating and paging. PagerDuty has no way to take an acknowledgement back; the service's acknowledgement timeout, when set, triggers it again.",
			Targets:     []pluginsdk.TargetKind{kindIncident},
			Params:      []pluginsdk.ToolParam{incidentIDParam},
			// Irreversible, so at least costly: once acknowledged nobody else is paged, so a wrong acknowledgement can leave an outage unattended.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolResolve,
			Version:       1,
			Title:         "Resolve an incident",
			Description:   "Resolves a triggered or acknowledged incident on an allowed service. A resolved incident cannot be reopened; a new event opens a new incident.",
			Targets:       []pluginsdk.TargetKind{kindIncident},
			Params:        []pluginsdk.ToolParam{incidentIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolAddNote,
			Version:     1,
			Title:       "Add a note to an incident",
			Description: "Adds a note to an incident on an allowed service, with a line naming the task run. Undone by deleting the note, though anyone who read it has read it.",
			Targets:     []pluginsdk.TargetKind{kindIncident},
			Params:      []pluginsdk.ToolParam{incidentIDParam, noteContentParam},
			// Reversible: delete_incident_note removes the note and what it says, which is the change.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteNote,
		},
		{
			// Here as add_incident_note's inverse. It deletes nothing but a note the plugin added.
			Name:        toolDeleteNote,
			Version:     1,
			Title:       "Delete an incident note",
			Description: "Deletes a note the plugin added to an incident on an allowed service, recognised by the line it adds to each. Undone by adding the same text again, as a new note.",
			Targets:     []pluginsdk.TargetKind{kindNote},
			Params: []pluginsdk.ToolParam{
				incidentIDParam,
				{Name: "note_id", Description: "ID of the note", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: idChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddNote,
		},
		{
			Name:        toolCreateIncident,
			Version:     1,
			Title:       "Open an incident",
			Description: "Opens an incident on an allowed service, which pages its escalation policy. The incident key names the problem: while an incident with that key is open on the service, the request returns it and nothing changes, so one problem never pages twice.",
			Targets:     []pluginsdk.TargetKind{kindIncident},
			Params: []pluginsdk.ToolParam{
				serviceIDParam,
				{Name: "title", Description: "Short statement of the problem, shown in every page", Type: pluginsdk.ParamString, Required: true, MaxLength: 255},
				{Name: "incident_key", Description: "Stable name for the problem, such as orders-daily-late. Every request for one problem uses the same key", Type: pluginsdk.ParamString, Required: true, MaxLength: 128, Pattern: `[A-Za-z0-9][A-Za-z0-9._:-]{7,127}`},
				{Name: "urgency", Description: "Urgency of the incident. Defaults to the service's own rule", Type: pluginsdk.ParamEnum, Enum: []string{"high", "low"}},
				{Name: "details", Description: "What was found and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, MaxLength: maxNoteLength, Multiline: true},
			},
			// Irreversible: resolving the incident later does not unsend the pages it caused.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolStartMaintenance,
			Version:     1,
			Title:       "Start a maintenance window",
			Description: "Puts an allowed service into maintenance from now for up to 240 minutes, during which its events open no incidents and page nobody. Undone by ending the window.",
			Targets:     []pluginsdk.TargetKind{kindService},
			Params:      []pluginsdk.ToolParam{serviceIDParam, minutesParam, maintenanceDescriptionParam},
			// Bounded: the window ends by itself within four hours and end_maintenance_window ends it at once.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolEndMaintenance,
		},
		{
			Name:          toolEndMaintenance,
			Version:       1,
			Title:         "End a maintenance window",
			Description:   "Ends an ongoing maintenance window that covers one allowed service, so its events open incidents again. Undone by starting a window for the time that was left.",
			Targets:       []pluginsdk.TargetKind{kindMaintenance},
			Params:        []pluginsdk.ToolParam{{Name: "window_id", Description: "ID of the maintenance window", Type: pluginsdk.ParamString, Required: true, MaxLength: 32, Pattern: idChars}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolStartMaintenance,
		},
		{
			Name:        toolListOpenIncidents,
			Version:     1,
			Title:       "List open incidents",
			Description: "Returns the triggered and acknowledged incidents of a service, newest first: number, title, status, urgency, priority, assignees and when each was opened. Titles are text people and monitoring tools wrote.",
			Targets:     []pluginsdk.TargetKind{kindService},
			Params: []pluginsdk.ToolParam{
				serviceIDParam,
				{Name: "limit", Description: "Most incidents to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: 100},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolGetIncident,
			Version:       1,
			Title:         "Read an incident",
			Description:   "Returns one incident with its timeline (triggers, escalations, acknowledgements, notes and resolution, oldest first, up to 100 entries) and its most recent notes. Titles, timeline summaries and notes are text people and monitoring tools wrote.",
			Targets:       []pluginsdk.TargetKind{kindIncident},
			Params:        []pluginsdk.ToolParam{incidentIDParam},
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
	// ErrOutOfScope is returned for a service the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotFound is returned for what PagerDuty does not return and, in the same words, for what only a private team may see.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in PagerDuty, the connection may lack a permission: it needs a key that may read incidents, services and teams. Marmot also leaves out what only some people may see")
	// ErrNotOurs is returned for a note the plugin did not add.
	ErrNotOurs = errors.New("not added by this plugin")
	// ErrState refuses a change the target's state does not allow, such as acknowledging a resolved incident.
	ErrState = errors.New("not in a state that allows this")
	// ErrNoActor refuses a write when no acting user is configured.
	ErrNoActor = errors.New("no acting user: set the acting user's email in the tools settings, as PagerDuty requires for every change")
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
	case errors.Is(err, ErrStale), errors.Is(err, ErrState), errors.Is(err, ErrNoActor):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	if errors.Is(err, ErrNotFound) {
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
