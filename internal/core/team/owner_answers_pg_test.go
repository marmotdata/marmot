package team

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// What the API and the MCP tools tell a person rests on these errors, so each kind of wrong owner keeps its own.
func TestWhatAddingAnOwnerAnswers(t *testing.T) {
	const ana, finance, nobody = "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b", "00000000-0000-0000-0000-00000000000c"
	db := pgtest.TempDB(t)
	exec := func(q string) {
		_, err := db.Exec(t.Context(), q)
		require.NoError(t, err)
	}
	exec(`INSERT INTO users (id, username, name) VALUES ('` + ana + `', 'ana', 'Ana')`)
	exec(`INSERT INTO teams (id, name) VALUES ('` + finance + `', 'finance')`)
	exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, updated_at) VALUES ('a', 'a', 'mrn://asset/table/postgresql/a', 'Table', '{PostgreSQL}', '{}', 'test', '2020-01-01')`)
	repo := NewPostgresRepository(db)
	for _, c := range []struct {
		name, asset, kind, id string
		added                 bool
		is                    error
		state                 string
		touched               bool
	}{
		{"a user", "a", OwnerTypeUser, ana, true, nil, "", true},
		{"the same user", "a", OwnerTypeUser, ana, false, nil, "", true},
		{"the same user in capitals", "a", OwnerTypeUser, "00000000-0000-0000-0000-00000000000A", false, nil, "", true},
		{"a team", "a", OwnerTypeTeam, finance, true, nil, "", true},
		{"the same team", "a", OwnerTypeTeam, finance, false, nil, "", true},
		{"an unknown user", "a", OwnerTypeUser, nobody, false, ErrOwnerNotFound, "23503", false},
		{"an unknown team", "a", OwnerTypeTeam, nobody, false, ErrOwnerNotFound, "23503", false},
		{"a team as a user", "a", OwnerTypeUser, finance, false, ErrOwnerNotFound, "23503", false},
		{"a malformed user", "a", OwnerTypeUser, "ana", false, nil, "22P02", false},
		{"a malformed team", "a", OwnerTypeTeam, "finance", false, nil, "22P02", false},
		{"no id", "a", OwnerTypeUser, "", false, nil, "22P02", false},
		{"no such asset", "gone", OwnerTypeUser, ana, false, ErrOwnerNotFound, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec(`UPDATE assets SET updated_at = '2020-01-01'`)
			added, err := repo.AddAssetOwner(context.Background(), c.asset, c.kind, c.id)
			t.Logf("%v, %v", added, err)
			assert.Equal(t, c.added, added)
			if c.is == nil && c.state == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Equal(t, c.is != nil, errors.Is(err, ErrOwnerNotFound))
			}
			var pg *pgconn.PgError
			if c.state != "" && assert.ErrorAs(t, err, &pg) {
				assert.Equal(t, c.state, pg.Code)
			}
			var touched bool
			require.NoError(t, db.QueryRow(t.Context(), `SELECT updated_at > '2020-01-02' FROM assets`).Scan(&touched))
			assert.Equal(t, c.touched, touched, "the asset's time of change")
		})
	}
	svc := NewService(repo)
	assert.ErrorIs(t, svc.AddAssetOwner(t.Context(), "a", OwnerTypeTeam, nobody), ErrTeamNotFound)
	bad := svc.AddAssetOwner(t.Context(), "a", OwnerTypeTeam, "finance")
	require.Error(t, bad)
	assert.False(t, errors.Is(bad, ErrTeamNotFound) || errors.Is(bad, ErrOwnerNotFound))
}
