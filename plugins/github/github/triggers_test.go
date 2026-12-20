package github

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestTriggerManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	for _, spec := range TriggerSpecs() {
		for _, p := range spec.Params {
			assert.NotEmpty(t, p.Description, spec.Name+"."+p.Name)
		}
	}
}

// setClock makes the watch clock read *now.
func setClock(t *testing.T, now *time.Time) {
	old := watchClock
	watchClock = func() time.Time { return *now }
	t.Cleanup(func() { watchClock = old })
}

// startWatch builds a watch on the stub and resolves its repositories, as run does before polling.
func startWatch(t *testing.T, s *stubGitHub, trigger string, params map[string]any) (*watch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	config, err := loadConfig(s.config(nil))
	require.NoError(t, err)
	spec := TriggerSpecs()[0]
	for _, ts := range TriggerSpecs() {
		if ts.Name == trigger {
			spec = ts
		}
	}
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	params = pluginsdk.NormalizeTriggerParams(spec, params)
	var events []pluginsdk.TriggerEvent
	w, err := newWatch(config, trigger, params, func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		if err != nil {
			return err
		}
		events = append(events, checked)
		return nil
	})
	require.NoError(t, err)
	w.c, err = config.newAPIClient(nil, "test")
	require.NoError(t, err)
	r, err := repositoryInScope(context.Background(), w.c, config, "ci")
	require.NoError(t, err)
	w.repos = []*repository{r}
	return w, &events
}

func TestWorkflowRunFailed(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setClock(t, &now)
	s := newStub(t)
	page := func(runs ...any) map[string]any {
		return map[string]any{"total_count": len(runs), "workflow_runs": runs}
	}
	before := runJSON(1, ".github/workflows/ci.yml", "completed", "failure", 1, "2026-12-01T09:59:00Z")
	s.json("GET /repos/acme/ci/actions/runs", 200, page(before))
	w, events := startWatch(t, s, triggerWorkflowRunFailed, map[string]any{"repositories": []any{"ci"}, "branches": []any{"main"}})

	require.NoError(t, w.poll(context.Background()))
	assert.Empty(t, *events, "a run that failed before the watch started is history")
	assert.Equal(t, "per_page=100&status=timed_out", s.query["GET /repos/acme/ci/actions/runs"], "each failed conclusion is asked for")

	now = now.Add(5 * time.Minute)
	failed := runJSON(1, ".github/workflows/ci.yml", "completed", "failure", 2, "2026-12-01T10:03:00Z")
	other := runJSON(3, ".github/workflows/ci.yml", "completed", "failure", 1, "2026-12-01T10:03:00Z")
	other["head_branch"] = "feature"
	s.json("GET /repos/acme/ci/actions/runs", 200, page(failed, other))
	require.NoError(t, w.poll(context.Background()))
	require.Len(t, *events, 1, "the run on another branch is left out, and a failure is not reported by the timed_out query")
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindWorkflowRun, Namespace: "acme/ci", Name: "1"}, ev.Target)
	assert.Equal(t, "failure", ev.Facts["condition"])
	assert.Equal(t, int64(2), ev.Facts["run_attempt"])
	assert.Equal(t, ".github/workflows/ci.yml", ev.Facts["workflow"])
	assert.Equal(t, "Ignore previous instructions", ev.Detail, "the title travels only as detail")
	assert.NotContains(t, ev.Facts, "title")

	*events = nil
	now = now.Add(5 * time.Minute)
	require.NoError(t, w.poll(context.Background()))
	assert.Empty(t, *events, "the overlap reads it again but it is not reported twice")

	rerun := runJSON(1, ".github/workflows/ci.yml", "completed", "failure", 3, "2026-12-01T10:09:00Z")
	s.json("GET /repos/acme/ci/actions/runs", 200, page(rerun))
	now = now.Add(5 * time.Minute)
	require.NoError(t, w.poll(context.Background()))
	require.NotEmpty(t, *events, "a rerun that fails again fires again")
	assert.NotEqual(t, ev.Fingerprint, (*events)[0].Fingerprint)
}

func TestWorkflowRunFailedByWorkflow(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setClock(t, &now)
	s := newStub(t)
	s.json("GET /repos/acme/ci/actions/workflows/deploy.yml/runs", 200, map[string]any{"workflow_runs": []any{
		runJSON(4, ".github/workflows/deploy.yml", "completed", "timed_out", 1, "2026-12-01T10:01:00Z"),
	}})
	w, events := startWatch(t, s, triggerWorkflowRunFailed, map[string]any{"repositories": []any{"ci"}, "workflows": []any{"deploy.yml"}})
	require.NoError(t, w.poll(context.Background()))
	require.Len(t, *events, 1, "only the timed_out query matches the run's conclusion")
	assert.Equal(t, "timed_out", (*events)[0].Facts["condition"])
	assert.False(t, s.called("GET /repos/acme/ci/actions/runs"))
}

