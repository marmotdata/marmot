package runs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPipelineMadeManualIsNeverDue(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	schedules := NewScheduleService(repo)
	p, err := schedules.CreateSchedule(ctx, "made-manual", "postgresql", map[string]any{}, "0 2 * * *", true, false, false, nil)
	require.NoError(t, err)
	require.NoError(t, schedules.UpdateScheduleNextRun(ctx, p.ID, time.Now().Add(-time.Minute)))
	due := func() []string {
		var names []string
		all, err := schedules.GetSchedulesDueForRun(ctx, 1000)
		require.NoError(t, err)
		for _, s := range all {
			names = append(names, s.Name)
		}
		return names
	}
	assert.Contains(t, due(), "made-manual")
	_, err = schedules.UpdateSchedule(ctx, p.ID, p.Name, p.PluginID, p.Config, "", true, false, false)
	require.NoError(t, err)
	assert.NotContains(t, due(), "made-manual", "it has no next time, so it would be due for ever")

	p, err = schedules.UpdateSchedule(ctx, p.ID, p.Name, p.PluginID, p.Config, "0 3 * * *", true, false, false)
	require.NoError(t, err)
	assert.NotContains(t, due(), "made-manual", "it waits for its new time")
	require.NotNil(t, p.NextRunAt)
	assert.True(t, p.NextRunAt.After(time.Now()))
}
