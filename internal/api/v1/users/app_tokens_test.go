package users

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An app the person connected acts with their permissions, but nothing it creates may outlive revoking it, so it cannot mint API keys, passwords, invites or linked sign-ins. The person's own sign-in still can.
func TestAppTokensCannotCreateLongLivedCredentials(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()

	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	h := NewHandler(userSvc, authSvc, &config.Config{})

	admin, err := userSvc.Create(ctx, user.CreateUserInput{Username: "admin-person@example.com", Name: "Admin", Password: "the-first-password", RoleNames: []string{"admin"}})
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, admin.ID)
	require.NoError(t, err)
	admin, err = userSvc.Get(ctx, admin.ID)
	require.NoError(t, err)
	member, err := userSvc.Create(ctx, user.CreateUserInput{Username: "member@example.com", Name: "Member", Password: "the-first-password", RoleNames: []string{"user"}})
	require.NoError(t, err)

	session, err := authSvc.GenerateToken(ctx, admin, nil)
	require.NoError(t, err)
	appToken, err := authSvc.GenerateTokenForClient(ctx, admin, "client-1", "grant-1", nil)
	require.NoError(t, err)
	exchanged, err := authSvc.GenerateTokenForClient(ctx, admin, "urn:marmot:token-exchange", "", nil)
	require.NoError(t, err)

	// A token from the identity provider sent straight as a bearer, which some client holds on the person's behalf.
	mgr := auth.NewOAuthManager()
	mgr.RegisterProvider(&idpTokenProvider{u: admin})
	common.SetOAuthManager(mgr)
	t.Cleanup(func() { common.SetOAuthManager(nil) })
	idpToken := idpBearer()

	existing, err := userSvc.CreateAPIKey(ctx, admin.ID, "existing", nil)
	require.NoError(t, err)

	do := func(token, method, path, body string, pathValues map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		pattern := path
		for k := range pathValues {
			pattern = strings.Replace(pattern, pathValues[k], "{"+k+"}", 1)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range pathValues {
			req.SetPathValue(k, v)
		}
		rec := httptest.NewRecorder()
		wire(t, h, method, pattern)(rec, req)
		return rec
	}

	cases := []struct {
		name, method, path, body string
		pathValues               map[string]string
	}{
		{"create an API key", http.MethodPost, "/api/v1/users/apikeys", `{"name":"from-an-app"}`, nil},
		{"rotate an API key", http.MethodPost, "/api/v1/users/apikeys/" + existing.ID + "/rotate", ``, map[string]string{"id": existing.ID}},
		{"create a user with a password", http.MethodPost, "/api/v1/users", `{"username":"made-by-app@example.com","name":"App","password":"app-chosen-password","role_names":["admin"]}`, nil},
		{"set a member's password", http.MethodPut, "/api/v1/users/" + member.ID, `{"password":"app-chosen-password"}`, map[string]string{"id": member.ID}},
		{"invite someone", http.MethodPost, "/api/v1/users/invites", `{"email":"invited-by-app@example.com","role_names":["admin"]}`, nil},
		{"link a sign-in to an account", http.MethodPost, "/api/v1/users/oauth/link", `{"user_id":"` + member.ID + `","provider":"google","provider_user_id":"app-sub","user_info":{"email":"e@x.io"}}`, nil},
	}
	for _, tc := range cases {
		for tokenName, token := range map[string]string{"app token": appToken, "exchanged token": exchanged, "identity provider token": idpToken} {
			t.Run(tc.name+" with an "+tokenName, func(t *testing.T) {
				rec := do(token, tc.method, tc.path, tc.body, tc.pathValues)
				assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			})
		}
	}

	keys, err := userSvc.ListAPIKeys(ctx, admin.ID)
	require.NoError(t, err)
	assert.Len(t, keys, 1, "no API key may have been created by an app")
	_, err = userSvc.Authenticate(ctx, member.Username, "app-chosen-password")
	assert.Error(t, err, "an app must not have set the member's password")

	t.Run("an app can still change what is not a credential", func(t *testing.T) {
		rec := do(appToken, http.MethodPut, "/api/v1/users/"+member.ID, `{"name":"Renamed"}`, map[string]string{"id": member.ID})
		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})
	t.Run("the person's own sign-in can create an API key", func(t *testing.T) {
		rec := do(session, http.MethodPost, "/api/v1/users/apikeys", `{"name":"from-the-console"}`, nil)
		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})
}

// idpTokenProvider accepts any token as an ID token for u, standing in for a configured identity provider.
type idpTokenProvider struct{ u *user.User }

func (p *idpTokenProvider) GetAuthURL(string, auth.LoginBinding) string { return "" }
func (p *idpTokenProvider) HandleCallback(context.Context, string, auth.LoginBinding) (*user.User, error) {
	return nil, nil
}
func (p *idpTokenProvider) Name() string { return "IdP" }
func (p *idpTokenProvider) Type() string { return "generic_oidc" }
func (p *idpTokenProvider) ExchangeToken(context.Context, string) (*user.User, error) {
	return p.u, nil
}

// idpBearer is shaped like a token from the identity provider, which is what sends a bearer down the identity provider path.
func idpBearer() string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(`{"iss":"https://idp.example.com","sub":"admin-sub"}`)) + ".sig"
}
