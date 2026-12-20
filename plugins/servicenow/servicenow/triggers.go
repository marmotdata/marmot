package servicenow

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch ServiceNow and report high-priority incidents as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerIncidentOpened = "incident_opened"

	defaultPollSeconds = 60
	// maxSeen bounds the incidents remembered between polls; the oldest are forgotten first.
	maxSeen = 5000
)

var priorities = []string{"1", "2", "3", "4", "5"}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerIncidentOpened,
		Version: 1,
		Title:   "High-priority incident on a watched CI",
		Description: "Fires once per incident, and again if its priority rises to a level it had not reached, when an active incident whose CI or service is watched has one of the priorities named. " +
			"It reads incidents updated since the previous poll, so incidents already at that priority when the watch starts do not fire. The short description travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindIncident},
		Conditions: []string{"priority"},
		Params: []pluginsdk.ToolParam{
			{Name: "cis", Description: "sys_ids of the CIs and services to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 32, Pattern: sysIDChars},
			{Name: "priorities", Description: "Priorities to report, 1 critical to 5 planning. Defaults to 1 and 2", Type: pluginsdk.ParamEnumList, MaxItems: len(priorities), Enum: priorities},
			{Name: "poll_seconds", Description: "How often to ask ServiceNow. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something ServiceNow will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerIncidentOpened {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, base, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newIncidentWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, base, "marmot-plugin-servicenow/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// incidentWatch polls ServiceNow for one incident_opened trigger.
type incidentWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	cis        []string
	priorities []string
	poll       time.Duration
	// fired holds, per incident sys_id, the most urgent priority already reported or seen at the start; order lists them oldest first, for forgetting.
	fired map[string]int
	order []string
	// primed is set after the first poll, which only records what is already open.
	primed bool
}

func newIncidentWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*incidentWatch, error) {
	cis, _ := params["cis"].([]string)
	if len(cis) == 0 {
		return nil, status.Error(codes.InvalidArgument, "cis: name at least one CI or service to watch")
	}
	for _, id := range cis {
		if !sysIDPattern.MatchString(id) {
			return nil, status.Errorf(codes.InvalidArgument, "cis: %q is not a sys_id", id)
		}
	}
	prios, _ := params["priorities"].([]string)
	if len(prios) == 0 {
		prios = []string{"1", "2"}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &incidentWatch{
		emit: emit, now: now, cis: cis, priorities: prios,
		poll:  time.Duration(pollSeconds) * time.Second,
		fired: map[string]int{},
	}, nil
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
			// A credential that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("ServiceNow poll failed; trying again at the next poll")
		}
	}
}

// query asks for the active incidents on the watched CIs at a watched priority updated within the last few polls. A relative window is used because it does not depend on the user's time zone, unlike a date in an encoded query; incidents seen twice are told apart by sys_id.
func (w *incidentWatch) query() string {
	minutes := int(2*w.poll/time.Minute) + 2
	ids := strings.Join(w.cis, ",")
	return "active=true^priorityIN" + strings.Join(w.priorities, ",") +
		"^sys_updated_onRELATIVEGE@minute@ago@" + strconv.Itoa(minutes) +
		"^cmdb_ciIN" + ids + "^ORbusiness_serviceIN" + ids + "^ORDERBYsys_updated_on"
}

func (w *incidentWatch) pollOnce(ctx context.Context) error {
	var rows []row
	err := w.c.list(ctx, "incident", tableQuery(w.query(), incidentFields), func(r row) error {
		rows = append(rows, r)
		return nil
	})
	if err != nil {
		return fmt.Errorf("listing incidents: %w", err)
	}
	now := w.now()
	for _, r := range rows {
		id := r.s("sys_id")
		prio, err := strconv.Atoi(r.s("priority"))
		if !sysIDPattern.MatchString(id) || err != nil || !slices.Contains(w.priorities, r.s("priority")) {
			continue
		}
		last, seen := w.fired[id]
		if seen && last <= prio {
			continue
		}
		w.remember(id, prio)
		if !w.primed {
			continue
		}
		if err := w.emit(incidentEvent(r, now)); err != nil {
			return err
		}
	}
	w.primed = true
	return nil
}

func (w *incidentWatch) remember(id string, prio int) {
	if _, ok := w.fired[id]; !ok {
		w.order = append(w.order, id)
	}
	w.fired[id] = prio
	for len(w.order) > maxSeen {
		delete(w.fired, w.order[0])
		w.order = w.order[1:]
	}
}

func incidentEvent(r row, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":       "priority",
		"incident_number": r.s("number"),
		"priority":        r.s("priority"),
		"state":           firstNonEmpty(incidentStates[r.s("state")], r.s("state")),
	}
	for key, field := range map[string]string{"ci_sys_id": "cmdb_ci", "service_sys_id": "business_service", "assignment_group_sys_id": "assignment_group"} {
		if v := r.s(field); v != "" {
			facts[key] = v
		}
	}
	for key, field := range map[string]string{"ci": "cmdb_ci.name", "service": "business_service.name", "assignment_group": "assignment_group.name"} {
		if v := r.s(field); v != "" {
			facts[key] = capText(v, pluginsdk.MaxTriggerFactLength)
		}
	}
	namespace := firstNonEmpty(r.s("cmdb_ci"), r.s("business_service"))
	return pluginsdk.TriggerEvent{
		Trigger:     triggerIncidentOpened,
		Target:      pluginsdk.TriggerTarget{Kind: kindIncident, Namespace: namespace, Name: r.s("number")},
		Facts:       facts,
		ObservedAt:  at,
		Detail:      r.s("short_description"),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerIncidentOpened, "priority", r.s("sys_id"), r.s("priority")),
	}
}
