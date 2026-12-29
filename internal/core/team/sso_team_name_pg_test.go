package team

import (
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAGroupThatFitsTwoTeamsInAnyCaseMakesNoThird(t *testing.T) {
	db := pgtest.TempDB(t)
	var userID string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO users (username, name) VALUES ('lea', 'Lea') RETURNING id::text`).Scan(&userID))
	_, err := db.Exec(t.Context(), `INSERT INTO teams (name, description, tags) VALUES ('Finance', '', '{}'), ('finance', '', '{}')`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db))
	require.NoError(t, svc.SyncUserTeamsFromSSO(t.Context(), userID, "okta", []string{"FINANCE"}, config.TeamSyncConfig{Enabled: true}))
	var teams, joined int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM teams WHERE lower(name) = 'finance'), (SELECT count(*) FROM team_members WHERE user_id = $1)`, userID).Scan(&teams, &joined))
	assert.Equal(t, 2, teams)
	assert.Equal(t, 1, joined)
}
