package atlassian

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

// Triggers watch Jira and report new and moved issues as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerIssueCreated      = "issue_created"
	triggerIssueTransitioned = "issue_transitioned"

	condCreated      = "created"
	condTransitioned = "transitioned"

	defaultTriggerPoll = 120
	// overlapMinutes widens each poll's window past the poll interval, so an issue Jira indexes late is still seen; events are de-duplicated, so the overlap never fires twice.
	overlapMinutes = 2
	// maxSeenEvents bounds what is remembered between polls; the oldest are forgotten first.
	maxSeenEvents = 5000
	// maxPollPages bounds the search pages one poll reads; the rest are read at the next poll.
	maxPollPages   = 10
	jiraTimeLayout = "2006-01-02T15:04:05.000-0700"
)

func triggerParams() []pluginsdk.ToolParam {
	return []pluginsdk.ToolParam{
		{Name: "projects", Description: "Keys of the Jira projects to watch, such as ENG", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 255, Pattern: `[A-Z][A-Z0-9_]{0,254}`},
		{Name: "issue_types", Description: "Only report issues of these issue types, by name, such as Bug. Leave empty for every type", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
		{Name: "priorities", Description: "Only report issues at these priorities, by name, such as Highest. Leave empty for every priority", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
		{Name: "statuses", Description: "Only report issues in these statuses, by name: for issue_created the status the issue is in, for issue_transitioned the status it moved to. Leave empty for every status", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255},
		{Name: "poll_seconds", Description: "How often to ask Jira for changed issues. Defaults to 120", Type: pluginsdk.ParamInt, Min: 60, Max: 900},
	}
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerIssueCreated,
			Version: 1,
			Title:   "Jira issue created in a watched project",
			Description: "Fires once per issue created in one of the watched projects after the watch starts, optionally only for some issue types, priorities and statuses. " +
				"It polls Jira's issue search for recently updated issues. The summary travels only as untrusted detail; the description and comments are never read.",
			Targets:    []pluginsdk.TargetKind{kindIssue},
			Conditions: []string{condCreated},
			Params:     triggerParams(),
		},
		{
			Name:    triggerIssueTransitioned,
			Version: 1,
			Title:   "Jira issue moved to another status in a watched project",
			Description: "Fires once per status change made after the watch starts to an issue in one of the watched projects, optionally only for some issue types, priorities and target statuses, with the status it left and the one it reached. " +
				"It polls Jira's issue search with each issue's recent history. The summary travels only as untrusted detail; the description and comments are never read.",
			Targets:    []pluginsdk.TargetKind{kindIssue},
			Conditions: []string{condTransitioned},
			Params:     triggerParams(),
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Jira will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerIssueCreated && trigger != triggerIssueTransitioned {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	now := s.now
	if now == nil {
		now = time.Now
	}
	w, err := newIssueWatch(trigger, params, emit, now)
	if err != nil {
		return err
	}
	if w.c, err = s.newSiteClient(ctx, config); err != nil {
		return err
	}
	w.c.userAgent = "marmot-plugin-atlassian/triggers"
	return w.run(ctx)
}

// issueWatch polls Jira for one issue_created or issue_transitioned trigger.
type issueWatch struct {
	c        *client
	trigger  string
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	projects []string
	types    []string
	prios    []string
	statuses []string
	poll     time.Duration
	// since is when the watch started: nothing that happened before it fires.
	since time.Time
	// seen holds the events already reported, by issue key, or key and history id; order lists them oldest first, for forgetting.
	seen  map[string]bool
	order []string
}

func stringList(params map[string]any, name string) []string {
	l, _ := params[name].([]string)
	return l
}

func newIssueWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*issueWatch, error) {
	projects := stringList(params, "projects")
	if len(projects) == 0 {
		return nil, status.Error(codes.InvalidArgument, "projects: name at least one project to watch")
	}
	for _, p := range projects {
		if !projectKeyPattern.MatchString(p) {
			return nil, status.Errorf(codes.InvalidArgument, "projects: %q is not a Jira project key", p)
		}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultTriggerPoll
	}
	return &issueWatch{
		trigger: trigger, emit: emit, now: now, projects: projects,
		types: stringList(params, "issue_types"), prios: stringList(params, "priorities"), statuses: stringList(params, "statuses"),
		poll: time.Duration(pollSeconds) * time.Second, since: now(), seen: map[string]bool{},
	}, nil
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
			// A credential that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Jira poll failed; trying again at the next poll")
		}
	}
}

// jql is the search one poll runs: the watched projects, the filters Jira can apply, and issues updated within the poll interval plus an overlap.
func (w *issueWatch) jql() string {
	minutes := int(w.poll.Minutes()+0.999) + overlapMinutes
	q := fmt.Sprintf("project in (%s) AND updated >= -%dm", quoteList(w.projects), minutes)
	if len(w.types) > 0 {
		q += " AND issuetype in (" + quoteList(w.types) + ")"
	}
	if len(w.prios) > 0 {
		q += " AND priority in (" + quoteList(w.prios) + ")"
	}
	// A transition's target status is checked against the history, not the issue's current status, which may have moved on since.
	if len(w.statuses) > 0 && w.trigger == triggerIssueCreated {
		q += " AND status in (" + quoteList(w.statuses) + ")"
	}
	return q + " ORDER BY updated ASC"
}

type watchedIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary string `json:"summary"`
		Status  *struct {
			Name string `json:"name"`
		} `json:"status"`
		IssueType *struct {
			Name string `json:"name"`
		} `json:"issuetype"`
		Priority *struct {
			Name string `json:"name"`
		} `json:"priority"`
		Project *struct {
			Key string `json:"key"`
		} `json:"project"`
		Created string `json:"created"`
		issueLimits
	} `json:"fields"`
	Changelog *struct {
		Histories []struct {
			ID      string `json:"id"`
			Created string `json:"created"`
			Items   []struct {
				Field      string `json:"field"`
				FieldID    string `json:"fieldId"`
				FromString string `json:"fromString"`
				ToString   string `json:"toString"`
			} `json:"items"`
		} `json:"histories"`
	} `json:"changelog"`
}

func (is *watchedIssue) name(v *struct {
	Name string `json:"name"`
}) string {
	if v == nil {
		return ""
	}
	return v.Name
}

func (w *issueWatch) pollOnce(ctx context.Context) error {
	q := url.Values{"jql": {w.jql()}, "maxResults": {"100"}, "fields": {"summary,status,issuetype,priority,project,created," + issueLimitFields}}
	if w.trigger == triggerIssueTransitioned {
		q.Set("expand", "changelog")
	}
	token := ""
	for range maxPollPages {
		if token != "" {
			q.Set("nextPageToken", token)
		}
		var out struct {
			Issues        []json.RawMessage `json:"issues"`
			NextPageToken string            `json:"nextPageToken"`
			IsLast        bool              `json:"isLast"`
		}
		if err := w.c.get(ctx, w.c.jira, "/rest/api/3/search/jql", q, &out); err != nil {
			return fmt.Errorf("searching Jira for changed issues: %w", err)
		}
		for _, raw := range out.Issues {
			var is watchedIssue
			if err := json.Unmarshal(raw, &is); err != nil || is.Key == "" || is.Fields.limited() {
				continue
			}
			if err := w.consider(&is); err != nil {
				return err
			}
		}
		if out.IsLast || out.NextPageToken == "" || out.NextPageToken == token {
			return nil
		}
		token = out.NextPageToken
	}
	return nil
}

func parseJiraTime(s string) (time.Time, bool) {
	t, err := time.Parse(jiraTimeLayout, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
	}
	return t, err == nil
}

func matchesAny(list []string, v string) bool {
	return len(list) == 0 || slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, v) })
}

// consider fires for one issue the search returned, if it holds an event the watch has not reported.
func (w *issueWatch) consider(is *watchedIssue) error {
	project, _, _ := strings.Cut(is.Key, "-")
	if is.Fields.Project != nil && is.Fields.Project.Key != "" {
		project = is.Fields.Project.Key
	}
	issueType, priority, statusName := is.name(is.Fields.IssueType), is.name(is.Fields.Priority), is.name(is.Fields.Status)
	if !slices.Contains(w.projects, project) || !matchesAny(w.types, issueType) || !matchesAny(w.prios, priority) {
		return nil
	}
	facts := map[string]any{
		"issue_key": is.Key, "project": project,
		"issue_type": capText(oneLine(issueType), pluginsdk.MaxTriggerFactLength), "priority": capText(oneLine(priority), pluginsdk.MaxTriggerFactLength),
	}
	ev := pluginsdk.TriggerEvent{
		Trigger:    w.trigger,
		Target:     pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: project, Name: is.Key},
		ObservedAt: w.now(),
		Detail:     oneLine(is.Fields.Summary),
	}
	if w.trigger == triggerIssueCreated {
		created, ok := parseJiraTime(is.Fields.Created)
		if !ok || created.Before(w.since) || w.seen[is.Key] || !matchesAny(w.statuses, statusName) {
			return nil
		}
		w.remember(is.Key)
		facts["condition"] = condCreated
		facts["status"] = capText(oneLine(statusName), pluginsdk.MaxTriggerFactLength)
		facts["created"] = is.Fields.Created
		ev.Facts = facts
		ev.Fingerprint = pluginsdk.TriggerFingerprint(w.trigger, condCreated, is.Key)
		return w.emit(ev)
	}
	if is.Changelog == nil {
		return nil
	}
	// Histories arrive newest first; reporting them oldest first keeps events in the order they happened.
	histories := is.Changelog.Histories
	for i := len(histories) - 1; i >= 0; i-- {
		h := histories[i]
		at, ok := parseJiraTime(h.Created)
		if !ok || at.Before(w.since) || h.ID == "" {
			continue
		}
		for _, item := range h.Items {
			if item.FieldID != "status" && !(item.FieldID == "" && item.Field == "status") {
				continue
			}
			seenKey := is.Key + "#" + h.ID
			if w.seen[seenKey] || !matchesAny(w.statuses, item.ToString) {
				continue
			}
			w.remember(seenKey)
			f := make(map[string]any, len(facts)+4)
			for k, v := range facts {
				f[k] = v
			}
			f["condition"] = condTransitioned
			f["from_status"] = capText(oneLine(item.FromString), pluginsdk.MaxTriggerFactLength)
			f["to_status"] = capText(oneLine(item.ToString), pluginsdk.MaxTriggerFactLength)
			f["changelog_id"] = h.ID
			f["changed"] = h.Created
			e := ev
			e.Facts = f
			e.Fingerprint = pluginsdk.TriggerFingerprint(w.trigger, condTransitioned, is.Key, h.ID)
			if err := w.emit(e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *issueWatch) remember(k string) {
	w.seen[k] = true
	w.order = append(w.order, k)
	for len(w.order) > maxSeenEvents {
		delete(w.seen, w.order[0])
		w.order = w.order[1:]
	}
}
