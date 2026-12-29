package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers poll GitLab and report failed pipelines and newly opened issues
// and merge requests as typed events. They only ever read. Which triggers
// run, and every parameter they take, comes from the runner's own local
// policy, never from Marmot.

const (
	triggerPipelineFailed     = "pipeline_failed"
	triggerIssueOpened        = "issue_opened"
	triggerMergeRequestOpened = "merge_request_opened"

	conditionFailed         = "failed"
	conditionOpened         = "opened"
	conditionReadyForReview = "ready_for_review"

	defaultWatchMinutes = 5
	maxWatchMinutes     = 60
	// watchPageSize is how many of the newest pipelines, issues or merge
	// requests one poll reads per project.
	watchPageSize = 100
	// watchOverlap is how far back each poll reaches past the previous
	// one, so something GitLab records a little late, or a clock a little
	// behind, is not missed; what was already reported is remembered and
	// not sent again.
	watchOverlap = 10 * time.Minute
	// seenFor is how long a reported event is remembered, well past the
	// overlap.
	seenFor = 24 * time.Hour
	// maxWatchProjects bounds the projects one watch polls.
	maxWatchProjects = 50
)

func watchProjectsParam() pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "projects", Description: "Full paths of the projects to watch, such as acme/data/pipelines. Each must be one that discovery includes", Type: pluginsdk.ParamStringList, Required: true, MaxItems: maxWatchProjects, MaxLength: 255, Pattern: projectParam.Pattern}
}

func watchMinutesParam() pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes}
}

func watchLabelsParam(what string) pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "labels", Description: "Only report " + what + " with at least one of these labels, ignoring case. Defaults to every one", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255}
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerPipelineFailed,
			Version: 1,
			Title:   "Pipeline failed",
			Description: "Polls GitLab and fires once each time a pipeline in a watched project ends failed after the watch starts, optionally only on some branches or tags. A retried pipeline that fails again fires again. " +
				"The pipeline's name, which can come from a commit message, travels only as untrusted detail. Needs read_api.",
			Targets:    []pluginsdk.TargetKind{kindPipeline},
			Conditions: []string{conditionFailed},
			Params: []pluginsdk.ToolParam{
				watchProjectsParam(),
				{Name: "refs", Description: "Only report pipelines on these branches or tags, such as main. Defaults to every ref", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255, Pattern: refChars},
				watchMinutesParam(),
			},
		},
		{
			Name:    triggerIssueOpened,
			Version: 1,
			Title:   "Issue opened",
			Description: "Polls GitLab and fires once for each issue opened in a watched project after the watch starts, optionally only for issues with some labels when the poll sees them. " +
				"The title travels only as untrusted detail; the description and comments are never read. Needs read_api.",
			Targets:    []pluginsdk.TargetKind{kindIssue},
			Conditions: []string{conditionOpened},
			Params:     []pluginsdk.ToolParam{watchProjectsParam(), watchLabelsParam("issues"), watchMinutesParam()},
		},
		{
			Name:    triggerMergeRequestOpened,
			Version: 1,
			Title:   "Merge request opened",
			Description: "Polls GitLab and fires once for each merge request in a watched project that is opened, or marked ready, after the watch starts, optionally only for merge requests with some labels when the poll sees them. Drafts fire when they are marked ready. " +
				"The title travels only as untrusted detail; the description, diff and comments are never read. Needs read_api.",
			Targets:    []pluginsdk.TargetKind{kindMergeRequest},
			Conditions: []string{conditionOpened, conditionReadyForReview},
			Params:     []pluginsdk.ToolParam{watchProjectsParam(), watchLabelsParam("merge requests"), watchMinutesParam()},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// watchClock is the clock watches measure against, replaced in tests.
var watchClock = time.Now

// Watch runs one trigger until ctx ends. Anything wrong with its
// parameters or access fails on the first poll, before any event, so a
// runner whose policy asks for something GitLab will not allow learns so
// when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if !slices.ContainsFunc(TriggerSpecs(), func(t pluginsdk.TriggerSpec) bool { return t.Name == trigger }) {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, instance, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	token, err := config.credential()
	if err != nil {
		return err
	}
	w, err := newWatch(config, trigger, params, emit)
	if err != nil {
		return err
	}
	w.c = newClient(instance, token)
	w.c.userAgent = "marmot-plugin-gitlab/triggers"
	return w.run(ctx)
}

// watch polls GitLab for one trigger.
type watch struct {
	c        *client
	config   *Config
	trigger  string
	emit     func(pluginsdk.TriggerEvent) error
	names    []string
	projects []*project
	refs     []string
	labels   []string
	interval time.Duration
	// started is when the watch began: nothing that happened before it
	// fires.
	started time.Time
	// last is when the last poll that read every project began.
	last time.Time
	// seen holds what was already reported and when, so each event fires
	// once.
	seen map[string]time.Time
	// drafts holds the merge requests seen as drafts and when, which fire
	// when marked ready.
	drafts map[string]time.Time
}

