package runs

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeletingAPipelineClearsWhatItAllowedCommunityPlugins(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	name := "orders-" + uuid.NewString()[:8]
	schedule, err := svc.CreateSchedule(ctx, name, "kelp-data/warehouse", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = repo.db.Exec(ctx, `INSERT INTO community_plugin_allowances (pipeline_name, plugin_id, hosts) VALUES ($1, 'kelp-data/warehouse', '[{"value":"localhost:5432"}]'), ('other', 'kelp-data/warehouse', '[{"value":"localhost:5432"}]')`, name)
	require.NoError(t, err)

	require.NoError(t, svc.DeleteSchedule(ctx, schedule.ID))

	var left []string
	rows, err := repo.db.Query(ctx, `SELECT pipeline_name FROM community_plugin_allowances`)
	require.NoError(t, err)
	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		left = append(left, n)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"other"}, left)
}
