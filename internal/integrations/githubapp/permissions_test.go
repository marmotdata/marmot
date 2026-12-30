package githubapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readOnlyApp(ownerType string) *appInfo {
	info := &appInfo{ID: 4242, Slug: "marmot-acme", Name: "Marmot acme", Permissions: map[string]string{
		"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read",
	}}
	info.Owner.Login, info.Owner.Type = "acme", ownerType
	return info
}

func writeApp() *appInfo {
	info := readOnlyApp("Organization")
	info.Permissions = map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "read"}
	return info
}

func readOnlyInstallation() *installationInfo {
	inst := &installationInfo{ID: 77, HTMLURL: "https://github.com/organizations/acme/settings/installations/77", Permissions: map[string]string{
		"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read",
	}}
	inst.Account.Login, inst.Account.Type = "acme", "Organization"
	return inst
}

func writeGrant(t *testing.T, s *Service) string {
	t.Helper()
	grant, err := s.keys.signGrant(Grant{AppID: 4242, Installation: 77, Read: []int64{10, 11}, Write: []int64{10}})
	require.NoError(t, err)
	return grant
}

func TestManifestAsksForReadOnly(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	start, err := s.StartManifest(httptest.NewRecorder(), "https://marmot.example", "", "", "u1")
	require.NoError(t, err)
	var manifest struct {
		Permissions map[string]string `json:"default_permissions"`
	}
	require.NoError(t, json.Unmarshal([]byte(start.Manifest), &manifest))
	assert.Equal(t, map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read", "checks": "read", "statuses": "read", "actions": "read"}, manifest.Permissions)
}

func TestWriteTokenNeedsTheAppToHoldWrite(t *testing.T) {
	gh := &fakeGitHub{
		mintErr: &apiError{Status: http.StatusUnprocessableEntity, Op: "mint"},
		info:    readOnlyApp("Organization"),
		inst:    readOnlyInstallation(),
	}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)

	_, err := s.Token(context.Background(), writeGrant(t, s), true)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, http.StatusForbidden, ce.Status)
	assert.Equal(t, []string{"contents", "pull_requests"}, ce.Missing)
	assert.Contains(t, ce.Message, "Marmot acme has read-only access")
	assert.Contains(t, ce.Message, "read and write access to Contents and Pull requests")
	assert.Contains(t, ce.Message, "https://github.com/organizations/acme/settings/apps")
	assert.Contains(t, ce.Message, "Permissions & events")
	assert.Contains(t, ce.Message, "asks the owner of each account the App is installed on to accept the new permissions")

	// The pipeline sees the same guidance, not a request to connect again.
	_, err = githubconnect.NewInjector(&githubconnect.Providers{App: s}).Inject(context.Background(), "github", map[string]any{"connection": writeGrant(t, s)}, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Permissions & events")
	assert.NotContains(t, err.Error(), "connect to GitHub again")
}

func TestWriteTokenForAUserOwnedApp(t *testing.T) {
	gh := &fakeGitHub{mintErr: &apiError{Status: http.StatusForbidden, Op: "mint"}, info: readOnlyApp("User"), inst: readOnlyInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	_, err := s.Token(context.Background(), writeGrant(t, s), true)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "https://github.com/settings/apps")
	assert.NotContains(t, ce.Message, "/organizations/")
}

func TestWriteTokenWaitsForTheInstallationToAccept(t *testing.T) {
	gh := &fakeGitHub{mintErr: &apiError{Status: http.StatusUnprocessableEntity, Op: "mint"}, info: writeApp(), inst: readOnlyInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	_, err := s.Token(context.Background(), writeGrant(t, s), true)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, []string{"contents", "pull_requests"}, ce.Missing)
	assert.Contains(t, ce.Message, "its installation on acme has not accepted")
	assert.Contains(t, ce.Message, "https://github.com/organizations/acme/settings/installations/77")
}

func TestWriteTokenFromAnAppThatHoldsWrite(t *testing.T) {
	gh := &fakeGitHub{}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	tok, err := s.Token(context.Background(), writeGrant(t, s), true)
	require.NoError(t, err)
	assert.Equal(t, "ghs_minted", tok.Value)
	require.Len(t, gh.mints, 1)
	assert.Equal(t, mintCall{77, []int64{10}, writePermissions}, gh.mints[0], "when GitHub cannot say what the installation holds, the token asks for the pull request set alone")
	assert.Equal(t, 1, gh.instCalls, "the installation is read once, for the extras it holds")

	// A second call is served from the cache without asking GitHub again.
	_, err = s.Token(context.Background(), writeGrant(t, s), true)
	require.NoError(t, err)
	assert.Len(t, gh.mints, 1)
	assert.Equal(t, 1, gh.instCalls)
}

