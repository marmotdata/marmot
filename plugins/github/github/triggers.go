package github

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

// Triggers poll GitHub and report failed workflow runs and newly opened issues and pull requests as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, never from Marmot.

const (
	triggerWorkflowRunFailed = "workflow_run_failed"
	triggerIssueOpened       = "issue_opened"
	triggerPullRequestOpened = "pull_request_opened"

	conditionOpened         = "opened"
	conditionReadyForReview = "ready_for_review"

	defaultWatchMinutes = 5
	maxWatchMinutes     = 60
	// watchPageSize is how many of the newest runs, issues or pull requests one poll reads per repository and query.
	watchPageSize = 100
	// watchOverlap is how far back each poll reaches past the previous one, so something GitHub indexes a little late, or a clock a little behind, is not missed; what was already reported is remembered and not sent again.
	watchOverlap = 10 * time.Minute
	// seenFor is how long a reported event is remembered, well past the overlap.
	seenFor = 24 * time.Hour
	// maxWatchRepos bounds the repositories one watch polls.
	maxWatchRepos = 50
)

// failedConclusions are the conclusions workflow_run_failed reports, each its own condition.
var failedConclusions = []string{"failure", "timed_out"}

func watchReposParam() pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "repositories", Description: "Names of the repositories to watch, under the configured owner. Each must be one that discovery includes", Type: pluginsdk.ParamStringList, Required: true, MaxItems: maxWatchRepos, MaxLength: 100, Pattern: repoParam.Pattern}
}

func watchMinutesParam() pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes}
}

