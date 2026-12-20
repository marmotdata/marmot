package sentry

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Sentry and report new and regressed issues as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerIssue = "issue_needs_attention"

	conditionNew       = "new"
	conditionRegressed = "regressed"
	conditionEscalated = "escalating"

	defaultPollSeconds = 60
	// watchPageSize is how many of a project's most recently seen unresolved issues one poll reads.
	watchPageSize = 100
)

var (
	issueConditions = []string{conditionNew, conditionRegressed, conditionEscalated}
	// levels in rising order of severity; anything else ranks below debug.
	levels = []string{"debug", "info", "warning", "error", "fatal"}
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerIssue,
		Version: 1,
		Title:   "Issue needs attention",
		Description: "Fires when an unresolved issue in a watched project is new, regressed after being resolved, or escalating, at or above a level. It fires once per issue and condition; a regression fires again each time the issue regresses. " +
			"Each poll reads the 100 most recently seen unresolved issues of each project. The issue title travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindIssue},
		Conditions: issueConditions,
		Params: []pluginsdk.ToolParam{
			{Name: "organization", Description: "Slug of the Sentry organization", Type: pluginsdk.ParamString, Required: true, MaxLength: 50, Pattern: slugChars},
			{Name: "projects", Description: "Slugs of the projects to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 32, MaxLength: 50, Pattern: slugChars},
			{Name: "conditions", Description: "Conditions to report. Defaults to new and regressed", Type: pluginsdk.ParamEnumList, MaxItems: len(issueConditions), Enum: issueConditions},
			{Name: "min_level", Description: "Lowest level to report. Defaults to error", Type: pluginsdk.ParamEnum, Enum: levels},
			{Name: "poll_seconds", Description: "How often to ask Sentry. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Sentry will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerIssue {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newIssueWatch(config, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-sentry/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// issueWatch polls Sentry for one issue_needs_attention trigger.
type issueWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	org        string
	projects   []string
	conditions []string
	minLevel   int
	poll       time.Duration
	// fired holds, for each issue already reported, the substatus it was reported in, until it leaves that substatus.
	fired map[string]string
}

func newIssueWatch(config *Config, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*issueWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	org := req.StringParam("organization")
	projects, _ := params["projects"].([]string)
	if org == "" || len(projects) == 0 {
		return nil, status.Error(codes.InvalidArgument, "organization and projects: name the organization and at least one project to watch")
	}
	if !config.orgAllowed(org) {
		return nil, status.Errorf(codes.PermissionDenied, "organization %s is not in the config's organizations", org)
	}
	for _, p := range projects {
		if !config.projectAllowed(p) {
			return nil, status.Errorf(codes.PermissionDenied, "project %s is not in the config's projects", p)
		}
	}
	minLevel := slices.Index(levels, "error")
	if l := req.StringParam("min_level"); l != "" {
		minLevel = slices.Index(levels, l)
	}
	pollSeconds, ok := req.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	conditions, _ := params["conditions"].([]string)
	if len(conditions) == 0 {
		conditions = []string{conditionNew, conditionRegressed}
	}
	return &issueWatch{
		emit:       emit,
		now:        now,
		org:        org,
		projects:   projects,
		conditions: conditions,
		minLevel:   minLevel,
		poll:       time.Duration(pollSeconds) * time.Second,
		fired:      map[string]string{},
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
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Sentry poll failed; trying again at the next poll")
		}
	}
}

func (w *issueWatch) pollOnce(ctx context.Context) error {
	still := map[string]bool{}
	for _, proj := range w.projects {
		q := url.Values{"query": {"is:unresolved"}, "sort": {"date"}, "limit": {strconv.Itoa(watchPageSize)}}
		var issues []issue
		if err := w.c.get(ctx, "/projects/"+url.PathEscape(w.org)+"/"+url.PathEscape(proj)+"/issues/", q, &issues); err != nil {
			return fmt.Errorf("listing the unresolved issues of %s/%s: %w", w.org, proj, err)
		}
		for i := range issues {
			iss := &issues[i]
			if !slices.Contains(w.conditions, iss.Substatus) || slices.Index(levels, iss.Level) < w.minLevel {
				continue
			}
			still[iss.ID] = true
			if w.fired[iss.ID] == iss.Substatus {
				continue
			}
			fingerprint, err := w.fingerprint(ctx, iss)
			if err != nil {
				return err
			}
			if err := w.emit(issueEvent(w.org, iss, fingerprint, w.now())); err != nil {
				return err
			}
			w.fired[iss.ID] = iss.Substatus
		}
	}
	// An issue that left the condition it fired in can fire again when it comes back to it.
	for id := range w.fired {
		if !still[id] {
			delete(w.fired, id)
		}
	}
	return nil
}

// fingerprint names one episode of an issue's condition, the same across restarts of the watch: a new issue by when it was first seen, a regression or escalation by the activity that marked it, read from the issue.
func (w *issueWatch) fingerprint(ctx context.Context, iss *issue) (string, error) {
	if iss.Substatus == conditionNew {
		return pluginsdk.TriggerFingerprint(triggerIssue, iss.Substatus, iss.ID, iss.FirstSeen), nil
	}
	var full issue
	if err := w.c.get(ctx, issuePath(w.org, iss.ID), nil, &full); err != nil {
		return "", fmt.Errorf("reading issue %s: %w", iss.ID, err)
	}
	want := map[string]string{conditionRegressed: "set_regression", conditionEscalated: "set_escalating"}[iss.Substatus]
	marker := ""
	for _, a := range full.Activity {
		if a.Type == want && a.DateCreated > marker {
			marker = a.DateCreated
		}
	}
	return pluginsdk.TriggerFingerprint(triggerIssue, iss.Substatus, iss.ID, marker), nil
}

func issueEvent(org string, iss *issue, fingerprint string, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":    iss.Substatus,
		"organization": org,
		"project":      iss.Project.Slug,
		"level":        iss.Level,
	}
	if iss.ShortID != "" {
		facts["short_id"] = capText(oneLine(iss.ShortID), pluginsdk.MaxTriggerFactLength)
	}
	if iss.Priority != "" {
		facts["priority"] = iss.Priority
	}
	if n, err := strconv.ParseInt(iss.Count, 10, 64); err == nil {
		facts["events"] = n
	}
	facts["users"] = iss.UserCount
	return pluginsdk.TriggerEvent{
		Trigger:     triggerIssue,
		Target:      pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: org + "/" + iss.Project.Slug, Name: iss.ID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: fingerprint,
		Detail:      oneLine(iss.Title),
	}
}
