package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMarmotCountsUnlessSomebodySwitchedItOff(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	sources := NewScheduleSourceProvider(svc)
	off, config := false, map[string]any{}
	_, err := svc.CreateSchedule(t.Context(), "new", "postgresql", config, "", true, true, false, nil)
	require.NoError(t, err)
	_, err = svc.CreateScheduleWithDetails(t.Context(), "off", "postgresql", config, "", true, true, false, nil, runs.ScheduleDetails{CheckTables: &off})
	require.NoError(t, err)
	closed, err := svc.CreateSchedule(t.Context(), "closed", "postgresql", config, "", true, false, false, nil)
	require.NoError(t, err)
	// A row of a release that knew no switch
	_, err = db.Exec(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('upgraded', 'postgresql', '{}', '', true, true)`)
	require.NoError(t, err)

	for name, want := range map[string]bool{"new": true, "upgraded": true, "off": false} {
		s, err := sources.GetQueryableSource(t.Context(), name)
		require.NoError(t, err)
		assert.Equal(t, want, s.CheckTables, name)
	}
	_, err = sources.GetQueryableSource(t.Context(), "closed")
	require.ErrorIs(t, err, dataquery.ErrSourceNotFound, "counting opens no source")
	closed, err = svc.GetSchedule(t.Context(), closed.ID)
	require.NoError(t, err)
	assert.False(t, closed.Queryable || closed.ChecksTables())

	// Whoever reads a pipeline sees whether its tables are counted, also while nobody has chosen
	for name, want := range map[string]bool{"new": true, "upgraded": true, "off": false, "closed": true} {
		s, err := svc.GetScheduleByName(t.Context(), name)
		require.NoError(t, err)
		require.NotNil(t, s.CheckTables, name)
		assert.Equal(t, want, *s.CheckTables, name)
	}
	listed, _, err := svc.ListQueryableSchedules(t.Context(), "", 10, 0)
	require.NoError(t, err)
	for _, s := range listed {
		assert.NotNil(t, s.CheckTables, s.Name)
	}
	unknown, err := svc.CreateSchedule(t.Context(), "a plugin it cannot count for", "trino", config, "", true, true, false, nil)
	require.NoError(t, err)
	unknown, err = svc.GetSchedule(t.Context(), unknown.ID)
	require.NoError(t, err)
	assert.Nil(t, unknown.CheckTables)

	// What somebody chose stays when the pipeline is saved without the switch
	s, err := svc.GetScheduleByName(t.Context(), "off")
	require.NoError(t, err)
	_, err = svc.UpdateSchedule(t.Context(), s.ID, s.Name, s.PluginID, config, "0 3 * * *", true, true, false)
	require.NoError(t, err)
	kept, err := sources.GetQueryableSource(t.Context(), "off")
	require.NoError(t, err)
	assert.False(t, kept.CheckTables)
}
