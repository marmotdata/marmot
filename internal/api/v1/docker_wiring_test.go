package v1

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestDockerIsCatalogedOnceAndStaysAway(t *testing.T) {
	db := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	start := func(endpoint string) []*runs.Schedule {
		require.NoError(t, connectDocker(t.Context(), endpoint, schedules, settings.NewPostgresStore(db)))
		there, _, err := schedules.ListSchedules(t.Context(), nil, 10, 0)
		require.NoError(t, err)
		return there
	}
	assert.Empty(t, start(""), "without the setting nothing changes")

	there := start("tcp://docker-proxy:2375")
	require.Len(t, there, 1)
	assert.Equal(t, map[string]any{"host": "tcp://docker-proxy:2375"}, there[0].Config)
	assert.True(t, there[0].Enabled)
	require.NotNil(t, there[0].NextRunAt)
	assert.WithinDuration(t, time.Now().Add(dockerAgain), *there[0].NextRunAt, time.Minute, "should the first fail")
	require.Len(t, start("tcp://docker-proxy:2375"), 1)
	first, _, err := schedules.ListJobRuns(t.Context(), &there[0].ID, nil, 10, 0)
	require.NoError(t, err)
	assert.Len(t, first, 1, "one run, and no other at the next start")

	require.NoError(t, schedules.DeleteSchedule(t.Context(), there[0].ID))
	assert.Empty(t, start("tcp://docker-proxy:2375"), "somebody deleted it")
}

func TestDockerSomebodyConnectedIsLeftAlone(t *testing.T) {
	db := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	_, err := schedules.CreateSchedule(t.Context(), "home-server", "docker", map[string]any{"host": "tcp://docker-proxy:2375"}, "", true, false, false, nil)
	require.NoError(t, err)
	require.NoError(t, connectDocker(t.Context(), "tcp://docker-proxy:2375", schedules, settings.NewPostgresStore(db)))
	there, _, err := schedules.ListSchedules(t.Context(), nil, 10, 0)
	require.NoError(t, err)
	assert.Len(t, there, 1)
}
