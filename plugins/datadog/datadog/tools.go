package datadog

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

// ToolsConfig bounds what the plugin's tools may change, on top of what the credentials themselves may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Services []string `json:"services,omitempty" label:"Services tools may change" description:"Names of the services, as in their service tag, whose monitors tools may mute, that downtimes may cover and that events may be posted for. Empty allows no changes; reads need no entry here."`
}

// serviceChars is the shape of a service name the tools accept: a Datadog tag value without characters that mean something in a search query.
const serviceChars = `[a-z0-9][a-z0-9_.-]{0,99}`

var servicePattern = regexp.MustCompile(`^` + serviceChars + `$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, s := range c.Services {
		if !servicePattern.MatchString(s) {
			return fmt.Errorf("tools.services: %q is not a Datadog service name in lower case", s)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(service string) bool {
	return slices.Contains(c.Services, service)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindMonitor  pluginsdk.TargetKind = "datadog/monitor"
	kindDowntime pluginsdk.TargetKind = "datadog/downtime"
	kindService  pluginsdk.TargetKind = "datadog/service"
	kindSLO      pluginsdk.TargetKind = "datadog/slo"
)

// Tool names.
const (
	toolGetMonitor        = "get_monitor"
	toolListServiceEvents = "list_service_events"
	toolGetSLOStatus      = "get_slo_status"
	toolMuteMonitor       = "mute_monitor"
	toolUnmuteMonitor     = "unmute_monitor"
	toolScheduleDowntime  = "schedule_service_downtime"
	toolCancelDowntime    = "cancel_service_downtime"
	toolPostServiceEvent  = "post_service_event"
)

const (
	// maxMuteMinutes bounds one mute or downtime: long enough for a planned change or a night, short enough that a forgotten one does not silence a service for days.
	maxMuteMinutes = 720
	minMuteMinutes = 5
	// maxEventText is inside Datadog's 4,000 character limit with the footer added.
	maxEventText  = 3500
	maxEventTitle = 100
	maxReason     = 500
	// maxSafeInt is the largest whole number JSON carries exactly, the bound for a monitor ID.
	maxSafeInt = 1<<53 - 1
)

var (
	serviceParam = pluginsdk.ToolParam{
		Name: "service", Description: "Service name, as in its service tag, such as checkout-api", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: serviceChars,
	}
	monitorIDParam = pluginsdk.ToolParam{
		Name: "monitor_id", Description: "Datadog monitor ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxSafeInt,
	}
	downtimeIDParam = pluginsdk.ToolParam{
		Name: "downtime_id", Description: "ID of the downtime, a UUID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9-]{1,64}`,
	}
	minutesParam = pluginsdk.ToolParam{
		Name: "minutes", Description: "How long it lasts from when it starts", Type: pluginsdk.ParamInt, Required: true, Min: minMuteMinutes, Max: maxMuteMinutes,
	}
	// reasonParam refuses @, with which a downtime message would notify people.
	reasonParam = pluginsdk.ToolParam{
		Name: "reason", Description: "Why, shown on the downtime in Datadog. It may not contain @, which would notify people", Type: pluginsdk.ParamString, Required: true, MaxLength: maxReason, Pattern: `[^@\n]+`,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes mute and unmute monitors, schedule and cancel downtimes over a service's monitors, and post events for a service, each only for a service the runner allows. Muting and downtimes are Datadog downtimes the plugin creates with an end time and cancels only when it created them. None changes a monitor's definition, an SLO or a dashboard. The reads, at the end, change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolMuteMonitor,
			Version:     1,
			Title:       "Mute a monitor",
			Description: "Mutes a monitor of an allowed service for 5 to 720 minutes from now with a downtime, so it notifies nobody while it lasts. Undone by unmuting it.",
			Targets:     []pluginsdk.TargetKind{kindMonitor},
			Params:      []pluginsdk.ToolParam{monitorIDParam, minutesParam, reasonParam},
			// Bounded: the downtime ends by itself within twelve hours and unmute_monitor ends it at once.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnmuteMonitor,
		},
		{
			Name:          toolUnmuteMonitor,
			Version:       1,
			Title:         "Unmute a monitor",
			Description:   "Cancels a downtime this plugin set on one monitor of an allowed service, so the monitor notifies again. Undone by muting it for the time that was left.",
			Targets:       []pluginsdk.TargetKind{kindDowntime},
			Params:        []pluginsdk.ToolParam{downtimeIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolMuteMonitor,
		},
		{
			Name:          toolScheduleDowntime,
			Version:       1,
			Title:         "Schedule a service downtime",
			Description:   "Starts a downtime now for 5 to 720 minutes over every monitor tagged with an allowed service, so none of them notifies while it lasts. Undone by cancelling it.",
			Targets:       []pluginsdk.TargetKind{kindService},
			Params:        []pluginsdk.ToolParam{serviceParam, minutesParam, reasonParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCancelDowntime,
		},
		{
			Name:          toolCancelDowntime,
			Version:       1,
			Title:         "Cancel a service downtime",
			Description:   "Cancels a downtime this plugin scheduled over an allowed service's monitors, so they notify again. Undone by scheduling one for the time that was left.",
			Targets:       []pluginsdk.TargetKind{kindDowntime},
			Params:        []pluginsdk.ToolParam{downtimeIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolScheduleDowntime,
		},
		{
			Name:        toolPostServiceEvent,
			Version:     1,
			Title:       "Post an event for a service",
			Description: "Posts an event tagged with an allowed service to the event stream, with a line naming the task run, such as a note on a deployment or a finding. Datadog cannot delete an event, and monitors on events may act on it.",
			Targets:     []pluginsdk.TargetKind{kindService},
			Params: []pluginsdk.ToolParam{
				serviceParam,
				{Name: "title", Description: "Title of the event, without @", Type: pluginsdk.ParamString, Required: true, MaxLength: maxEventTitle, Pattern: `[^@\n]+`},
				{Name: "text", Description: "Body of the event in Markdown, without @, which would notify people. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxEventText, Pattern: `[^@]+`, Multiline: true},
				{Name: "alert_type", Description: "How the event shows. Defaults to info", Type: pluginsdk.ParamEnum, Enum: []string{"info", "success", "warning", "error"}},
			},
			// Irreversible, so at least costly: Datadog has no way to delete an event, and event monitors may page on it.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolGetMonitor,
			Version:       1,
			Title:         "Read a monitor",
			Description:   "Returns a monitor's definition and its current state, with the state of up to 100 of its groups, alerting ones first. Names, queries and messages are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindMonitor},
			Params:        []pluginsdk.ToolParam{monitorIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListServiceEvents,
			Version:     1,
			Title:       "List a service's recent events",
			Description: "Returns the events tagged with a service over the last hours, newest first: when, title, status, source and the start of the message. Event text is written by people and other tools.",
			Targets:     []pluginsdk.TargetKind{kindService},
			Params: []pluginsdk.ToolParam{
				serviceParam,
				{Name: "hours", Description: "How far back to look. Defaults to 24", Type: pluginsdk.ParamInt, Min: 1, Max: 168},
				{Name: "limit", Description: "Most events to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: 100},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolGetSLOStatus,
			Version:     1,
			Title:       "Read an SLO's status",
			Description: "Returns an SLO's targets with its current service level and remaining error budget over its first time window. The name and description are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindSLO},
			Params: []pluginsdk.ToolParam{
				{Name: "slo_id", Description: "Datadog SLO ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9]{1,64}`},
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
	// ErrOutOfScope is returned for a service the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a downtime the plugin did not create.
	ErrNotOurs = errors.New("not created by this plugin")
	// ErrState refuses a change the target's state does not allow, such as cancelling an ended downtime.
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
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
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
