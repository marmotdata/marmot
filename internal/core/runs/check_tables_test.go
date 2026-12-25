package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChecksTables(t *testing.T) {
	t.Parallel()
	on, off := true, false
	assert.True(t, (&Schedule{Queryable: true}).ChecksTables(), "nobody chose")
	assert.False(t, (&Schedule{}).ChecksTables(), "the default opens no source")
	assert.True(t, (&Schedule{Queryable: true, CheckTables: &on}).ChecksTables())
	assert.False(t, (&Schedule{Queryable: true, CheckTables: &off}).ChecksTables())
	assert.False(t, (&Schedule{CheckTables: &on}).ChecksTables(), "a source that answers no queries is asked none")
}

// Two people save a pipeline at once: what one read before the other switched the counting off must not switch it on again.
func TestSwitchedOffStaysOffWhenAnOlderCopyIsSaved(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	config, off := map[string]any{}, false
	s, err := svc.CreateSchedule(ctx, "shop", "postgresql", config, "", true, true, false, nil)
	require.NoError(t, err)
	older, err := repo.GetSchedule(ctx, s.ID)
	require.NoError(t, err)
	_, err = svc.UpdateScheduleWithDetails(ctx, s.ID, s.Name, s.PluginID, config, "", true, true, false, ScheduleDetails{CheckTables: &off})
	require.NoError(t, err)

	require.NoError(t, repo.UpdateSchedule(ctx, older))
	now, err := repo.GetSchedule(ctx, s.ID)
	require.NoError(t, err)
	assert.False(t, now.ChecksTables())
}
