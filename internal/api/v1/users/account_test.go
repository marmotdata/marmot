package users

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The account page and the choice of who an agent reports to go by the teams in this response.
func TestTheCurrentUserComesWithTheirProfile(t *testing.T) {
	db := pgtest.TempDB(t)
	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	var userID, teamID string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO users (username, name, active, job_title) VALUES ('robin', 'Robin', true, 'Botanist') RETURNING id`).Scan(&userID))
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO teams (name) VALUES ('Nursery') RETURNING id`).Scan(&teamID))
	_, err := db.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, teamID, userID)
	require.NoError(t, err)
	u, err := userSvc.Get(t.Context(), userID)
	require.NoError(t, err)
	token, err := authSvc.GenerateToken(t.Context(), u, nil)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	wire(t, NewHandler(userSvc, authSvc, &config.Config{}), http.MethodGet, "/api/v1/users/me")(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	for _, want := range []string{`"mrn":"mrn://user/robin"`, `"username":"robin"`, `"job_title":"Botanist"`, `"teams":[{"id":"` + teamID + `","name":"Nursery"`, `"role_sources":[]`} {
		assert.Contains(t, body, want)
	}
}
