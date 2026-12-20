package asana

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Asana and report what needs someone as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerProjectActivity = "project_activity"

	conditionTagged   = "task_tagged"
	conditionAssigned = "task_assigned"
	conditionAtRisk   = "status_at_risk"
	conditionOffTrack = "status_off_track"

	defaultPollSeconds = 60
	// maxEventPages bounds how many pages of 100 events one poll reads for one project; the rest are read on the next poll.
	maxEventPages = 10
	eventFields   = "action,created_at,resource,resource.name,parent,parent.name,change,change.field,change.action,change.new_value,change.new_value.name,change.added_value,change.added_value.name"
)

var projectConditions = []string{conditionTagged, conditionAssigned, conditionAtRisk, conditionOffTrack}

// statusCondition maps a project status type to the condition it raises.
var statusCondition = map[string]string{"at_risk": conditionAtRisk, "off_track": conditionOffTrack}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerProjectActivity,
		Version: 1,
		Title:   "Project needs attention",
		Description: "Fires when a task in a watched project is tagged or assigned, read from Asana's events with a sync token per project from when the watch starts, and when a watched project's latest status update turns at risk or off track from any other status. " +
			"A status fires once per change of status, not again while it stays the same. The task name travels only as untrusted detail; the assignee travels by display name.",
		Targets:    []pluginsdk.TargetKind{kindTask, kindProject},
		Conditions: projectConditions,
		Params: []pluginsdk.ToolParam{
			{Name: "projects", Description: "IDs of the projects to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 32, Pattern: gidChars},
			{Name: "conditions", Description: "Conditions to report. Defaults to all four", Type: pluginsdk.ParamEnumList, MaxItems: len(projectConditions), Enum: projectConditions},
			{Name: "tags", Description: "Names of the tags whose adding is reported. Defaults to every tag", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
			{Name: "poll_seconds", Description: "How often to ask Asana. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Asana will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerProjectActivity {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newProjectWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-asana/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// watched is what a watch remembers about one project between polls.
type watched struct {
	sync string
	// statusGID and statusType are the project's latest status update when last read; known is false until the first read, which only sets the baseline.
	statusGID  string
	statusType string
	known      bool
}

// projectWatch polls Asana for one project_activity trigger.
type projectWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	projects   []string
	conditions []string
	tags       []string
	poll       time.Duration
	state      map[string]*watched
}

func newProjectWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*projectWatch, error) {
	projects, _ := params["projects"].([]string)
	if len(projects) == 0 {
		return nil, status.Error(codes.InvalidArgument, "projects: name at least one project to watch")
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	w := &projectWatch{
		emit:       emit,
		now:        now,
		projects:   projects,
		conditions: listParam(params, "conditions", projectConditions),
		poll:       time.Duration(pollSeconds) * time.Second,
		state:      map[string]*watched{},
	}
	if tags, ok := params["tags"].([]string); ok {
		for _, t := range tags {
			w.tags = append(w.tags, strings.ToLower(oneLine(t)))
		}
	}
	for _, p := range projects {
		w.state[p] = &watched{}
	}
	return w, nil
}

func listParam(params map[string]any, name string, all []string) []string {
	l, ok := params[name].([]string)
	if !ok || len(l) == 0 {
		return all
	}
	return l
}

func (w *projectWatch) run(ctx context.Context) error {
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
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Asana poll failed; trying again at the next poll")
		}
	}
}

func (w *projectWatch) wants(condition string) bool {
	return slices.Contains(w.conditions, condition)
}

func (w *projectWatch) pollOnce(ctx context.Context) error {
	for _, p := range w.projects {
		st := w.state[p]
		if w.wants(conditionTagged) || w.wants(conditionAssigned) {
			if err := w.pollEvents(ctx, p, st); err != nil {
				return fmt.Errorf("reading the events of project %s: %w", p, err)
			}
		}
		if w.wants(conditionAtRisk) || w.wants(conditionOffTrack) {
			if err := w.pollStatus(ctx, p, st); err != nil {
				return fmt.Errorf("reading the status of project %s: %w", p, err)
			}
		}
	}
	return nil
}

type event struct {
	Action    string `json:"action"`
	CreatedAt string `json:"created_at"`
	Resource  *named `json:"resource"`
	Parent    *named `json:"parent"`
	Change    *struct {
		Field      string `json:"field"`
		Action     string `json:"action"`
		NewValue   *named `json:"new_value"`
		AddedValue *named `json:"added_value"`
	} `json:"change"`
}

// pollEvents reads the project's events since its sync token. The first read has no token: Asana answers 412 with one, so the watch starts from now and fires nothing for the past. An expired token is answered the same way, and the events in between are skipped.
func (w *projectWatch) pollEvents(ctx context.Context, projectID string, st *watched) error {
	for page := 0; page < maxEventPages; page++ {
		q := url.Values{"resource": {projectID}, "opt_fields": {eventFields}}
		if st.sync != "" {
			q.Set("sync", st.sync)
		}
		code, raw, _, err := w.c.send(ctx, http.MethodGet, "/events", q, nil)
		if err != nil {
			return err
		}
		var body struct {
			Data    []event `json:"data"`
			Sync    string  `json:"sync"`
			HasMore bool    `json:"has_more"`
		}
		if code == http.StatusPreconditionFailed {
			if json.Unmarshal(raw, &body) != nil || body.Sync == "" {
				return fmt.Errorf("Asana refused the sync token and sent no new one")
			}
			if st.sync != "" {
				log.Warn().Str("project", projectID).Msg("Asana sync token expired; events since the last poll are skipped")
			}
			st.sync = body.Sync
			return nil
		}
		if err := errorFor(code, raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return fmt.Errorf("decoding Asana events: %w", err)
		}
		for i := range body.Data {
			if err := w.handle(projectID, &body.Data[i]); err != nil {
				return err
			}
		}
		if body.Sync != "" {
			st.sync = body.Sync
		}
		if !body.HasMore {
			return nil
		}
	}
	return nil
}

func (w *projectWatch) handle(projectID string, ev *event) error {
	if ev.Resource == nil || ev.Resource.ResourceType != "task" || ev.Resource.GID == "" {
		return nil
	}
	var (
		condition string
		value     *named
	)
	switch {
	case ev.Action == "added" && ev.Parent != nil && ev.Parent.ResourceType == "tag":
		condition, value = conditionTagged, ev.Parent
	case ev.Action == "changed" && ev.Change != nil && ev.Change.Field == "tags" && ev.Change.Action == "added" && ev.Change.AddedValue != nil:
		condition, value = conditionTagged, ev.Change.AddedValue
	case ev.Action == "changed" && ev.Change != nil && ev.Change.Field == "assignee" && ev.Change.NewValue != nil && ev.Change.NewValue.GID != "":
		condition, value = conditionAssigned, ev.Change.NewValue
	default:
		return nil
	}
	if !w.wants(condition) {
		return nil
	}
	if condition == conditionTagged && len(w.tags) > 0 && !slices.Contains(w.tags, strings.ToLower(value.name())) {
		return nil
	}
	at, err := time.Parse(time.RFC3339, ev.CreatedAt)
	if err != nil {
		at = w.now()
	}
	facts := map[string]any{"condition": condition, "project_id": projectID, "task_id": ev.Resource.GID}
	key := "tag"
	if condition == conditionAssigned {
		key = "assignee"
	}
	if n := value.name(); n != "" {
		facts[key] = capText(n, pluginsdk.MaxTriggerFactLength)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerProjectActivity,
		Target:      pluginsdk.TriggerTarget{Kind: kindTask, Namespace: projectID, Name: ev.Resource.GID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerProjectActivity, condition, ev.Resource.GID, value.GID, ev.CreatedAt),
		Detail:      ev.Resource.name(),
	})
}

