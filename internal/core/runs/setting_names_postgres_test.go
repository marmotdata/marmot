package runs

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A pipeline stored with a setting whose name its plugin would read differently fails its run with a plain message, before the plugin gets anything.
func TestAStoredPipelineWithAMisreadNameFailsPlainly(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	path := filepath.Join(t.TempDir(), "fakequerier")
	build := exec.CommandContext(ctx, "go", "build", "-o", path, ".")
	build.Dir = "../../plugin/testdata/fakequerier"
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, plugin.ReplaceBinary("fakequerier", path))

	for name, config := range map[string]map[string]any{
		"plain":   {"name": "w"},
		"misread": {"<<": map[string]any{"name": "hidden-value"}},
	} {
		schedule, err := svc.CreateSchedule(ctx, name, "fakequerier", config, "", true, false, false, nil)
		require.NoError(t, err)
		run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
		require.NoError(t, err)
		err = newWorker(svc, &recordingRuns{}, nil, plugin.GetRegistry(), false).executeJob(ctx, run)
		if name == "plain" {
			require.NoError(t, err)
			continue
		}
		require.Error(t, err)
		failed, err := svc.GetJobRun(ctx, run.ID)
		require.NoError(t, err)
		require.NotNil(t, failed.ErrorMessage)
		assert.Contains(t, *failed.ErrorMessage, `cannot be given a setting named "<<"`)
		assert.NotContains(t, *failed.ErrorMessage, "hidden-value")
		assert.NotContains(t, failed.Config, "<<")
	}
}
