package v1

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	runService "github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// Most pipelines only ingest. Whatever asks what those serve, such as drafting an agent, is told nothing does and not that Marmot failed.
func TestAPipelineWithoutToolsHasNobodyServingIt(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	for name, servedBy := range map[string]any{"warehouse": nil, "cluster": uuid.NewString()} {
		var kind any
		if servedBy != nil {
			kind = "user"
		}
		_, err := db.Exec(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, served_by_type, served_by_id) VALUES ($1, 'postgresql', '', $2, $3)`, name, kind, servedBy)
		require.NoError(t, err)
	}
	s := newLocalRunner(&config.Config{}, db, runService.NewScheduleService(runService.NewSchedulePostgresRepository(db)), nil, pluginserve.Principals{}, nil, nil)

	_, err := s.owners(ctx, "warehouse")
	assert.ErrorIs(t, err, pluginserve.ErrNotConnected)
	_, err = s.owners(ctx, "gone")
	assert.ErrorIs(t, err, pluginserve.ErrNotConnected)
	owner, err := s.owners(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, "user", owner.Type)
}
