package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAQueryAsksForNoSecondRun(t *testing.T) {
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pgtest.TempDB(t)))
	p, err := svc.CreateSchedule(t.Context(), "queried", "postgresql", map[string]any{}, "", true, true, true, nil)
	require.NoError(t, err)
	ingest := NewScheduleIngestTrigger(svc)
	for range 2 {
		require.NoError(t, ingest.TriggerIngest(t.Context(), p.ID))
	}
	_, total, err := svc.ListJobRuns(t.Context(), &p.ID, nil, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
}