func watchLabelsParam(what string) pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: "labels", Description: "Only report " + what + " with at least one of these labels, ignoring case. Defaults to every one", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxLabelName}
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerWorkflowRunFailed,
			Version: 1,
			Title:   "Workflow run failed",
			Description: "Polls GitHub Actions and fires once for each attempt of a workflow run in a watched repository that ends failed or timed out after the watch starts, optionally only for some workflow files or branches. A rerun that fails again fires again. " +
				"The run's title, from a commit message or pull request title, travels only as untrusted detail. Needs Actions: read.",
			Targets:    []pluginsdk.TargetKind{kindWorkflowRun},
			Conditions: failedConclusions,
			Params: []pluginsdk.ToolParam{
				watchReposParam(),
				{Name: "workflows", Description: "Only report runs of these workflow files under .github/workflows, such as ci.yml. Defaults to every workflow", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 105, Pattern: workflowParam.Pattern},
				{Name: "branches", Description: "Only report runs on these branches, such as main. Defaults to every branch", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255, Pattern: refChars},
				watchMinutesParam(),
			},
		},
		{
			Name:    triggerIssueOpened,
			Version: 1,
			Title:   "Issue opened",
			Description: "Polls GitHub and fires once for each issue opened in a watched repository after the watch starts, optionally only for issues with some labels when the poll sees them. Pull requests are left to pull_request_opened. " +
				"The title travels only as untrusted detail; the body and comments are never read. Needs Issues: read.",
			Targets:    []pluginsdk.TargetKind{kindIssue},
			Conditions: []string{conditionOpened},
			Params:     []pluginsdk.ToolParam{watchReposParam(), watchLabelsParam("issues"), watchMinutesParam()},
		},
		{
			Name:    triggerPullRequestOpened,
			Version: 1,
			Title:   "Pull request opened",
			Description: "Polls GitHub and fires once for each pull request in a watched repository that is opened, or marked ready for review, after the watch starts, optionally only for pull requests with some labels when the poll sees them. Drafts fire when they are marked ready. " +
				"The title travels only as untrusted detail; the body, diff and comments are never read. Needs Pull requests: read.",
			Targets:    []pluginsdk.TargetKind{kindPullRequest},
			Conditions: []string{conditionOpened, conditionReadyForReview},
			Params:     []pluginsdk.ToolParam{watchReposParam(), watchLabelsParam("pull requests"), watchMinutesParam()},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// watchClock is the clock watches measure against, replaced in tests.
var watchClock = time.Now

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something GitHub will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if !slices.ContainsFunc(TriggerSpecs(), func(t pluginsdk.TriggerSpec) bool { return t.Name == trigger }) {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	if err := config.Validate(); err != nil {
		return err
	}
	w, err := newWatch(config, trigger, params, emit)
	if err != nil {
		return err
	}
	if w.c, err = config.newAPIClient(config.triggerPermissions(trigger), "marmot-plugin-github/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// watch polls GitHub for one trigger.
type watch struct {
	c         *client
	config    *Config
	trigger   string
	emit      func(pluginsdk.TriggerEvent) error
	names     []string
	repos     []*repository
	workflows []string
	branches  []string
	labels    []string
	interval  time.Duration
	// started is when the watch began: nothing that happened before it fires.
	started time.Time
	// last is when the last poll that read every repository began.
	last time.Time
	// seen holds what was already reported and when, so each event fires once.
	seen map[string]time.Time
	// drafts holds the pull requests seen as drafts and when, which fire when marked ready.
	drafts map[string]time.Time
}

func newWatch(config *Config, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) (*watch, error) {
	w := &watch{config: config, trigger: trigger, emit: emit, seen: map[string]time.Time{}, drafts: map[string]time.Time{}}
	w.names, _ = params["repositories"].([]string)
	if len(w.names) == 0 {
		return nil, status.Error(codes.InvalidArgument, "repositories: name at least one repository to watch")
	}
	for _, n := range w.names {
		if !validRepoName(n) {
			return nil, status.Errorf(codes.InvalidArgument, "repositories: %q is not a repository name", n)
		}
	}
	w.workflows, _ = params["workflows"].([]string)
	for _, wf := range w.workflows {
		if !workflowFilePattern.MatchString(wf) {
			return nil, status.Errorf(codes.InvalidArgument, "workflows: %q is not a workflow file name such as ci.yml", wf)
		}
	}
	w.branches, _ = params["branches"].([]string)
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
	// The repositories are checked against the discovery settings once, before the first poll, so a watch never reads one discovery would leave out.
	for _, n := range w.names {
		r, err := repositoryInScope(ctx, w.c, w.config, n)
		if err != nil {
			return wireError(err)
		}
		w.repos = append(w.repos, r)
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
			// A token that stops working ends the watch; anything else is retried at the next poll, reaching back to the last good one.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return wireError(err)
			}
			log.Warn().Err(err).Str("trigger", w.trigger).Msg("GitHub poll failed; trying again at the next poll")
		}
	}
}

// since is the earliest time the current poll reports: the watch's start, or the last good poll less the overlap.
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
	for _, r := range w.repos {
		var err error
		switch w.trigger {
		case triggerWorkflowRunFailed:
			err = w.pollRuns(ctx, r, from)
		case triggerIssueOpened:
			err = w.pollIssues(ctx, r, from)
		case triggerPullRequestOpened:
			err = w.pollPullRequests(ctx, r, from)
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

func (w *watch) pollRuns(ctx context.Context, r *repository, from time.Time) error {
	paths := []string{repoPath(w.config.Owner, r.Name) + "/actions/runs"}
	if len(w.workflows) > 0 {
		paths = paths[:0]
		for _, wf := range w.workflows {
			paths = append(paths, repoPath(w.config.Owner, r.Name)+"/actions/workflows/"+url.PathEscape(wf)+"/runs")
		}
	}
	for _, path := range paths {
		for _, conclusion := range failedConclusions {
			var page workflowRunPage
			if err := w.c.do(ctx, "GET", path, url.Values{"status": {conclusion}, "per_page": {strconv.Itoa(watchPageSize)}}, nil, &page); err != nil {
				return fmt.Errorf("listing the %s workflow runs of %s: %w", conclusion, r.FullName, err)
			}
			for i := range page.WorkflowRuns {
				run := &page.WorkflowRuns[i]
				if run.Status != "completed" || run.Conclusion != conclusion || run.UpdatedAt.Before(from) {
					continue
				}
				if len(w.workflows) > 0 && !slices.Contains(w.workflows, workflowFile(run.Path)) {
					continue
				}
				if len(w.branches) > 0 && !slices.Contains(w.branches, run.HeadBranch) {
					continue
				}
				attempt := strconv.FormatInt(max(run.RunAttempt, 1), 10)
				id := strconv.FormatInt(run.ID, 10)
				facts := map[string]any{
					"condition":   conclusion,
					"repository":  r.FullName,
					"run_id":      id,
					"run_attempt": max(run.RunAttempt, 1),
					"run_number":  run.RunNumber,
					"workflow":    capText(run.Path, pluginsdk.MaxTriggerFactLength),
					"event":       capText(run.Event, pluginsdk.MaxTriggerFactLength),
					"head_branch": capText(stripAll(run.HeadBranch), pluginsdk.MaxTriggerFactLength),
					"head_sha":    run.HeadSHA,
					"url":         capText(run.HTMLURL, pluginsdk.MaxTriggerFactLength),
					"updated_at":  run.UpdatedAt.UTC().Format(time.RFC3339),
				}
				ev := pluginsdk.TriggerEvent{
					Target:      pluginsdk.TriggerTarget{Kind: kindWorkflowRun, Namespace: r.FullName, Name: id},
					Facts:       facts,
					ObservedAt:  run.UpdatedAt.UTC(),
					Fingerprint: pluginsdk.TriggerFingerprint(triggerWorkflowRunFailed, r.FullName, id, attempt),
					Detail:      stripControl(run.DisplayTitle),
				}
				if err := w.fire("run:"+r.FullName+":"+id+":"+attempt, ev); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// stripAll drops every control character, tab and newline included, so a fact stays one line.
func stripAll(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// labelled reports whether names pass the label filter.
func (w *watch) labelled(names []label) bool {
	if len(w.labels) == 0 {
		return true
	}
	return slices.ContainsFunc(names, func(l label) bool { return slices.Contains(w.labels, strings.ToLower(strings.TrimSpace(l.Name))) })
}

func joinLabels(names []label) string {
	out := make([]string, 0, len(names))
	for _, l := range names {
		out = append(out, stripAll(l.Name))
	}
	return capText(strings.Join(out, ","), pluginsdk.MaxTriggerFactLength)
}

func (w *watch) pollIssues(ctx context.Context, r *repository, from time.Time) error {
	var issues []issue
	query := url.Values{"state": {"all"}, "sort": {"created"}, "direction": {"desc"}, "since": {from.Format(time.RFC3339)}, "per_page": {strconv.Itoa(watchPageSize)}}
	if err := w.c.do(ctx, "GET", repoPath(w.config.Owner, r.Name)+"/issues", query, nil, &issues); err != nil {
		return fmt.Errorf("listing the issues of %s: %w", r.FullName, err)
	}
	for i := range issues {
		is := &issues[i]
		// One opened before from was opened before the last good poll's window, which reported it.
		if is.PullRequest != nil || is.Number <= 0 || is.CreatedAt.Before(from) || !w.labelled(is.Labels) {
			continue
		}
		number := strconv.Itoa(is.Number)
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindIssue, Namespace: r.FullName, Name: number},
			Facts: map[string]any{
				"condition":  conditionOpened,
				"repository": r.FullName,
				"number":     int64(is.Number),
				"author":     capText(is.User.Login, pluginsdk.MaxTriggerFactLength),
				"labels":     joinLabels(is.Labels),
				"url":        capText(is.HTMLURL, pluginsdk.MaxTriggerFactLength),
				"created_at": is.CreatedAt.UTC().Format(time.RFC3339),
			},
			ObservedAt:  is.CreatedAt.UTC(),
			Fingerprint: pluginsdk.TriggerFingerprint(triggerIssueOpened, r.FullName, number),
			Detail:      stripControl(is.Title),
		}
		if err := w.fire("issue:"+r.FullName+":"+number, ev); err != nil {
			return err
		}
	}
	return nil
}

// watchedPullRequest is a pull request as the list endpoint returns it, with what the trigger filters on.
type watchedPullRequest struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	HTMLURL   string    `json:"html_url"`
	Draft     bool      `json:"draft"`
	User      account   `json:"user"`
	Labels    []label   `json:"labels"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Head      prBranch  `json:"head"`
	Base      prBranch  `json:"base"`
}

func (w *watch) pollPullRequests(ctx context.Context, r *repository, from time.Time) error {
	var prs []watchedPullRequest
	query := url.Values{"state": {"open"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {strconv.Itoa(watchPageSize)}}
	if err := w.c.do(ctx, "GET", repoPath(w.config.Owner, r.Name)+"/pulls", query, nil, &prs); err != nil {
		return fmt.Errorf("listing the pull requests of %s: %w", r.FullName, err)
	}
	for i := range prs {
		pr := &prs[i]
		if pr.Number <= 0 || pr.UpdatedAt.Before(from) {
			continue
		}
		number := strconv.Itoa(pr.Number)
		key := "pr:" + r.FullName + ":" + number
		if pr.Draft {
			w.drafts[key] = watchClock().UTC()
			continue
		}
		condition := conditionOpened
		_, wasDraft := w.drafts[key]
		if wasDraft {
			condition = conditionReadyForReview
		} else if pr.CreatedAt.Before(from) {
			continue
		}
		if !w.labelled(pr.Labels) {
			continue
		}
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindPullRequest, Namespace: r.FullName, Name: number},
			Facts: map[string]any{
				"condition":   condition,
				"repository":  r.FullName,
				"number":      int64(pr.Number),
				"author":      capText(pr.User.Login, pluginsdk.MaxTriggerFactLength),
				"labels":      joinLabels(pr.Labels),
				"head_branch": capText(stripAll(pr.Head.Ref), pluginsdk.MaxTriggerFactLength),
				"base_branch": capText(stripAll(pr.Base.Ref), pluginsdk.MaxTriggerFactLength),
				"head_sha":    pr.Head.SHA,
				"url":         capText(pr.HTMLURL, pluginsdk.MaxTriggerFactLength),
				"created_at":  pr.CreatedAt.UTC().Format(time.RFC3339),
			},
			ObservedAt:  pr.UpdatedAt.UTC(),
			Fingerprint: pluginsdk.TriggerFingerprint(triggerPullRequestOpened, r.FullName, number),
			Detail:      stripControl(pr.Title),
		}
		if err := w.fire(key, ev); err != nil {
			return err
		}
		delete(w.drafts, key)
	}
	return nil
}