func newWatch(config *Config, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) (*watch, error) {
	w := &watch{config: config, trigger: trigger, emit: emit, seen: map[string]time.Time{}, drafts: map[string]time.Time{}}
	w.names, _ = params["projects"].([]string)
	if len(w.names) == 0 {
		return nil, status.Error(codes.InvalidArgument, "projects: name at least one project to watch")
	}
	for _, n := range w.names {
		if !validPath(n) {
			return nil, status.Errorf(codes.InvalidArgument, "projects: %q is not a GitLab project path", n)
		}
		if !config.inDiscovery(n) {
			return nil, status.Errorf(codes.PermissionDenied, "projects: discovery does not include %s", n)
		}
	}
	w.refs, _ = params["refs"].([]string)
	for _, r := range w.refs {
		if err := checkRef(r); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "refs: %v", err)
		}
	}
	labels, _ := params["labels"].([]string)
	for _, l := range labels {
		w.labels = append(w.labels, strings.ToLower(strings.TrimSpace(l)))
	}
	minutes, ok := pluginsdk.ToolRequest{Params: params}.IntParam("interval_minutes")
	if !ok || minutes < 1 {
		minutes = defaultWatchMinutes
	}
	w.interval = time.Duration(minutes) * time.Minute
	w.started = watchClock().UTC()
	return w, nil
}

func (w *watch) run(ctx context.Context) error {
	for _, n := range w.names {
		var p project
		if err := w.c.do(ctx, http.MethodGet, "/projects/"+escapeID(n), nil, nil, &p); err != nil {
			return wireError(fmt.Errorf("reading project %s: %w", n, err))
		}
		w.projects = append(w.projects, &p)
	}
	if err := w.poll(ctx); err != nil {
		return wireError(err)
	}
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A token that stops working ends the watch; anything else is
			// retried at the next poll, reaching back to the last good one.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return wireError(err)
			}
			log.Warn().Err(err).Str("trigger", w.trigger).Msg("GitLab poll failed; trying again at the next poll")
		}
	}
}

// since is the earliest time the current poll reports: the watch's start,
// or the last good poll less the overlap.
func (w *watch) since() time.Time {
	from := w.started
	if !w.last.IsZero() && w.last.Add(-watchOverlap).After(from) {
		from = w.last.Add(-watchOverlap)
	}
	return from
}

func (w *watch) poll(ctx context.Context) error {
	start := watchClock().UTC()
	from := w.since()
	for _, p := range w.projects {
		var err error
		switch w.trigger {
		case triggerPipelineFailed:
			err = w.pollPipelines(ctx, p, from)
		case triggerIssueOpened:
			err = w.pollIssues(ctx, p, from)
		case triggerMergeRequestOpened:
			err = w.pollMergeRequests(ctx, p, from)
		}
		if err != nil {
			return err
		}
	}
	w.last = start
	for _, m := range []map[string]time.Time{w.seen, w.drafts} {
		for k, at := range m {
			if start.Sub(at) > seenFor {
				delete(m, k)
			}
		}
	}
	return nil
}

// fire emits ev unless its key was already reported.
func (w *watch) fire(key string, ev pluginsdk.TriggerEvent) error {
	if _, done := w.seen[key]; done {
		return nil
	}
	ev.Trigger = w.trigger
	if err := w.emit(ev); err != nil {
		return fmt.Errorf("emitting %s: %w", key, err)
	}
	w.seen[key] = watchClock().UTC()
	return nil
}

// fact keeps a value on one line and within the SDK's bound for a fact.
func fact(s string) string {
	return capText(strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))), " "), pluginsdk.MaxTriggerFactLength)
}

// parseTime reads one of GitLab's timestamps, or the zero time.
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func (w *watch) pollPipelines(ctx context.Context, p *project, from time.Time) error {
	var pipelines []pipeline
	query := url.Values{"status": {"failed"}, "updated_after": {from.Format(time.RFC3339)}, "order_by": {"updated_at"}, "sort": {"desc"}, "per_page": {strconv.Itoa(watchPageSize)}}
	if err := w.c.do(ctx, http.MethodGet, projectPath(p)+"/pipelines", query, nil, &pipelines); err != nil {
		return fmt.Errorf("listing the failed pipelines of %s: %w", p.PathWithNamespace, err)
	}
	for i := range pipelines {
		pl := &pipelines[i]
		updated := parseTime(pl.UpdatedAt)
		if pl.ID <= 0 || pl.Status != conditionFailed || updated.IsZero() || updated.Before(from) {
			continue
		}
		if len(w.refs) > 0 && !slices.Contains(w.refs, pl.Ref) {
			continue
		}
		id := strconv.FormatInt(pl.ID, 10)
		stamp := updated.Format(time.RFC3339)
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindPipeline, Namespace: p.PathWithNamespace, Name: id},
			Facts: map[string]any{
				"condition":   conditionFailed,
				"project":     p.PathWithNamespace,
				"pipeline_id": id,
				"iid":         pl.IID,
				"ref":         fact(pl.Ref),
				"tag":         pl.Tag,
				"sha":         fact(pl.SHA),
				"source":      fact(pl.Source),
				"url":         fact(pl.WebURL),
				"updated_at":  stamp,
			},
			ObservedAt: updated,
			// A retry that fails again is a new failure, with a new
			// updated_at.
			Fingerprint: pluginsdk.TriggerFingerprint(triggerPipelineFailed, p.PathWithNamespace, id, stamp),
			Detail:      stripControl(pl.Name),
		}
		if err := w.fire("pipeline:"+p.PathWithNamespace+":"+id+":"+stamp, ev); err != nil {
			return err
		}
	}
	return nil
}

