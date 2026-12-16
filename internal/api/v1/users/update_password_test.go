package users

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A voluntary change needs the current password or a recent sign-in, so a session token copied earlier cannot be turned into a new password for the account.
func TestUpdatePasswordNeedsCurrentPasswordOrRecentSignIn(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()

	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	h := NewHandler(userSvc, authSvc, &config.Config{})
	update := wire(t, h, http.MethodPost, "/api/v1/users/update-password")

	// A password change signs every older session out, so each case gets an account of its own.
	newAccount := func(name string) *user.User {
		t.Helper()
		u, err := userSvc.Create(ctx, user.CreateUserInput{Username: name + "@example.com", Name: name, Password: "the-first-password", RoleNames: []string{"user"}})
		require.NoError(t, err)
		// These are voluntary changes, so the member is past the forced change a created account starts with. Cleared directly because changing the password here would sign out the sessions each case mints.
		_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		require.NoError(t, err)
		return u
	}
	sso, err := userSvc.Create(ctx, user.CreateUserInput{Username: "lee@example.com", Name: "Lee", OAuthProvider: "oidc", OAuthProviderID: "sub-lee", RoleNames: []string{"user"}})
	require.NoError(t, err)

	signingKey, err := authSvc.GetSigningKey(ctx)
	require.NoError(t, err)
	// issuedAgo mints a session token as a sign-in would have, that long ago.
	issuedAgo := func(userID string, ago time.Duration) string {
		t.Helper()
		issued := time.Now().Add(-ago)
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &auth.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				ID:        uuid.New().String(),
				Subject:   userID,
				IssuedAt:  jwt.NewNumericDate(issued),
				NotBefore: jwt.NewNumericDate(issued),
				ExpiresAt: jwt.NewNumericDate(issued.Add(auth.TokenTTL)),
			},
		}).SignedString(signingKey)
		require.NoError(t, err)
		return token
	}
	do := func(token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/update-password", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		update(rec, req)
		return rec
	}
	passwordWorks := func(u *user.User, password string) bool {
		t.Helper()
		_, err := userSvc.Authenticate(ctx, u.Username, password)
		return err == nil
	}

	t.Run("a session from a while ago cannot set a password", func(t *testing.T) {
		created := newAccount("old-session")
		rec := do(issuedAgo(created.ID, time.Hour), `{"new_password":"stolen-session-password"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.True(t, passwordWorks(created, "the-first-password"))
		assert.False(t, passwordWorks(created, "stolen-session-password"))
	})

	t.Run("a session just past the window cannot either", func(t *testing.T) {
		created := newAccount("past-window")
		rec := do(issuedAgo(created.ID, auth.RecentSignInWindow+time.Minute), `{"new_password":"stolen-session-password"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.False(t, passwordWorks(created, "stolen-session-password"))
	})

	t.Run("an old session can still change it with the current password", func(t *testing.T) {
		created := newAccount("with-current")
		rec := do(issuedAgo(created.ID, time.Hour), `{"current_password":"the-first-password","new_password":"the-second-password"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.True(t, passwordWorks(created, "the-second-password"))
	})

	t.Run("a recent sign-in changes it without the current password", func(t *testing.T) {
		created := newAccount("recent")
		rec := do(issuedAgo(created.ID, 30*time.Second), `{"new_password":"the-third-password"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body TokenResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.NotEmpty(t, body.AccessToken, "the response carries the session that replaces the ones just signed out")
		assert.True(t, passwordWorks(created, "the-third-password"))
	})

	t.Run("a recent sign-in does not excuse a wrong current password", func(t *testing.T) {
		created := newAccount("wrong-current")
		rec := do(issuedAgo(created.ID, 30*time.Second), `{"current_password":"not-it","new_password":"the-fourth-password"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.False(t, passwordWorks(created, "the-fourth-password"))
	})

	t.Run("a recent sign-in cannot give a single sign-on account a password", func(t *testing.T) {
		rec := do(issuedAgo(sso.ID, 30*time.Second), `{"new_password":"added-by-session"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})
}