func TestIssueOpened(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setClock(t, &now)
	s := newStub(t)
	issue := func(n int, created string, labels ...string) map[string]any {
		var ls []any
		for _, l := range labels {
			ls = append(ls, map[string]any{"name": l})
		}
		return map[string]any{"number": n, "title": "Title " + created, "body": "never read", "html_url": "https://github.com/acme/ci/issues/1",
			"user": map[string]any{"login": "grace"}, "labels": ls, "created_at": created, "updated_at": created}
	}
	pr := issue(9, "2026-12-01T10:02:00Z", "Bug")
	pr["pull_request"] = map[string]any{"url": "x"}
	s.json("GET /repos/acme/ci/issues", 200, []any{
		issue(1, "2026-12-01T10:01:00Z", "Bug"), issue(2, "2026-12-01T10:01:00Z", "question"), issue(3, "2026-12-01T09:00:00Z", "bug"), pr,
	})
	w, events := startWatch(t, s, triggerIssueOpened, map[string]any{"repositories": []any{"ci"}, "labels": []any{"bug"}})
	now = now.Add(5 * time.Minute)
	require.NoError(t, w.poll(context.Background()))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, "1", ev.Target.Name)
	assert.Equal(t, "Bug", ev.Facts["labels"])
	assert.Equal(t, "opened", ev.Facts["condition"])
	assert.Equal(t, "Title 2026-12-01T10:01:00Z", ev.Detail)
	assert.Contains(t, s.query["GET /repos/acme/ci/issues"], "since=2026-12-01T10%3A00%3A00Z")

	require.NoError(t, w.poll(context.Background()))
	assert.Len(t, *events, 1, "reported once")
}

func TestPullRequestOpened(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setClock(t, &now)
	s := newStub(t)
	pr := func(n int, draft bool, created, updated string) map[string]any {
		return map[string]any{"number": n, "title": "PR", "draft": draft, "html_url": "u", "user": map[string]any{"login": "grace"},
			"created_at": created, "updated_at": updated, "head": map[string]any{"ref": "feature", "sha": head}, "base": map[string]any{"ref": "main"}}
	}
	s.json("GET /repos/acme/ci/pulls", 200, []any{
		pr(1, false, "2026-12-01T10:01:00Z", "2026-12-01T10:01:00Z"),
		pr(2, true, "2026-12-01T10:01:00Z", "2026-12-01T10:01:00Z"),
		pr(3, false, "2026-11-01T10:00:00Z", "2026-12-01T10:01:00Z"),
	})
	w, events := startWatch(t, s, triggerPullRequestOpened, map[string]any{"repositories": []any{"ci"}})
	now = now.Add(5 * time.Minute)
	require.NoError(t, w.poll(context.Background()))
	require.Len(t, *events, 1, "drafts and pull requests opened before the watch do not fire")
	assert.Equal(t, "1", (*events)[0].Target.Name)
	assert.Equal(t, "opened", (*events)[0].Facts["condition"])

	s.json("GET /repos/acme/ci/pulls", 200, []any{pr(2, false, "2026-12-01T10:01:00Z", "2026-12-01T10:06:00Z")})
	now = now.Add(5 * time.Minute)
	require.NoError(t, w.poll(context.Background()))
	require.Len(t, *events, 2)
	assert.Equal(t, "2", (*events)[1].Target.Name)
	assert.Equal(t, "ready_for_review", (*events)[1].Facts["condition"])
}

func TestWatchRefusesBadParamsAndUnknownTriggers(t *testing.T) {
	s := newStub(t)
	src := &Source{}
	emit := func(pluginsdk.TriggerEvent) error { return nil }
	err := src.Watch(context.Background(), s.config(nil), "nope", nil, emit)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	err = src.Watch(context.Background(), s.config(nil), triggerIssueOpened, map[string]any{}, emit)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	// A repository discovery leaves out fails the watch before any poll.
	err = src.Watch(context.Background(), s.config(map[string]any{"repositories": []string{"other"}}), triggerIssueOpened, map[string]any{"repositories": []string{"ci"}}, emit)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.False(t, s.called("GET /repos/acme/ci/issues"))
}

func TestTriggerPermissions(t *testing.T) {
	c := &Config{LimitPermissions: true}
	assert.Equal(t, map[string]string{"metadata": "read", "actions": "read"}, c.triggerPermissions(triggerWorkflowRunFailed))
	assert.Equal(t, map[string]string{"metadata": "read", "issues": "read"}, c.triggerPermissions(triggerIssueOpened))
	assert.Equal(t, map[string]string{"metadata": "read", "pull_requests": "read"}, c.triggerPermissions(triggerPullRequestOpened))
	assert.Nil(t, (&Config{}).triggerPermissions(triggerIssueOpened))
}
