package linear

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Linear and report issues as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerIssueCreated      = "issue_created"
	triggerIssueStateChanged = "issue_state_changed"

	defaultPollSeconds = 60
	// pollOverlap is how far before the last poll each poll reads again, so an issue whose update Linear indexes a little late is still seen; the events already reported are remembered and not sent twice.
	pollOverlap = 2 * time.Minute
	// maxWatchPages bounds the pages of 50 issues one poll reads; when more are left the next poll reads from the same point again.
	maxWatchPages = 10
	// maxSeen bounds the events remembered between polls; the oldest are forgotten first.
	maxSeen = 5000
)

func triggerParams() []pluginsdk.ToolParam {
	return []pluginsdk.ToolParam{
		{Name: "teams", Description: "Keys of the teams to watch, such as ENG", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 10, Pattern: teamKeyChars},
		{Name: "priorities", Description: "Only report issues of these priorities. Defaults to every priority", Type: pluginsdk.ParamEnumList, MaxItems: len(priorityNames), Enum: priorityNames},
		{Name: "labels", Description: "Only report issues with at least one label of these names, ignoring case. Defaults to every issue", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxLabelName},
		{Name: "state_types", Description: "Only report issues whose workflow state is of these kinds. Defaults to every kind", Type: pluginsdk.ParamEnumList, MaxItems: len(stateTypes), Enum: stateTypes},
		{Name: "poll_seconds", Description: "How often to ask Linear. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
	}
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerIssueCreated,
			Version: 1,
			Title:   "Issue created in a watched team",
			Description: "Fires once per issue created in one of the watched teams after the watch starts, optionally only for some priorities, labels or kinds of workflow state. " +
				"It polls the issues Linear reports as updated since the last poll. The title travels only as untrusted detail; the description and comments are never read.",
			Targets: []pluginsdk.TargetKind{kindIssue},
			Params:  triggerParams(),
		},
		{
			Name:    triggerIssueStateChanged,
			Version: 1,
			Title:   "Issue moved to another workflow state",
			Description: "Fires once per move of an issue in one of the watched teams from one workflow state to another after the watch starts, read from the issue's history, optionally only for some priorities, labels or kinds of the new state. " +
				"The title travels only as untrusted detail; the description and comments are never read.",
			Targets: []pluginsdk.TargetKind{kindIssue},
			Params:  triggerParams(),
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Linear will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerIssueCreated && trigger != triggerIssueStateChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	token, err := config.credential()
	if err != nil {
		return err
	}
	w, err := newIssueWatch(trigger, params, emit, s.clock)
	if err != nil {
		return err
	}
	w.c = newClient(s.endpoint, token)
	w.c.userAgent = "marmot-plugin-linear/triggers"
	return w.run(ctx)
}

// issueWatch polls Linear for one trigger.
type issueWatch struct {
	c          *client
	trigger    string
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	teams      []string
	priorities []string
	labels     []string
	stateTypes []string
	poll       time.Duration
	// started is when the watch began: nothing that happened before it fires.
	started time.Time
	// since is where the next poll reads from, before the overlap.
	since time.Time
	// seen holds the events already reported; order lists them oldest first, for forgetting.
	seen  map[string]bool
	order []string
}

func newIssueWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*issueWatch, error) {
	teams, _ := params["teams"].([]string)
	if len(teams) == 0 {
		return nil, status.Error(codes.InvalidArgument, "teams: name at least one team to watch")
	}
	w := &issueWatch{trigger: trigger, emit: emit, now: now, seen: map[string]bool{}}
	for _, t := range teams {
		if !teamKeyPattern.MatchString(t) {
			return nil, status.Errorf(codes.InvalidArgument, "teams: %q is not a Linear team key", t)
		}
		w.teams = append(w.teams, strings.ToUpper(t))
	}
	w.priorities, _ = params["priorities"].([]string)
	w.stateTypes, _ = params["state_types"].([]string)
	if labels, ok := params["labels"].([]string); ok {
		for _, l := range labels {
			w.labels = append(w.labels, strings.ToLower(oneLine(l)))
		}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	w.poll = time.Duration(pollSeconds) * time.Second
	w.started = now().UTC()
	w.since = w.started
	return w, nil
}

func (w *issueWatch) run(ctx context.Context) error {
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
			if deniedAccess(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Linear poll failed; trying again at the next poll")
		}
	}
}

type watchedIssue struct {
	ID         string  `json:"id"`
	Identifier string  `json:"identifier"`
	Title      string  `json:"title"`
	Priority   float64 `json:"priority"`
	CreatedAt  string  `json:"createdAt"`
	UpdatedAt  string  `json:"updatedAt"`
	Team       struct {
		Key string `json:"key"`
	} `json:"team"`
	State  toolState `json:"state"`
	Labels struct {
		Nodes []idName `json:"nodes"`
	} `json:"labels"`
	History struct {
		Nodes []historyEntry `json:"nodes"`
	} `json:"history"`
}

// historyEntry is one change in an issue's history; a move between workflow states has both states.
type historyEntry struct {
	ID        string     `json:"id"`
	CreatedAt string     `json:"createdAt"`
	FromState *toolState `json:"fromState"`
	ToState   *toolState `json:"toState"`
}

const watchIssueFields = `
      id identifier title priority createdAt updatedAt
      team { key }
      state { id name type }
      labels(first: 20) { nodes { id name } }`

const watchCreatedQuery = `query WatchIssues($filter: IssueFilter, $first: Int!, $after: String) {
  issues(first: $first, after: $after, orderBy: updatedAt, filter: $filter) {
    nodes {` + watchIssueFields + `
    }
    pageInfo { hasNextPage endCursor }
  }
}`

