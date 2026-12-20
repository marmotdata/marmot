package pagerduty

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch PagerDuty and report incidents that need someone as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerIncidentOpen = "incident_open"

	conditionTriggered = "triggered"
	conditionEscalated = "escalated"

	defaultPollSeconds = 60
	maxForMinutes      = 240
)

var incidentConditions = []string{conditionTriggered, conditionEscalated}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerIncidentOpen,
		Version: 1,
		Title:   "Incident needs attention",
		Description: "Fires once per incident when an incident on a watched service has stayed triggered, unacknowledged, for for_minutes, and once per escalation when an open incident escalates to its next level. A triggered incident that is acknowledged and later triggered again can fire again. " +
			"Escalations are read from the account's log from when the watch starts. The incident title travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindIncident},
		Conditions: incidentConditions,
		Params: []pluginsdk.ToolParam{
			{Name: "services", Description: "IDs of the services to watch, such as PWIXJZS", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 32, Pattern: idChars},
			{Name: "conditions", Description: "Conditions to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(incidentConditions), Enum: incidentConditions},
			{Name: "urgencies", Description: "Urgencies to report. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: 2, Enum: []string{"high", "low"}},
			{Name: "for_minutes", Description: "How long an incident must stay triggered before it fires. Defaults to 0, at once", Type: pluginsdk.ParamInt, Min: 0, Max: maxForMinutes},
			{Name: "poll_seconds", Description: "How often to ask PagerDuty. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something PagerDuty will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerIncidentOpen {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newIncidentWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-pagerduty/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// incidentWatch polls PagerDuty for one incident_open trigger.
type incidentWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	services   []string
	conditions []string
	urgencies  []string
	forMinutes int64
	poll       time.Duration
	// fired holds the triggered incidents already reported, until they stop being triggered.
	fired map[string]bool
	// since is where the next read of the account's log starts.
	since time.Time
}

func newIncidentWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*incidentWatch, error) {
	services, _ := params["services"].([]string)
	if len(services) == 0 {
		return nil, status.Error(codes.InvalidArgument, "services: name at least one service to watch")
	}
	req := pluginsdk.ToolRequest{Params: params}
	forMinutes, ok := req.IntParam("for_minutes")
	if !ok {
		forMinutes = 0
	}
	pollSeconds, ok := req.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &incidentWatch{
		emit:       emit,
		now:        now,
		services:   services,
		conditions: listParam(params, "conditions", incidentConditions),
		urgencies:  listParam(params, "urgencies", []string{"high", "low"}),
		forMinutes: forMinutes,
		poll:       time.Duration(pollSeconds) * time.Second,
		fired:      map[string]bool{},
		since:      now().UTC().Truncate(time.Second),
	}, nil
}

func listParam(params map[string]any, name string, all []string) []string {
	l, ok := params[name].([]string)
	if !ok || len(l) == 0 {
		return all
	}
	return l
}

func (w *incidentWatch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A key that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("PagerDuty poll failed; trying again at the next poll")
		}
	}
}

func (w *incidentWatch) pollOnce(ctx context.Context) error {
	if slices.Contains(w.conditions, conditionTriggered) {
		if err := w.pollTriggered(ctx); err != nil {
			return fmt.Errorf("listing triggered incidents: %w", err)
		}
	}
	if slices.Contains(w.conditions, conditionEscalated) {
		if err := w.pollEscalated(ctx); err != nil {
			return fmt.Errorf("reading escalations: %w", err)
		}
	}
	return nil
}

func (w *incidentWatch) pollTriggered(ctx context.Context) error {
	q := url.Values{"service_ids[]": w.services, "statuses[]": {"triggered"}, "urgencies[]": w.urgencies}
	incidents, err := listAll[incident](ctx, w.c, "/incidents", "incidents", q)
	if err != nil {
		return err
	}
	now := w.now()
	still := map[string]bool{}
	for i := range incidents {
		inc := &incidents[i]
		still[inc.ID] = true
		if w.fired[inc.ID] {
			continue
		}
		since, err := time.Parse(time.RFC3339, inc.LastStatusChangeAt)
		if err != nil {
			since, err = time.Parse(time.RFC3339, inc.CreatedAt)
		}
		if err != nil || now.Sub(since) < time.Duration(w.forMinutes)*time.Minute {
			continue
		}
		ev := incidentEvent(inc, conditionTriggered, now)
		ev.Fingerprint = pluginsdk.TriggerFingerprint(triggerIncidentOpen, conditionTriggered, inc.ID, inc.LastStatusChangeAt)
		ev.Facts["triggered_minutes"] = int64(now.Sub(since) / time.Minute)
		if err := w.emit(ev); err != nil {
			return err
		}
		w.fired[inc.ID] = true
	}
	// An incident that is no longer triggered can fire again if it is triggered again.
	for id := range w.fired {
		if !still[id] {
			delete(w.fired, id)
		}
	}
	return nil
}

type logEntry struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	CreatedAt string   `json:"created_at"`
	Service   *ref     `json:"service"`
	Incident  incident `json:"incident"`
}

func (w *incidentWatch) pollEscalated(ctx context.Context) error {
	until := w.now().UTC().Truncate(time.Second)
	q := url.Values{
		"since":       {w.since.Format(time.RFC3339)},
		"until":       {until.Format(time.RFC3339)},
		"is_overview": {"true"},
		"include[]":   {"incidents"},
	}
	entries, err := listAll[logEntry](ctx, w.c, "/log_entries", "log_entries", q)
	if err != nil {
		return err
	}
	slices.SortStableFunc(entries, func(a, b logEntry) int { return compareTimes(a.CreatedAt, b.CreatedAt) })
	for i := range entries {
		l := &entries[i]
		if l.Type != "escalate_log_entry" {
			continue
		}
		serviceID := l.Incident.Service.ID
		if serviceID == "" && l.Service != nil {
			serviceID = l.Service.ID
		}
		if !slices.Contains(w.services, serviceID) || l.Incident.Status == "resolved" {
			continue
		}
		if l.Incident.Urgency != "" && !slices.Contains(w.urgencies, l.Incident.Urgency) {
			continue
		}
		l.Incident.Service.ID = serviceID
		at, err := time.Parse(time.RFC3339, l.CreatedAt)
		if err != nil {
			at = until
		}
		ev := incidentEvent(&l.Incident, conditionEscalated, at)
		ev.Fingerprint = pluginsdk.TriggerFingerprint(triggerIncidentOpen, conditionEscalated, l.Incident.ID, l.ID)
		if err := w.emit(ev); err != nil {
			return err
		}
	}
	w.since = until
	return nil
}

func incidentEvent(inc *incident, condition string, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":  condition,
		"service_id": inc.Service.ID,
		"status":     inc.Status,
	}
	if inc.IncidentNumber > 0 {
		facts["incident_number"] = int64(inc.IncidentNumber)
	}
	if inc.Urgency != "" {
		facts["urgency"] = inc.Urgency
	}
	if inc.Priority != nil && inc.Priority.Summary != "" {
		facts["priority"] = capText(oneLine(inc.Priority.Summary), pluginsdk.MaxTriggerFactLength)
	}
	if inc.EscalationPolicy != nil && inc.EscalationPolicy.ID != "" {
		facts["escalation_policy_id"] = inc.EscalationPolicy.ID
	}
	return pluginsdk.TriggerEvent{
		Trigger:    triggerIncidentOpen,
		Target:     pluginsdk.TriggerTarget{Kind: kindIncident, Namespace: inc.Service.ID, Name: inc.ID},
		Facts:      facts,
		ObservedAt: at,
		Detail:     oneLine(inc.Title),
	}
}
