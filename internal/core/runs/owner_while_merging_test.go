package runs

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/team"
)

// A merge holds its assets and then moves their owners, so an owner that was written before it waited for the asset stood in the merge's way while it waited for the merge.
func TestAnOwnerAddedWhileItsAssetIsHeld(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"))
	id := e.find(*whTable("old").MRN).ID
	merge, err := e.db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = merge.Rollback(context.Background()) }()
	_, err = merge.Exec(t.Context(), `SELECT 1 FROM assets WHERE id = $1 FOR UPDATE`, id)
	require.NoError(t, err)
	saved := make(chan error, 1)
	go func() { saved <- e.teams.AddAssetOwner(context.Background(), id, team.OwnerTypeUser, anaID) }()
	require.True(t, e.blocked(1, 5*time.Second), "the save waits")
	_, err = merge.Exec(t.Context(), `INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, id, anaID)
	require.NoError(t, err)
	require.NoError(t, merge.Commit(t.Context()))
	require.NoError(t, <-saved)
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM asset_owners WHERE asset_id = $1`, id))
}

func TestAnOwnerOfAnAssetThatIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	assert.ErrorIs(t, e.teams.AddAssetOwner(t.Context(), "gone", team.OwnerTypeUser, anaID), team.ErrOwnerNotFound)
}
