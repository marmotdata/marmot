package gitea

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// pollWith runs one poll of a trigger at now and returns what it emitted.
func pollWith(t *testing.T, f *fakeGitea, w *watch) []pluginsdk.TriggerEvent {
	t.Helper()
	var got []pluginsdk.TriggerEvent
	spec := TriggerSpecs()[0]
	if w.trigger == triggerRunFailed {
		spec = TriggerSpecs()[1]
	}
	w.emit = func(ev pluginsdk.TriggerEvent) error {
		ev.Trigger = w.trigger
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		got = append(got, checked)
		return nil
	}
	require.NoError(t, w.pollOnce(context.Background()))
	return got
}

func newTestWatch(t *testing.T, f *fakeGitea, trigger string, params map[string]any, start time.Time) *watch {
	t.Helper()
	w, err := newWatch(trigger, params, nil, func() time.Time { return start })
	require.NoError(t, err)
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	w.config = cfg
	w.c, err = cfg.newAPIClient("test")
	require.NoError(t, err)
	return w
}

func TestIssueLabeledFiresOncePerItemAndLabel(t *testing.T) {
	f := seedFake(t)
	start := t0.Add(-time.Hour)
	w := newTestWatch(t, f, triggerIssueLabeled, map[string]any{"repos": []string{"pipelines"}, "labels": []string{"data-quality"}}, start)

	got := pollWith(t, f, w)
	require.Len(t, got, 1, "issue #2 only: pull request #1's issue entry carries no labels in the fake")
	ev := got[0]
	assert.Equal(t, kindIssue, ev.Target.Kind)
	assert.Equal(t, "analytics/pipelines", ev.Target.Namespace)
	assert.Equal(t, "2", ev.Target.Name)
	assert.Equal(t, "data-quality", ev.Facts["label"])
	assert.Equal(t, int64(2), ev.Facts["number"])
	assert.Equal(t, "Orders double counted", ev.Detail)

	assert.Empty(t, pollWith(t, f, w), "the same issue and label fire once")

	// Something updated before the watch started is not reported.
	late := newTestWatch(t, f, triggerIssueLabeled, map[string]any{"repos": []string{"pipelines"}, "labels": []string{"data-quality"}}, t0.Add(time.Hour))
	assert.Empty(t, pollWith(t, f, late))
}

func TestIssueLabeledKinds(t *testing.T) {
	f := seedFake(t)
	f.repos["pipelines"].issues[0].Labels = []label{{ID: 1, Name: "data-quality"}}
	f.repos["pipelines"].issues[0].UpdatedAt = t0
	w := newTestWatch(t, f, triggerIssueLabeled, map[string]any{"repos": []string{"pipelines"}, "labels": []string{"data-quality"}, "kinds": []string{"pulls"}}, t0.Add(-time.Hour))
	got := pollWith(t, f, w)
	require.Len(t, got, 1)
	assert.Equal(t, kindPullRequest, got[0].Target.Kind)
	assert.Equal(t, "pull", got[0].Facts["kind"])
}

func TestRunFailed(t *testing.T) {
	f := seedFake(t)
	done := t0.Add(time.Minute)
	before := t0.Add(-2 * time.Hour)
	f.repos["pipelines"].runs = []actionRun{
		{ID: 9, DisplayTitle: "Add pipeline", Path: "ci.yml@refs/heads/main", Event: "push", RunNumber: 3, RunAttempt: 1, HeadBranch: "main", HeadSHA: "abc", Status: "failure", CompletedAt: &done},
		{ID: 8, Path: "ci.yml@refs/heads/main", HeadBranch: "main", Status: "failure", CompletedAt: &before},
		{ID: 7, Path: "ci.yml@refs/heads/dev", HeadBranch: "dev", Status: "failure", CompletedAt: &done},
		{ID: 6, Path: "ci.yml@refs/heads/main", HeadBranch: "main", Status: "success", CompletedAt: &done},
	}
	w := newTestWatch(t, f, triggerRunFailed, map[string]any{"repos": []string{"pipelines"}, "branches": []string{"main"}}, t0.Add(-time.Hour))
	got := pollWith(t, f, w)
	require.Len(t, got, 1)
	assert.Equal(t, int64(9), got[0].Facts["run_id"])
	assert.Equal(t, "ci.yml", got[0].Facts["workflow"])
	assert.Equal(t, "Add pipeline", got[0].Detail)
	assert.Empty(t, pollWith(t, f, w))
}

func TestWatchParams(t *testing.T) {
	_, err := newWatch(triggerIssueLabeled, map[string]any{"repos": []string{"pipelines"}}, nil, time.Now)
	assert.Error(t, err, "labels are required")
	_, err = newWatch(triggerRunFailed, map[string]any{}, nil, time.Now)
	assert.Error(t, err, "repos are required")

	f := seedFake(t)
	err = (&Source{}).Watch(context.Background(), f.config(nil), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))

	// Access a token lacks fails the first poll, before any event.
	f.fail["/api/v1/repos/analytics/pipelines/actions/runs"] = 403
	err = (&Source{}).Watch(context.Background(), f.config(nil), triggerRunFailed, map[string]any{"repos": []string{"pipelines"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}
