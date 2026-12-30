package clickup

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch ClickUp lists by polling for tasks updated since the last poll and report tasks created and statuses changed as typed events. They read only each task's ID, name, status and times, never its description, people, comments or custom field values. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerTaskCreated   = "task_created"
	triggerStatusChanged = "status_changed"
	defaultPollSeconds   = 120
	// overlap is how far back each poll reaches before the last one, so a task ClickUp indexes late is still seen; changes already reported are skipped.
	overlap = 5 * time.Minute
	// taskPageSize is how many tasks ClickUp returns on one page.
	taskPageSize = 100
	// maxPollPages bounds one list's pages in one poll.
	maxPollPages = 50
	// maxBaselinePages bounds the read of a list's current statuses when a status watch starts.
	maxBaselinePages = 50
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	lists := pluginsdk.ToolParam{Name: "lists", Description: "IDs of the lists to watch, the number after /li/ in each list's URL", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 20, Pattern: idChars}
	poll := pluginsdk.ToolParam{Name: "poll_seconds", Description: "How often to ask ClickUp for tasks updated since the last poll. Defaults to 120", Type: pluginsdk.ParamInt, Min: 30, Max: 3600}
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerTaskCreated,
			Version: 1,
			Title:   "Task created",
			Description: "Fires once for each task created in a watched list after the watch starts, found by polling for recently updated tasks and de-duplicated by task. " +
				"The event names the list and task by ID with the task's status; the task name travels only as untrusted detail.",
			Targets: []pluginsdk.TargetKind{kindTask},
			Params:  []pluginsdk.ToolParam{lists, poll},
		},
		{
			Name:    triggerStatusChanged,
			Version: 1,
			Title:   "Status changed",
			Description: "Fires once for each change to the status of a task in a watched list after the watch starts, found by polling for recently updated tasks and comparing each task's status with the last one seen. " +
				"The event carries the statuses before and after; the task name travels only as untrusted detail.",
			Targets: []pluginsdk.TargetKind{kindTask},
			Params: []pluginsdk.ToolParam{
				lists, poll,
				{Name: "to_statuses", Description: "Fire only when the status changes to one of these. Leave empty for every change", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxStatusLength},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something ClickUp will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTaskCreated && trigger != triggerStatusChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newTaskWatch(trigger, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-clickup/triggers"); err != nil {
		return err
	}
	w.config = config
	return w.run(ctx)
}

type taskWatch struct {
	c          *client
	config     *Config
	trigger    string
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	lists      []string
	toStatuses []string
	poll       time.Duration
	// since is when the watch started: tasks created earlier never fire task_created.
	since time.Time
	// last is when the previous poll ran.
	last time.Time
	// created holds the tasks task_created has reported, with their creation time, so a task fires once however many polls see it.
	created map[string]time.Time
	// statuses holds the last status seen for each task, for status_changed.
	statuses map[string]string
	started  bool
}

func newTaskWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*taskWatch, error) {
	lists, _ := params["lists"].([]string)
	if len(lists) == 0 {
		return nil, status.Error(codes.InvalidArgument, "lists: name at least one list to watch")
	}
	for _, l := range lists {
		if !idPattern.MatchString(l) {
			return nil, status.Errorf(codes.InvalidArgument, "lists: %q is not a ClickUp list ID", l)
		}
	}
	toStatuses, _ := params["to_statuses"].([]string)
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now()
	return &taskWatch{
		trigger: trigger, emit: emit, now: now, lists: lists, toStatuses: toStatuses,
		poll: time.Duration(pollSeconds) * time.Second, since: start, last: start,
		created: map[string]time.Time{}, statuses: map[string]string{},
	}, nil
}

func (w *taskWatch) run(ctx context.Context) error {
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
			log.Warn().Err(err).Msg("ClickUp poll failed; trying again at the next poll")
		}
	}
}

// watchedTask decodes only what the triggers use from a task. Every other field ClickUp sends is dropped here.
type watchedTask struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status struct {
		Status string `json:"status"`
	} `json:"status"`
	DateCreated flexString `json:"date_created"`
	DateUpdated flexString `json:"date_updated"`
}