func TestWriteTokenAddsTheExtrasTheInstallationHolds(t *testing.T) {
	cases := []struct {
		name string
		held map[string]string
		want map[string]string
	}{
		{
			name: "pull requests only",
			held: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "read"},
			want: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "read"},
		},
		{
			name: "issues and actions granted",
			held: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write", "actions": "write"},
			want: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write", "actions": "write"},
		},
		{
			name: "actions read only",
			held: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "read", "actions": "read"},
			want: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "read", "actions": "read"},
		},
		{
			name: "nothing beyond the extras",
			held: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write", "workflows": "write", "administration": "write", "secrets": "write", "actions": "admin"},
			want: map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := readOnlyInstallation()
			inst.Permissions = tc.held
			gh := &fakeGitHub{inst: inst}
			s := newTestService(t, gh)
			setUpApp(t, s, 4242)
			_, err := s.Token(context.Background(), writeGrant(t, s), true)
			require.NoError(t, err)
			require.Len(t, gh.mints, 1)
			assert.Equal(t, mintCall{77, []int64{10}, tc.want}, gh.mints[0])
		})
	}
	assert.Equal(t, map[string]string{"metadata": "read", "issues": "read", "contents": "write", "pull_requests": "write"}, writePermissions, "the extras never leak into the shared write set")
}

func TestReadTokenNeverHoldsTheExtras(t *testing.T) {
	inst := readOnlyInstallation()
	inst.Permissions = map[string]string{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write", "actions": "write"}
	gh := &fakeGitHub{inst: inst}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	_, err := s.Token(context.Background(), writeGrant(t, s), false)
	require.NoError(t, err)
	require.Len(t, gh.mints, 1)
	assert.Equal(t, mintCall{77, []int64{10, 11}, map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read"}}, gh.mints[0])
	assert.Zero(t, gh.instCalls, "a read token does not look at what the installation holds")
}

func TestReadOnlyConnectionGetsNoWriteToken(t *testing.T) {
	gh := &fakeGitHub{inst: readOnlyInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	grant, err := s.keys.signGrant(Grant{AppID: 4242, Installation: 77, Read: []int64{10, 11}})
	require.NoError(t, err)
	_, err = s.Token(context.Background(), grant, true)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, http.StatusForbidden, ce.Status)
	assert.Empty(t, gh.mints)
}

func TestReadTokenRefusalsAreUnchanged(t *testing.T) {
	gh := &fakeGitHub{mintErr: &apiError{Status: http.StatusUnprocessableEntity, Op: "mint"}, info: readOnlyApp("Organization"), inst: readOnlyInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	_, err := s.Token(context.Background(), writeGrant(t, s), false)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "some repositories are no longer available")
	assert.Empty(t, ce.Missing)
	assert.Zero(t, gh.instCalls)
}

func TestWriteRefusalForAnotherReasonIsUnchanged(t *testing.T) {
	inst := readOnlyInstallation()
	inst.Permissions = writeApp().Permissions
	gh := &fakeGitHub{mintErr: &apiError{Status: http.StatusUnprocessableEntity, Op: "mint"}, info: writeApp(), inst: inst}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	_, err := s.Token(context.Background(), writeGrant(t, s), true)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "some repositories are no longer available")
	assert.Empty(t, ce.Missing)
}

func TestConsentSaysHowToGrantWrite(t *testing.T) {
	gh := &fakeGitHub{installations: oneInstallation(), info: readOnlyApp("Organization")}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	ck, state, _ := startFlowWith(t, s, "cs", true)
	w := oauthCallback(s, ck, "code=gh-code&state="+url.QueryEscape(state))
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.NotContains(t, body, `name="write"`, "changes are not offered when they would fail")
	assert.Contains(t, body, "read-only access")
	assert.Contains(t, body, `href="https://github.com/organizations/acme/settings/apps"`)
	assert.Contains(t, body, "accept the new permissions")
}

func TestConsentOffersWriteWhenTheAppHoldsIt(t *testing.T) {
	gh := &fakeGitHub{installations: oneInstallation(), info: writeApp(), inst: readOnlyInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	ck, state, _ := startFlowWith(t, s, "cs", true)
	w := oauthCallback(s, ck, "code=gh-code&state="+url.QueryEscape(state))
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	require.Contains(t, body, `name="write"`)

	// The installation has not accepted write yet, so choosing changes says so instead of finishing.
	form := url.Values{"consent": {between(body, `name="consent" value="`, `"`)}, "installation": {"77"}, "write": {"on"}}
	r := httptest.NewRequest(http.MethodPost, BasePath+"/confirm", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(ck)
	w = httptest.NewRecorder()
	s.HandleConfirm(w, r)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Empty(t, w.Header().Get("Location"))
	assert.Contains(t, w.Body.String(), "has not accepted")
	assert.Contains(t, w.Body.String(), `href="https://github.com/organizations/acme/settings/installations/77"`)
}

func TestViewLinksToTheAppSettings(t *testing.T) {
	s := newTestService(t, &fakeGitHub{info: readOnlyApp("User")})
	setUpApp(t, s, 4242)
	v, err := s.View(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/settings/apps", v.SettingsURL)
}
