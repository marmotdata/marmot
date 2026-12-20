package gitea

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

// Triggers watch Gitea and report what needs someone as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerIssueLabeled = "issue_labeled"
	triggerRunFailed    = "workflow_run_failed"

	kindsIssues = "issues"
	kindsPulls  = "pulls"

	conditionLabeled = "labeled"
	conditionFailed  = "failed"

	defaultPollSeconds = 60
	// maxPolled bounds the items one poll reads from one repository.
	maxPolled = 500
)

var (
	issueKinds   = []string{kindsIssues, kindsPulls}
	repoListItem = pluginsdk.ToolParam{Name: "repos", Description: "Repositories to watch, by name under the configured owner", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 100, Pattern: `[A-Za-z0-9._-]+`}
	pollParam    = pluginsdk.ToolParam{Name: "poll_seconds", Description: "How often to ask Gitea. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 3600}
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerIssueLabeled,
			Version: 1,
			Title:   "Issue or pull request labelled",
			Description: "Fires once per open issue or pull request in a watched repository that carries one of the watched labels, the first time it is seen updated after the watch starts. " +
				"The title travels only as untrusted detail.",
			Targets:    []pluginsdk.TargetKind{kindIssue, kindPullRequest},
			Conditions: []string{conditionLabeled},
			Params: []pluginsdk.ToolParam{
				repoListItem,
				{Name: "labels", Description: "Label names to watch for", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 32, MaxLength: 100, Pattern: labelChars},
				{Name: "kinds", Description: "Whether to watch issues, pull requests or both. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(issueKinds), Enum: issueKinds},
				pollParam,
			},
		},
		{
			Name:    triggerRunFailed,
			Version: 1,
			Title:   "Actions run failed",
			Description: "Fires once per Actions workflow run in a watched repository that ends in failure after the watch starts. Needs a server with the Actions runs API. " +
				"The run's title travels only as untrusted detail.",
			Targets:    []pluginsdk.TargetKind{kindRepository},
			Conditions: []string{conditionFailed},
			Params: []pluginsdk.ToolParam{
				repoListItem,
				{Name: "branches", Description: "Only report runs on these branches. Defaults to every branch", Type: pluginsdk.ParamStringList, MaxItems: 32, MaxLength: 255, Pattern: refChars},
				pollParam,
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Gitea will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerIssueLabeled && trigger != triggerRunFailed {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newWatch(trigger, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = config.newAPIClient("marmot-plugin-gitea/triggers"); err != nil {
		return err
	}
	w.config = config
	return w.run(ctx)
}

// watch polls Gitea for one trigger.
type watch struct {
	trigger  string
	c        *client
	config   *Config
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	repos    []string
	labels   []string
	kinds    []string
	branches []string
	poll     time.Duration
	// since is when the watch started; only what changed after it is reported.
	since time.Time
	// fired holds what was already reported, so each fires once.
	fired map[string]bool
}

func newWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*watch, error) {
	repos := listParam(params, "repos", nil)
	if len(repos) == 0 {
		return nil, status.Error(codes.InvalidArgument, "repos: name at least one repository to watch")
	}
	for _, r := range repos {
		if !validRepoName(r) {
			return nil, status.Errorf(codes.InvalidArgument, "repos: %q is not a repository name", r)
		}
	}
	w := &watch{
		trigger:  trigger,
		emit:     emit,
		now:      now,
		repos:    repos,
		labels:   listParam(params, "labels", nil),
		kinds:    listParam(params, "kinds", issueKinds),
		branches: listParam(params, "branches", nil),
		poll:     defaultPollSeconds * time.Second,
		since:    now().UTC().Truncate(time.Second),
		fired:    map[string]bool{},
	}
	if trigger == triggerIssueLabeled && len(w.labels) == 0 {
		return nil, status.Error(codes.InvalidArgument, "labels: name at least one label to watch for")
	}
	if seconds, ok := (pluginsdk.ToolRequest{Params: params}).IntParam("poll_seconds"); ok {
		w.poll = time.Duration(seconds) * time.Second
	}
	return w, nil
}

func listParam(params map[string]any, name string, all []string) []string {
	switch l := params[name].(type) {
	case []string:
		if len(l) > 0 {
			return l
		}
	case []any:
		var out []string
		for _, v := range l {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return all
}

func (w *watch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusNotFound {
			return status.Error(codes.PermissionDenied, err.Error())
		}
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
			log.Warn().Err(err).Msg("Gitea poll failed; trying again at the next poll")
		}
	}
}

func (w *watch) pollOnce(ctx context.Context) error {
	for _, repo := range w.repos {
		var err error
		if w.trigger == triggerIssueLabeled {
			err = w.pollLabeled(ctx, repo)
		} else {
			err = w.pollRuns(ctx, repo)
		}
		if err != nil {
			return fmt.Errorf("repository %s: %w", repo, err)
		}
	}
	return nil
}

func (w *watch) pollLabeled(ctx context.Context, repo string) error {
	path := repoPath(w.config.Owner, repo)
	for _, kind := range w.kinds {
		q := url.Values{"state": {"open"}, "type": {kind}, "since": {w.since.Format(time.RFC3339)}}
		items, err := firstPages[issue](ctx, w.c, path+"/issues", q, maxPolled)
		if err != nil {
			return err
		}
		for i := range items {
			is := &items[i]
			// Older servers ignore type, so the kind is checked here too.
			if (is.PullRequest != nil) != (kind == kindsPulls) || is.UpdatedAt.Before(w.since) {
				continue
			}
			for _, l := range labelNames(is.Labels) {
				if !slices.Contains(w.labels, l) {
					continue
				}
				key := repo + "#" + strconv.FormatInt(is.Number, 10) + ":" + l
				if w.fired[key] {
					continue
				}
				targetKind := kindIssue
				if is.PullRequest != nil {
					targetKind = kindPullRequest
				}
				ev := pluginsdk.TriggerEvent{
					Target: pluginsdk.TriggerTarget{Kind: targetKind, Namespace: w.config.Owner + "/" + repo, Name: strconv.FormatInt(is.Number, 10)},
					Facts: map[string]any{
						"condition":  conditionLabeled,
						"repository": w.config.Owner + "/" + repo,
						"number":     is.Number,
						"label":      capText(l, pluginsdk.MaxTriggerFactLength),
						"kind":       strings.TrimSuffix(kind, "s"),
						"author":     capText(is.User.Login, pluginsdk.MaxTriggerFactLength),
					},
					ObservedAt:  is.UpdatedAt,
					Fingerprint: pluginsdk.TriggerFingerprint(triggerIssueLabeled, w.config.Owner, repo, strconv.FormatInt(is.Number, 10), l),
					Detail:      oneLine(is.Title),
				}
				if err := w.emit(ev); err != nil {
					return err
				}
				w.fired[key] = true
			}
		}
	}
	return nil
}

type actionRun struct {
	ID           int64      `json:"id"`
	DisplayTitle string     `json:"display_title"`
	Path         string     `json:"path"`
	Event        string     `json:"event"`
	RunNumber    int64      `json:"run_number"`
	RunAttempt   int64      `json:"run_attempt"`
	HeadBranch   string     `json:"head_branch"`
	HeadSHA      string     `json:"head_sha"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	CompletedAt  *time.Time `json:"completed_at"`
	HTMLURL      string     `json:"html_url"`
}

// failed reports whether a run ended in failure. Gitea reports the outcome as the status, as some servers do, or as the conclusion.
func (r *actionRun) failed() bool {
	return r.Status == "failure" || r.Conclusion == "failure"
}

func (w *watch) pollRuns(ctx context.Context, repo string) error {
	path := repoPath(w.config.Owner, repo)
	var page struct {
		WorkflowRuns []actionRun `json:"workflow_runs"`
	}
	q := url.Values{"status": {"failure"}, "limit": {strconv.Itoa(pageSize)}, "page": {"1"}}
	if err := w.c.get(ctx, path+"/actions/runs", q, &page); err != nil {
		return err
	}
	for i := range page.WorkflowRuns {
		run := &page.WorkflowRuns[i]
		if !run.failed() || run.CompletedAt == nil || run.CompletedAt.Before(w.since) {
			continue
		}
		if len(w.branches) > 0 && !slices.Contains(w.branches, run.HeadBranch) {
			continue
		}
		key := repo + ":" + strconv.FormatInt(run.ID, 10) + ":" + strconv.FormatInt(run.RunAttempt, 10)
		if w.fired[key] {
			continue
		}
		workflowFile, _, _ := strings.Cut(run.Path, "@")
		ev := pluginsdk.TriggerEvent{
			Target: pluginsdk.TriggerTarget{Kind: kindRepository, Namespace: w.config.Owner, Name: repo},
			Facts: map[string]any{
				"condition":  conditionFailed,
				"repository": w.config.Owner + "/" + repo,
				"run_id":     run.ID,
				"run_number": run.RunNumber,
				"attempt":    run.RunAttempt,
				"workflow":   capText(oneLine(workflowFile), pluginsdk.MaxTriggerFactLength),
				"branch":     capText(oneLine(run.HeadBranch), pluginsdk.MaxTriggerFactLength),
				"commit_sha": capText(run.HeadSHA, pluginsdk.MaxTriggerFactLength),
				"event":      capText(oneLine(run.Event), pluginsdk.MaxTriggerFactLength),
			},
			ObservedAt:  *run.CompletedAt,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerRunFailed, w.config.Owner, repo, strconv.FormatInt(run.ID, 10), strconv.FormatInt(run.RunAttempt, 10)),
			Detail:      oneLine(run.DisplayTitle),
		}
		if err := w.emit(ev); err != nil {
			return err
		}
		w.fired[key] = true
	}
	return nil
}
