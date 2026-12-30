package v1

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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

func TestDockerNoLongerSharedIsSwitchedOff(t *testing.T) {
	db := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	const endpoint = "unix:///run/docker-proxy/docker.sock"
	start := func(endpoint string) *runs.Schedule {
		require.NoError(t, connectDocker(t.Context(), endpoint, schedules, settings.NewPostgresStore(db)))
		there, _, err := schedules.ListSchedules(t.Context(), nil, 10, 0)
		require.NoError(t, err)
		require.Len(t, there, 1)
		return there[0]
	}
	started := func(id string) int {
		all, _, err := schedules.ListJobRuns(t.Context(), &id, nil, 10, 0)
		require.NoError(t, err)
		return len(all)
	}
	change := func(p *runs.Schedule, host string, enabled bool) {
		_, err := schedules.UpdateSchedule(t.Context(), p.ID, p.Name, p.PluginID, map[string]any{"host": host}, p.CronExpression, enabled, false, false)
		require.NoError(t, err)
	}

	p := start(endpoint)
	assert.False(t, start("").Enabled, "it would fail every night")
	assert.False(t, start("").Enabled)
	assert.Equal(t, 1, started(p.ID))
	_, err := db.Exec(t.Context(), `UPDATE ingestion_job_runs SET status = 'succeeded'`)
	require.NoError(t, err)
	assert.True(t, start(endpoint).Enabled, "shared again")
	assert.Equal(t, 2, started(p.ID))
	assert.True(t, start(endpoint).Enabled)
	assert.Equal(t, 2, started(p.ID))

	// Switched on by a person before it was shared again, which is no reason to leave it on the next time.
	start("")
	change(p, endpoint, true)
	assert.True(t, start(endpoint).Enabled)
	assert.False(t, start("").Enabled)
	assert.True(t, start(endpoint).Enabled)

	// What a person decided stays.
	change(p, endpoint, false)
	assert.False(t, start("").Enabled)
	assert.False(t, start(endpoint).Enabled, "a person switched it off")
	change(p, "tcp://another:2375", true)
	assert.True(t, start("").Enabled, "a person pointed it at another Docker")
}

func TestDockerEndpointWithAUserIsNeitherStoredNorLogged(t *testing.T) {
	db := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	for _, endpoint := range []string{"tcp://u:canary@docker:2375", "u:canary@docker:2375", "https://docker:2376/?token=canary", "tcp://docker:2375#canary"} {
		err := connectDocker(t.Context(), endpoint, schedules, settings.NewPostgresStore(db))
		require.ErrorContains(t, err, "docker.endpoint has to be an address alone")
		assert.NotContains(t, err.Error(), "canary")
	}
	there, _, err := schedules.ListSchedules(t.Context(), nil, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, there)

	require.NoError(t, connectDocker(t.Context(), "tcp://an-address:2375", schedules, settings.NewPostgresStore(db)))
	assert.Contains(t, logged.String(), "Cataloging Docker")
	assert.NotContains(t, logged.String(), "an-address")
}

// noRuns refuses every run, as a database that goes away in the middle does.
type noRuns struct{ runs.ScheduleRepository }

func (noRuns) CreateJobRun(context.Context, *runs.JobRun) error { return errors.New("gone") }

func TestDockerWhoseFirstRunFailedToStartIsStillSwitchedOff(t *testing.T) {
	db := pgtest.TempDB(t)
	repo, store := runs.NewSchedulePostgresRepository(db), settings.NewPostgresStore(db)
	schedules := runs.NewScheduleService(repo)
	require.Error(t, connectDocker(t.Context(), "unix:///run/docker.sock", runs.NewScheduleService(noRuns{repo}), store))
	require.NoError(t, connectDocker(t.Context(), "", schedules, store))
	there, _, err := schedules.ListSchedules(t.Context(), nil, 10, 0)
	require.NoError(t, err)
	require.Len(t, there, 1)
	assert.False(t, there[0].Enabled)
}

func TestDockerSharedAgainDuringARunIsStillPlanned(t *testing.T) {
	db := pgtest.TempDB(t)
	schedules, store := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db)), settings.NewPostgresStore(db)
	for _, endpoint := range []string{"unix:///run/docker.sock", "", "unix:///run/docker.sock"} {
		_, err := db.Exec(t.Context(), `UPDATE ingestion_schedules SET next_run_at = NULL`)
		require.NoError(t, err)
		require.NoError(t, connectDocker(t.Context(), endpoint, schedules, store))
	}
	there, _, err := schedules.ListSchedules(t.Context(), nil, 10, 0)
	require.NoError(t, err)
	require.Len(t, there, 1)
	assert.True(t, there[0].Enabled)
	require.NotNil(t, there[0].NextRunAt)
	assert.WithinDuration(t, time.Now().Add(dockerAgain), *there[0].NextRunAt, time.Minute)
	_, total, err := schedules.ListJobRuns(t.Context(), &there[0].ID, nil, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
}
