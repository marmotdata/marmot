package v1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestTheStopSwitchIsReadFromTheDatabase(t *testing.T) {
	db := pgtest.TempDB(t)
	s := &localRunnerSetup{db: db}
	for _, want := range []bool{false, true, false} {
		_, err := db.Exec(t.Context(), `UPDATE task_action_settings SET actions_paused = $1`, want)
		require.NoError(t, err)
		held, err := s.held(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want, held)
	}
	_, err := db.Exec(t.Context(), `DELETE FROM task_action_settings`)
	require.NoError(t, err)
	_, err = s.held(t.Context())
	require.Error(t, err, "a switch that is not there is not one that is off")
}
