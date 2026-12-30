package runs

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingInstalls is a PluginVersions that cannot install anything.
type failingInstalls struct {
	asked []string
}

func (f *failingInstalls) EnsureInstalled(_ context.Context, pluginID, source, by string) error {
	f.asked = append(f.asked, pluginID+" "+source+" "+by)
	return errors.New("downloads are off")
}

func (f *failingInstalls) EnsureCurrent(context.Context, string) error { return nil }

// A run installs its core plugin before anything else, and a plugin that cannot be installed fails the run saying so.
func TestWorker_InstallsThePluginBeforeRunning(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	pluginID := "notinstalled" + uuid.NewString()[:8]
	schedule, err := svc.CreateSchedule(ctx, "install-"+uuid.NewString()[:8], pluginID, map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)

	versions := &failingInstalls{}
	w := newWorker(svc, &recordingRuns{}, nil, nil, false)
	w.versions = versions
	assert.Error(t, w.executeJob(ctx, run))
	assert.Equal(t, []string{pluginID + " pipeline scheduler"}, versions.asked)

	got, err := svc.GetJobRun(ctx, run.ID)
	require.NoError(t, err)
	require.NotNil(t, got.ErrorMessage)
	assert.Contains(t, *got.ErrorMessage, "could not be installed: downloads are off")
}
