package azuredevops

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Azure DevOps and report what happened as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerRunFailed = "pipeline_run_failed"
	triggerTagged    = "item_tagged"

	kindWorkItemItem    = "work_item"
	kindPullRequestItem = "pull_request"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	defaultLookbackMinutes = 60
	maxLookbackMinutes     = 1440
	// maxTaggedItems bounds the work items one poll reads per project.
	maxTaggedItems = 200
)

var itemKinds = []string{kindWorkItemItem, kindPullRequestItem}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	projects := pluginsdk.ToolParam{Name: "projects", Description: "Projects to watch, by name. Defaults to the pipeline's projects, or every project the credential can read", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 64}
	interval := pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes}
	return []pluginsdk.TriggerSpec{
		{
			Name: triggerRunFailed, Version: 1,
			Title:       "Pipeline run failed",
			Description: "Polls Azure DevOps and fires once for each pipeline run that finishes failed. When the watch starts it reports failures from the last lookback_minutes.",
			Targets:     []pluginsdk.TargetKind{kindRun},
			Conditions:  []string{"failed"},
			Params: []pluginsdk.ToolParam{
				projects,
				{Name: "pipelines", Description: "Pipeline IDs to watch. Defaults to every pipeline", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 10, Pattern: `[0-9]+`},
				{Name: "lookback_minutes", Description: "How far back the first poll looks. Defaults to 60", Type: pluginsdk.ParamInt, Min: 1, Max: maxLookbackMinutes},
				interval,
			},
		},
		{
			Name: triggerTagged, Version: 1,
			Title:       "Work item or pull request tagged",
			Description: "Polls Azure DevOps and fires once when a work item gets a tag, or an active pull request a label, of the given name. Removing the tag clears it, so tagging again fires again.",
			Targets:     []pluginsdk.TargetKind{kindWorkItem, kindPullRequest},
			Conditions:  []string{"tagged"},
			Params: []pluginsdk.ToolParam{
				{Name: "tag", Description: "Tag or label to watch for", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: tagChars},
				{Name: "kinds", Description: "What to watch. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(itemKinds), Enum: itemKinds},
				projects,
				interval,
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Azure DevOps until ctx ends, emitting an event for each new occurrence.
func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRunFailed && trigger != triggerTagged {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	if err := config.validateAuth(raw); err != nil {
		return err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-azuredevops/triggers")
	if err != nil {
		return err
	}
	w := newWatch(c, config, trigger, params, s.clock())
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, s.clock(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in Azure DevOps does not end the watch.
			log.Warn().Err(err).Str("trigger", trigger).Msg("Polling Azure DevOps failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c         *client
	trigger   string
	projects  []string
	pipelines []string
	tag       string
	kinds     []string
	// limited is whether pull requests of repositories that only some may read are watched too.
	limited bool
	// since is the finish time from which failed runs are read.
	since time.Time
	// active holds the fingerprints already reported that still hold, so each is reported once.
	active map[string]bool
}

func newWatch(c *client, config *Config, trigger string, params map[string]any, now time.Time) *watch {
	w := &watch{c: c, trigger: trigger, projects: config.Projects, kinds: itemKinds, limited: config.IncludeLimited, active: map[string]bool{}}
	if v, ok := params["projects"].([]string); ok && len(v) > 0 {
		w.projects = v
	}
	if v, ok := params["pipelines"].([]string); ok {
		w.pipelines = v
	}
	if v, ok := params["kinds"].([]string); ok && len(v) > 0 {
		w.kinds = v
	}
	w.tag, _ = params["tag"].(string)
	lookback := int64(defaultLookbackMinutes)
	if n, ok := params["lookback_minutes"].(int64); ok {
		lookback = n
	}
	w.since = now.Add(-time.Duration(lookback) * time.Minute)
	return w
}

// watchedProjects is the configured projects, or every project the credential can read.
func (w *watch) watchedProjects(ctx context.Context) ([]string, error) {
	if len(w.projects) > 0 {
		return w.projects, nil
	}
	all, err := w.c.listProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing projects: %w", err)
	}
	var out []string
	for _, p := range all {
		out = append(out, p.Name)
	}
	slices.Sort(out)
	return out, nil
}

func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	projects, err := w.watchedProjects(ctx)
	if err != nil {
		return err
	}
	if w.trigger == triggerRunFailed {
		return w.pollFailed(ctx, projects, now, emit)
	}
	return w.pollTagged(ctx, projects, now, emit)
}

func (w *watch) pollFailed(ctx context.Context, projects []string, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	newest := w.since
	holding := map[string]bool{}
	for _, proj := range projects {
		q := url.Values{
			"resultFilter": {"failed"}, "statusFilter": {"completed"}, "queryOrder": {"finishTimeDescending"},
			"minTime": {w.since.UTC().Format(time.RFC3339)}, "$top": {"100"},
		}
		if len(w.pipelines) > 0 {
			q.Set("definitions", strings.Join(w.pipelines, ","))
		}
		builds, err := w.c.listBuilds(ctx, proj, q)
		if err != nil {
			return fmt.Errorf("listing failed runs in project %s: %w", proj, err)
		}
		for i := range builds {
			b := &builds[i]
			ev := failedEvent(proj, b, now)
			holding[ev.Fingerprint] = true
			if t, err := time.Parse(time.RFC3339Nano, b.FinishTime); err == nil && t.After(newest) {
				newest = t
			}
			if w.active[ev.Fingerprint] {
				continue
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for run %d: %w", b.ID, err)
			}
			w.active[ev.Fingerprint] = true
		}
	}
	// The window moves to the newest failure, a minute back so a run that finished as the poll read is not missed; runs older than the window are forgotten.
	w.since = newest.Add(-time.Minute)
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

func failedEvent(proj string, b *build, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":     "failed",
		"pipeline_id":   int64(b.Definition.ID),
		"pipeline":      capText(b.Definition.Name, pluginsdk.MaxTriggerFactLength),
		"build_number":  capText(b.BuildNumber, pluginsdk.MaxTriggerFactLength),
		"source_branch": capText(branchOf(b.SourceBranch), pluginsdk.MaxTriggerFactLength),
		"reason":        b.Reason,
	}
	if b.FinishTime != "" {
		facts["finished_at"] = b.FinishTime
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerRunFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindRun, Namespace: targetNamespace(proj), Name: strconv.Itoa(b.ID)},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerRunFailed, proj, strconv.Itoa(b.ID)),
	}
}

func (w *watch) pollTagged(ctx context.Context, projects []string, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	holding := map[string]bool{}
	send := func(ev pluginsdk.TriggerEvent) error {
		holding[ev.Fingerprint] = true
		if w.active[ev.Fingerprint] {
			return nil
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for %s: %w", ev.Target.Name, err)
		}
		w.active[ev.Fingerprint] = true
		return nil
	}
	for _, proj := range projects {
		if slices.Contains(w.kinds, kindWorkItemItem) {
			items, err := w.taggedWorkItems(ctx, proj)
			if err != nil {
				return fmt.Errorf("finding tagged work items in project %s: %w", proj, err)
			}
			for i := range items {
				if err := send(taggedWorkItemEvent(proj, w.tag, &items[i], now)); err != nil {
					return err
				}
			}
		}
		if slices.Contains(w.kinds, kindPullRequestItem) {
			prs, err := w.c.listPullRequests(ctx, proj, url.Values{"searchCriteria.status": {"active"}})
			if err != nil {
				return fmt.Errorf("listing pull requests in project %s: %w", proj, err)
			}
			prs = slices.DeleteFunc(prs, func(pr pullRequest) bool {
				return !slices.ContainsFunc(pr.activeLabels(), func(l string) bool { return strings.EqualFold(l, w.tag) })
			})
			if prs, err = w.open(ctx, prs); err != nil {
				return err
			}
			for i := range prs {
				if err := send(taggedPullRequestEvent(proj, w.tag, &prs[i], now)); err != nil {
					return err
				}
			}
		}
	}
	for fp := range w.active {
		if !holding[fp] {
			delete(w.active, fp)
		}
	}
	return nil
}

// taggedWorkItems finds the work items with the tag through a WIQL query, then reads their type, state and title in one batch.
func (w *watch) taggedWorkItems(ctx context.Context, proj string) ([]workItem, error) {
	// The tag parameter's pattern has no quote, so it cannot end the string literal.
	query := fmt.Sprintf("SELECT [System.Id] FROM WorkItems WHERE [System.TeamProject] = @project AND [System.Tags] CONTAINS '%s' ORDER BY [System.ChangedDate] DESC", w.tag)
	var resp struct {
		WorkItems []struct {
			ID int `json:"id"`
		} `json:"workItems"`
	}
	if _, err := w.c.do(ctx, request{method: "POST", url: w.c.coreURL(proj, "_apis", "wit", "wiql"), query: url.Values{"$top": {strconv.Itoa(maxTaggedItems)}}, body: map[string]string{"query": query}}, &resp); err != nil {
		return nil, err
	}
	if len(resp.WorkItems) == 0 {
		return nil, nil
	}
	var ids []string
	for _, it := range resp.WorkItems {
		ids = append(ids, strconv.Itoa(it.ID))
	}
	var items listResponse[workItem]
	q := url.Values{"ids": {strings.Join(ids, ",")}, "fields": {"System.WorkItemType,System.State,System.Title,System.Tags"}}
	if err := w.c.get(ctx, w.c.coreURL(proj, "_apis", "wit", "workitems"), q, &items); err != nil {
		return nil, err
	}
	// CONTAINS matches part of a tag, so only an exact tag counts.
	var out []workItem
	for _, it := range items.Value {
		if slices.ContainsFunc(splitTags(it.field("System.Tags")), func(t string) bool { return strings.EqualFold(t, w.tag) }) {
			out = append(out, it)
		}
	}
	return out, nil
}

func taggedWorkItemEvent(proj, tag string, it *workItem, now time.Time) pluginsdk.TriggerEvent {
	return pluginsdk.TriggerEvent{
		Trigger: triggerTagged,
		Target:  pluginsdk.TriggerTarget{Kind: kindWorkItem, Namespace: targetNamespace(proj), Name: strconv.Itoa(it.ID)},
		Facts: map[string]any{
			"condition": "tagged", "kind": kindWorkItemItem, "tag": tag, "id": int64(it.ID),
			"work_item_type": capText(it.field("System.WorkItemType"), pluginsdk.MaxTriggerFactLength),
			"state":          capText(it.field("System.State"), pluginsdk.MaxTriggerFactLength),
		},
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTagged, kindWorkItemItem, proj, strconv.Itoa(it.ID), strings.ToLower(tag)),
		Detail:      it.field("System.Title"),
	}
}

func taggedPullRequestEvent(proj, tag string, pr *pullRequest, now time.Time) pluginsdk.TriggerEvent {
	return pluginsdk.TriggerEvent{
		Trigger: triggerTagged,
		Target:  pluginsdk.TriggerTarget{Kind: kindPullRequest, Namespace: targetNamespace(proj + "/" + pr.Repository.Name), Name: strconv.Itoa(pr.PullRequestID)},
		Facts: map[string]any{
			"condition": "tagged", "kind": kindPullRequestItem, "tag": tag, "id": int64(pr.PullRequestID),
			"repository":    capText(pr.Repository.Name, pluginsdk.MaxTriggerFactLength),
			"target_branch": capText(branchOf(pr.TargetRefName), pluginsdk.MaxTriggerFactLength),
			"draft":         pr.IsDraft,
		},
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTagged, kindPullRequestItem, proj, pr.Repository.ID, strconv.Itoa(pr.PullRequestID), strings.ToLower(tag)),
		Detail:      pr.Title,
	}
}

// targetNamespace escapes a project or project/repository name to the printable ASCII without spaces an event target takes.
func targetNamespace(s string) string {
	return capText(strings.ReplaceAll(url.PathEscape(s), "%2F", "/"), 253)
}