// pollStatus reads the project's latest status update and fires when its type turns at risk or off track. The first read only sets the baseline.
func (w *projectWatch) pollStatus(ctx context.Context, projectID string, st *watched) error {
	var proj struct {
		GID                 string `json:"gid"`
		Name                string `json:"name"`
		CurrentStatusUpdate *named `json:"current_status_update"`
	}
	if err := w.c.get(ctx, "/projects/"+url.PathEscape(projectID), url.Values{"opt_fields": {"name,current_status_update"}}, &proj); err != nil {
		return err
	}
	gid := ""
	if proj.CurrentStatusUpdate != nil {
		gid = proj.CurrentStatusUpdate.GID
	}
	if st.known && gid == st.statusGID {
		return nil
	}
	statusType, title, createdAt := "", "", ""
	if gid != "" {
		var su struct {
			StatusType string `json:"status_type"`
			Title      string `json:"title"`
			CreatedAt  string `json:"created_at"`
		}
		if err := w.c.get(ctx, "/status_updates/"+url.PathEscape(gid), url.Values{"opt_fields": {"status_type,title,created_at"}}, &su); err != nil {
			return err
		}
		statusType, title, createdAt = su.StatusType, su.Title, su.CreatedAt
	}
	previous, wasKnown := st.statusType, st.known
	st.statusGID, st.statusType, st.known = gid, statusType, true
	condition, ok := statusCondition[statusType]
	if !wasKnown || !ok || statusType == previous || !w.wants(condition) {
		return nil
	}
	at, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		at = w.now()
	}
	facts := map[string]any{"condition": condition, "project_id": projectID, "status_type": statusType}
	if previous != "" {
		facts["previous_status_type"] = previous
	}
	detail := oneLine(proj.Name)
	if t := oneLine(title); t != "" {
		detail += ": " + t
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerProjectActivity,
		Target:      pluginsdk.TriggerTarget{Kind: kindProject, Name: projectID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerProjectActivity, condition, projectID, gid),
		Detail:      detail,
	})
}