const watchStatesQuery = `query WatchIssueStates($filter: IssueFilter, $first: Int!, $after: String) {
  issues(first: $first, after: $after, orderBy: updatedAt, filter: $filter) {
    nodes {` + watchIssueFields + `
      history(first: 25) { nodes { id createdAt fromState { id name type } toState { id name type } } }
    }
    pageInfo { hasNextPage endCursor }
  }
}`

// pollOnce reads every issue of the watched teams updated since the last poll, less the overlap, and reports what is new.
func (w *issueWatch) pollOnce(ctx context.Context) error {
	start := w.now().UTC()
	query := watchCreatedQuery
	if w.trigger == triggerIssueStateChanged {
		query = watchStatesQuery
	}
	filter := map[string]any{
		"team":      map[string]any{"key": map[string]any{"in": w.teams}},
		"updatedAt": map[string]any{"gt": w.since.Add(-pollOverlap).Format(time.RFC3339)},
	}
	after := ""
	for range maxWatchPages {
		vars := map[string]any{"filter": filter, "first": pageSize}
		if after != "" {
			vars["after"] = after
		}
		var data map[string]json.RawMessage
		if err := w.c.query(ctx, query, vars, &data); err != nil {
			return fmt.Errorf("reading the updated issues of teams %s: %w", strings.Join(w.teams, ", "), err)
		}
		var page connection[watchedIssue]
		if err := json.Unmarshal(data["issues"], &page); err != nil {
			return fmt.Errorf("decoding Linear issues: %w", err)
		}
		for i := range page.Nodes {
			if err := w.handle(&page.Nodes[i]); err != nil {
				return err
			}
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" || page.PageInfo.EndCursor == after {
			w.since = start
			return nil
		}
		after = page.PageInfo.EndCursor
	}
	// More issues changed than one poll reads: the next poll reads from the same point, and what this one reported is not sent again.
	log.Warn().Strs("teams", w.teams).Msg("More Linear issues changed than one poll reads; the rest are read at the next poll")
	return nil
}

// matches reports whether an issue passes the priority and label filters, and stateType the state type filter.
func (w *issueWatch) matches(is *watchedIssue, stateType string) bool {
	if !slices.Contains(w.teams, strings.ToUpper(is.Team.Key)) {
		return false
	}
	if len(w.priorities) > 0 && !slices.Contains(w.priorities, priorityName(is.Priority)) {
		return false
	}
	if len(w.stateTypes) > 0 && !slices.Contains(w.stateTypes, stateType) {
		return false
	}
	if len(w.labels) > 0 && !slices.ContainsFunc(is.Labels.Nodes, func(l idName) bool {
		return slices.Contains(w.labels, strings.ToLower(oneLine(l.Name)))
	}) {
		return false
	}
	return true
}

// after reports whether a Linear timestamp is from after the watch started, and the time it holds.
func (w *issueWatch) after(ts string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return time.Time{}, false
	}
	return t, !t.Before(w.started)
}

func (w *issueWatch) handle(is *watchedIssue) error {
	if is.ID == "" || is.Identifier == "" {
		return nil
	}
	if w.trigger == triggerIssueCreated {
		at, ok := w.after(is.CreatedAt)
		key := "created:" + is.ID
		if !ok || w.seen[key] || !w.matches(is, is.State.Type) {
			return nil
		}
		w.remember(key)
		return w.emit(w.event(is, at, nil, pluginsdk.TriggerFingerprint(triggerIssueCreated, is.ID)))
	}
	history := slices.Clone(is.History.Nodes)
	// Oldest first, so moves are reported in the order they happened.
	slices.SortStableFunc(history, func(a, b historyEntry) int { return strings.Compare(a.CreatedAt, b.CreatedAt) })
	for _, h := range history {
		if h.ID == "" || h.ToState == nil || h.FromState == nil || h.ToState.ID == h.FromState.ID {
			continue
		}
		at, ok := w.after(h.CreatedAt)
		key := "state:" + is.ID + ":" + h.ID
		if !ok || w.seen[key] || !w.matches(is, h.ToState.Type) {
			continue
		}
		w.remember(key)
		ev := w.event(is, at, h.FromState, pluginsdk.TriggerFingerprint(triggerIssueStateChanged, is.ID, h.ID))
		ev.Facts["state"] = capText(oneLine(h.ToState.Name), pluginsdk.MaxTriggerFactLength)
		ev.Facts["state_type"] = h.ToState.Type
		if err := w.emit(ev); err != nil {
			return err
		}
	}
	return nil
}

func (w *issueWatch) event(is *watchedIssue, at time.Time, from *toolState, fingerprint string) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"issue_id":   is.ID,
		"identifier": is.Identifier,
		"team":       is.Team.Key,
		"priority":   priorityName(is.Priority),
		"state":      capText(oneLine(is.State.Name), pluginsdk.MaxTriggerFactLength),
		"state_type": is.State.Type,
	}
	if from != nil {
		facts["from_state"] = capText(oneLine(from.Name), pluginsdk.MaxTriggerFactLength)
		facts["from_state_type"] = from.Type
	}
	return pluginsdk.TriggerEvent{
		Trigger:     w.trigger,
		Target:      pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: is.Team.Key, Name: is.Identifier},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: fingerprint,
		Detail:      oneLine(is.Title),
	}
}

func (w *issueWatch) remember(key string) {
	w.seen[key] = true
	w.order = append(w.order, key)
	for len(w.order) > maxSeen {
		delete(w.seen, w.order[0])
		w.order = w.order[1:]
	}
}