func millis(s flexString) (time.Time, bool) {
	n, err := strconv.ParseInt(string(s), 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(n).UTC(), true
}

// readTasks pages through a list's tasks, open and closed, subtasks included, filtered by q.
func (w *taskWatch) readTasks(ctx context.Context, listID string, q url.Values, maxPages int) ([]watchedTask, error) {
	var all []watchedTask
	for page := 0; ; page++ {
		if page == maxPages {
			log.Warn().Str("list", listID).Msg("ClickUp list has more tasks than one poll reads; the rest wait for the next poll")
			return all, nil
		}
		q.Set("page", strconv.Itoa(page))
		var out struct {
			Tasks    []watchedTask `json:"tasks"`
			LastPage *bool         `json:"last_page"`
		}
		if err := w.c.get(ctx, "/list/"+listID+"/task", q, &out); err != nil {
			if statusOf(err) == http.StatusNotFound {
				return nil, noList(listID)
			}
			return nil, fmt.Errorf("reading tasks of ClickUp list %s: %w", listID, err)
		}
		all = append(all, out.Tasks...)
		if (out.LastPage != nil && *out.LastPage) || len(out.Tasks) < taskPageSize {
			return all, nil
		}
	}
}

func baseQuery() url.Values {
	return url.Values{"include_closed": {"true"}, "subtasks": {"true"}}
}

func (w *taskWatch) pollOnce(ctx context.Context) error {
	pollAt := w.now()
	from := w.last.Add(-overlap)
	// Who may see a list is read again in each poll.
	for _, l := range w.lists {
		if err := visible(ctx, w.c, w.config, l, noList(l)); err != nil {
			return err
		}
	}
	if !w.started && w.trigger == triggerStatusChanged {
		// A status watch first learns every task's current status, so the first change it sees has a before.
		for _, l := range w.lists {
			tasks, err := w.readTasks(ctx, l, baseQuery(), maxBaselinePages)
			if err != nil {
				return err
			}
			for _, t := range tasks {
				if taskIDPattern.MatchString(t.ID) {
					w.statuses[t.ID] = oneLine(t.Status.Status)
				}
			}
		}
	}
	w.started = true
	for _, l := range w.lists {
		q := baseQuery()
		q.Set("order_by", "updated")
		q.Set("date_updated_gt", strconv.FormatInt(from.UnixMilli(), 10))
		tasks, err := w.readTasks(ctx, l, q, maxPollPages)
		if err != nil {
			return err
		}
		// Events go out oldest change first.
		sort.SliceStable(tasks, func(i, j int) bool {
			a, _ := millis(tasks[i].DateUpdated)
			b, _ := millis(tasks[j].DateUpdated)
			return a.Before(b)
		})
		for _, t := range tasks {
			if err := w.handle(l, t, from); err != nil {
				return err
			}
		}
	}
	w.last = pollAt
	// A task created before the next poll's reach can no longer pass the creation check, so it is forgotten.
	for id, at := range w.created {
		if at.Before(pollAt.Add(-overlap)) {
			delete(w.created, id)
		}
	}
	return nil
}

func (w *taskWatch) handle(listID string, t watchedTask, from time.Time) error {
	if !taskIDPattern.MatchString(t.ID) {
		return nil
	}
	createdAt, okCreated := millis(t.DateCreated)
	updatedAt, okUpdated := millis(t.DateUpdated)
	cur := capText(oneLine(t.Status.Status), pluginsdk.MaxTriggerFactLength)
	facts := map[string]any{"list_id": listID, "task_id": t.ID}

	if w.trigger == triggerTaskCreated {
		if !okCreated || createdAt.Before(w.since) || createdAt.Before(from) {
			return nil
		}
		if _, ok := w.created[t.ID]; ok {
			return nil
		}
		w.created[t.ID] = createdAt
		facts["status"] = cur
		return w.emit(pluginsdk.TriggerEvent{
			Trigger:     w.trigger,
			Target:      pluginsdk.TriggerTarget{Kind: kindTask, Namespace: listID, Name: t.ID},
			Facts:       facts,
			ObservedAt:  createdAt,
			Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, listID, t.ID),
			Detail:      oneLine(t.Name),
		})
	}

	prev, known := w.statuses[t.ID]
	w.statuses[t.ID] = cur
	// A task seen for the first time has no before: one created since the watch started begins at its status, and an older one is learnt silently.
	if !known || prev == cur || !okUpdated {
		return nil
	}
	if len(w.toStatuses) > 0 && !slices.ContainsFunc(w.toStatuses, func(s string) bool { return strings.EqualFold(oneLine(s), cur) }) {
		return nil
	}
	facts["from_status"] = prev
	facts["to_status"] = cur
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     w.trigger,
		Target:      pluginsdk.TriggerTarget{Kind: kindTask, Namespace: listID, Name: t.ID},
		Facts:       facts,
		ObservedAt:  updatedAt,
		Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, t.ID, string(t.DateUpdated), cur),
		Detail:      oneLine(t.Name),
	})
}