// labelled reports whether names pass the label filter.
func (w *watch) labelled(names []string) bool {
	if len(w.labels) == 0 {
		return true
	}
	return slices.ContainsFunc(names, func(l string) bool { return slices.Contains(w.labels, strings.ToLower(strings.TrimSpace(l))) })
}

func joinLabels(names []string) string {
	out := make([]string, 0, len(names))
	for _, l := range names {
		out = append(out, fact(l))
	}
	return fact(strings.Join(out, ","))
}

func username(u *user) string {
	if u == nil {
		return ""
	}
	return fact(u.Username)
}

func (w *watch) pollIssues(ctx context.Context, p *project, from time.Time) error {
	var issues []issue
	query := url.Values{"confidential": {"false"}, "created_after": {from.Format(time.RFC3339)}, "order_by": {"created_at"}, "sort": {"desc"}, "per_page": {strconv.Itoa(watchPageSize)}}
	if err := w.c.do(ctx, http.MethodGet, projectPath(p)+"/issues", query, nil, &issues); err != nil {
		return fmt.Errorf("listing the issues of %s: %w", p.PathWithNamespace, err)
	}
	for i := range issues {
		is := &issues[i]
		created := parseTime(is.CreatedAt)
		if is.IID <= 0 || confidential(is.Confidential) || created.IsZero() || created.Before(from) || !w.labelled(is.Labels) {
			continue
		}
		iid := strconv.Itoa(is.IID)
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: p.PathWithNamespace, Name: iid},
			Facts: map[string]any{
				"condition":  conditionOpened,
				"project":    p.PathWithNamespace,
				"iid":        int64(is.IID),
				"author":     username(is.Author),
				"labels":     joinLabels(is.Labels),
				"url":        fact(is.WebURL),
				"created_at": created.Format(time.RFC3339),
			},
			ObservedAt:  created,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerIssueOpened, p.PathWithNamespace, iid),
			Detail:      stripControl(is.Title),
		}
		if err := w.fire("issue:"+p.PathWithNamespace+":"+iid, ev); err != nil {
			return err
		}
	}
	return nil
}

func (w *watch) pollMergeRequests(ctx context.Context, p *project, from time.Time) error {
	var mrs []struct {
		mergeRequest
		SHA string `json:"sha"`
	}
	query := url.Values{"state": {"opened"}, "updated_after": {from.Format(time.RFC3339)}, "order_by": {"updated_at"}, "sort": {"desc"}, "per_page": {strconv.Itoa(watchPageSize)}}
	if err := w.c.do(ctx, http.MethodGet, projectPath(p)+"/merge_requests", query, nil, &mrs); err != nil {
		return fmt.Errorf("listing the merge requests of %s: %w", p.PathWithNamespace, err)
	}
	for i := range mrs {
		mr := &mrs[i]
		updated := parseTime(mr.UpdatedAt)
		if mr.IID <= 0 || updated.IsZero() || updated.Before(from) {
			continue
		}
		iid := strconv.Itoa(mr.IID)
		key := "mr:" + p.PathWithNamespace + ":" + iid
		if mr.Draft {
			w.drafts[key] = watchClock().UTC()
			continue
		}
		condition := conditionOpened
		if _, wasDraft := w.drafts[key]; wasDraft {
			condition = conditionReadyForReview
		} else if parseTime(mr.CreatedAt).Before(from) {
			continue
		}
		if !w.labelled(mr.Labels) {
			continue
		}
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindMergeRequest, Namespace: p.PathWithNamespace, Name: iid},
			Facts: map[string]any{
				"condition":     condition,
				"project":       p.PathWithNamespace,
				"iid":           int64(mr.IID),
				"author":        username(mr.Author),
				"labels":        joinLabels(mr.Labels),
				"source_branch": fact(mr.SourceBranch),
				"target_branch": fact(mr.TargetBranch),
				"sha":           fact(mr.SHA),
				"from_fork":     mr.SourceProjectID != 0 && mr.SourceProjectID != p.ID,
				"url":           fact(mr.WebURL),
				"created_at":    parseTime(mr.CreatedAt).Format(time.RFC3339),
			},
			ObservedAt:  updated,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerMergeRequestOpened, p.PathWithNamespace, iid),
			Detail:      stripControl(mr.Title),
		}
		if err := w.fire(key, ev); err != nil {
			return err
		}
		delete(w.drafts, key)
	}
	return nil
}
