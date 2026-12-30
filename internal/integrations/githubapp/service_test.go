package githubapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testReturnURL = "https://marmot.example/api/v1/integrations/github/callback"

// memStore is settings.Store in memory.
type memStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (m *memStore) Get(_ context.Context, key string, dst any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (m *memStore) Set(_ context.Context, key string, value any, _ string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[key] = raw
	return nil
}

type mintCall struct {
	installation int64
	repos        []int64
	perms        map[string]string
}

type fakeGitHub struct {
	mu            sync.Mutex
	installations []Installation
	mints         []mintCall
	mintErr       error
	exchanged     []string
	info          *appInfo
	infoErr       error
	inst          *installationInfo
	instCalls     int
	userErr       error
}

func (f *fakeGitHub) mint(_ context.Context, installation int64, repoIDs []int64, permissions map[string]string) (*InstallationToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mints = append(f.mints, mintCall{installation, repoIDs, permissions})
	if f.mintErr != nil {
		return nil, f.mintErr
	}
	return &InstallationToken{Token: "ghs_minted", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeGitHub) exchange(_ context.Context, code, verifier, redirectURI string) (string, error) {
	f.exchanged = append(f.exchanged, code+"|"+verifier+"|"+redirectURI)
	return "gho_user", nil
}

func (f *fakeGitHub) userInstallations(context.Context, string) ([]Installation, error) {
	return f.installations, nil
}

func (f *fakeGitHub) app(context.Context) (*appInfo, error) {
	return f.info, f.infoErr
}

func (f *fakeGitHub) installation(_ context.Context, id int64) (*installationInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instCalls++
	if f.inst == nil {
		return nil, &apiError{Status: http.StatusNotFound, Op: "read installation"}
	}
	return f.inst, nil
}

func (f *fakeGitHub) user(context.Context, string) (*account, error) {
	return &account{ID: 501, Login: "alice-gh"}, f.userErr
}

func (f *fakeGitHub) repository(context.Context, string, string, string) (*ghRepo, error) {
	return nil, &apiError{Status: http.StatusNotFound, Op: "read repository"}
}

func (f *fakeGitHub) repositories(context.Context, string) ([]ghRepo, error) { return nil, nil }

func (f *fakeGitHub) collaborator(context.Context, string, string, string, string) (*collaborator, error) {
	return nil, &apiError{Status: http.StatusNotFound, Op: "read collaborator"}
}

func (f *fakeGitHub) revoke(context.Context, string) error { return nil }

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func newTestService(t *testing.T, gh *fakeGitHub) *Service {
	t.Helper()
	enc, err := crypto.NewEncryptor(testKey(1))
	require.NoError(t, err)
	s := New(&memStore{}, enc, testKey(1))
	require.NotNil(t, s)
	s.newClient = func(*record, *secrets) (gitHub, error) { return gh, nil }
	return s
}

func setUpApp(t *testing.T, s *Service, appID int64) {
	t.Helper()
	require.NoError(t, s.save(context.Background(), record{AppID: appID, Slug: "marmot-acme", Name: "Marmot acme", ClientID: "Iv1.client", SetUpAt: time.Now()},
		secrets{clientSecret: "shh", privateKey: []byte("pem")}, "u1"))
}

func oneInstallation() []Installation {
	return []Installation{{ID: 77, Account: "acme", AccountType: "Organization", Repos: []Repository{
		{ID: 10, FullName: "acme/a", Push: true}, {ID: 11, FullName: "acme/b"},
	}}}
}

// startFlow opens the connect URL and follows it as far as GitHub's sign-in, returning the flow cookie and the state GitHub must send back.
func startFlow(t *testing.T, s *Service, clientState string) (*http.Cookie, string, url.Values) {
	t.Helper()
	return startFlowWith(t, s, clientState, false)
}

func startFlowWith(t *testing.T, s *Service, clientState string, write bool) (*http.Cookie, string, url.Values) {
	t.Helper()
	start, err := s.Session(context.Background(), testReturnURL, clientState, write)
	require.NoError(t, err)
	u, err := url.Parse(start)
	require.NoError(t, err)
	assert.Equal(t, "https://marmot.example", u.Scheme+"://"+u.Host)
	assert.Equal(t, BasePath+"/connect", u.Path)

	w := httptest.NewRecorder()
	s.HandleConnect(w, httptest.NewRequest(http.MethodGet, u.RequestURI(), nil))
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/login/oauth/authorize", loc.Scheme+"://"+loc.Host+loc.Path)
	q := loc.Query()
	assert.Equal(t, "Iv1.client", q.Get("client_id"))
	assert.Equal(t, "https://marmot.example"+BasePath+"/oauth", q.Get("redirect_uri"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.True(t, cookies[0].Secure)
	assert.Equal(t, BasePath, cookies[0].Path)
	return cookies[0], q.Get("state"), q
}

func oauthCallback(s *Service, ck *http.Cookie, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, BasePath+"/oauth?"+query, nil)
	if ck != nil {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	s.HandleOAuth(w, r)
	return w
}

func TestConnectWithOneInstallationFinishesStraightAway(t *testing.T) {
	gh := &fakeGitHub{installations: oneInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)

	ck, state, _ := startFlow(t, s, "client-state")
	w := oauthCallback(s, ck, "code=gh-code&state="+url.QueryEscape(state))
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	back, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, testReturnURL, back.Scheme+"://"+back.Host+back.Path)
	assert.Equal(t, "client-state", back.Query().Get("state"))
	require.Len(t, gh.exchanged, 1)
	assert.True(t, strings.HasSuffix(gh.exchanged[0], "|https://marmot.example"+BasePath+"/oauth"))

	red, err := s.Redeem(context.Background(), back.Query().Get("code"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(red.Grant, GrantPrefix))
	assert.Equal(t, githubconnect.Installation{ID: 77, Account: "acme", AccountType: "Organization"}, red.Installation)
	assert.Equal(t, 2, red.Repositories)
	assert.Equal(t, 0, red.WriteRepositories, "write was not asked for")

	tok, err := s.Token(context.Background(), red.Grant, false)
	require.NoError(t, err)
	assert.Equal(t, "ghs_minted", tok.Value)
	require.Len(t, gh.mints, 1)
	assert.Equal(t, mintCall{77, []int64{10, 11}, readPermissions}, gh.mints[0])

	// A second run within the hour reuses the token.
	_, err = s.Token(context.Background(), red.Grant, false)
	require.NoError(t, err)
	assert.Len(t, gh.mints, 1)

	// The grant never allowed changes.
	_, err = s.Token(context.Background(), red.Grant, true)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, http.StatusForbidden, ce.Status)
}

func TestConnectAsksWhenThereIsAChoice(t *testing.T) {
	gh := &fakeGitHub{installations: append(oneInstallation(), Installation{ID: 88, Account: "octo", AccountType: "User", Repos: []Repository{{ID: 20, FullName: "octo/x"}}})}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)

	ck, state, _ := startFlow(t, s, "cs")
	w := oauthCallback(s, ck, "code=gh-code&state="+url.QueryEscape(state))
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `action="`+BasePath+`/confirm"`)
	assert.Contains(t, body, "acme")
	assert.Contains(t, body, "octo")
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "form-action 'self'")

	consentValue := between(body, `name="consent" value="`, `"`)
	form := url.Values{"consent": {consentValue}, "installation": {"88"}}
	r := httptest.NewRequest(http.MethodPost, BasePath+"/confirm", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(ck)
	w = httptest.NewRecorder()
	s.HandleConfirm(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	back, _ := url.Parse(w.Header().Get("Location"))
	red, err := s.Redeem(context.Background(), back.Query().Get("code"))
	require.NoError(t, err)
	assert.Equal(t, "octo", red.Installation.Account)
	assert.Equal(t, 1, red.Repositories)
}

func TestConnectWithNoInstallationOffersToInstall(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	setUpApp(t, s, 4242)
	ck, state, _ := startFlow(t, s, "cs")
	w := oauthCallback(s, ck, "code=gh-code&state="+url.QueryEscape(state))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "https://github.com/apps/marmot-acme/installations/new")
}

func TestOAuthRefusals(t *testing.T) {
	gh := &fakeGitHub{installations: oneInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	ck, state, _ := startFlow(t, s, "cs")

	for name, tc := range map[string]struct {
		cookie *http.Cookie
		query  string
	}{
		"state mismatch": {ck, "code=c&state=" + url.QueryEscape(state+"x")},
		"no cookie":      {nil, "code=c&state=" + url.QueryEscape(state)},
		"denied":         {ck, "error=access_denied&state=" + url.QueryEscape(state)},
		"forged cookie":  {&http.Cookie{Name: flowCookieName, Value: "AAAA"}, "code=c&state=" + url.QueryEscape(state)},
	} {
		t.Run(name, func(t *testing.T) {
			w := oauthCallback(s, tc.cookie, tc.query)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Empty(t, w.Header().Get("Location"))
		})
	}
	assert.Empty(t, gh.exchanged, "GitHub is never asked")
}

func TestSessionRefusesAForeignReturnURL(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	setUpApp(t, s, 4242)
	for _, ret := range []string{
		"https://marmot.example/elsewhere",
		"https://marmot.example/api/v1/integrations/github/callback?x=1",
		"javascript:alert(1)",
		"https://user@marmot.example/api/v1/integrations/github/callback",
	} {
		_, err := s.Session(context.Background(), ret, "cs", false)
		assert.Error(t, err, ret)
	}
}

func TestSessionNeedsAnApp(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	_, err := s.Session(context.Background(), testReturnURL, "cs", false)
	assert.ErrorIs(t, err, githubconnect.ErrNotAvailable)
}

func TestGrantsAreBoundToTheAppAndInstance(t *testing.T) {
	gh := &fakeGitHub{installations: oneInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	grant, err := s.keys.signGrant(Grant{AppID: 4242, Installation: 77, Read: []int64{10}})
	require.NoError(t, err)

	// Another instance's key cannot verify it.
	other, err := newKeys(testKey(2))
	require.NoError(t, err)
	_, err = other.verifyGrant(grant)
	assert.Error(t, err)

	// Nor can a grant with a widened payload pass.
	body := grant[:strings.LastIndexByte(grant, '.')]
	mac := grant[strings.LastIndexByte(grant, '.'):]
	widened, _ := json.Marshal(Grant{AppID: 4242, Installation: 77, Read: []int64{10, 99}})
	_, err = s.keys.verifyGrant(GrantPrefix + b64(widened) + mac)
	assert.Error(t, err)
	_, err = s.keys.verifyGrant(body + ".AAAA")
	assert.Error(t, err)

	// A grant from a replaced App stops working rather than minting from the new one.
	setUpApp(t, s, 5555)
	_, err = s.Token(context.Background(), grant, false)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "no longer set up")
	assert.Empty(t, gh.mints)
}

func TestTokenMapsGitHubRefusals(t *testing.T) {
	gh := &fakeGitHub{mintErr: &apiError{Status: http.StatusNotFound, Op: "mint"}}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	grant, err := s.keys.signGrant(Grant{AppID: 4242, Installation: 77, Read: []int64{10}})
	require.NoError(t, err)
	_, err = s.Token(context.Background(), grant, false)
	var ce *githubconnect.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, http.StatusForbidden, ce.Status)
	assert.Contains(t, ce.Message, "no longer installed")
}

func TestSealedValuesKeepToTheirPurpose(t *testing.T) {
	k, err := newKeys(testKey(1))
	require.NoError(t, err)
	now := time.Now()
	sealed, err := k.sealValue(purposeSession, session{AppID: 1}, time.Minute, now)
	require.NoError(t, err)

	var got session
	require.NoError(t, k.open(purposeSession, sealed, &got, now))
	assert.Equal(t, int64(1), got.AppID)
	assert.Error(t, k.open(purposeResult, sealed, &got, now), "another purpose")
	assert.Error(t, k.open(purposeSession, sealed, &got, now.Add(2*time.Minute)), "expired")
	assert.Error(t, k.open(purposeSession, sealed[:len(sealed)-2]+"AA", &got, now), "tampered")
}

func TestManifestCreatesTheApp(t *testing.T) {
	var conversions []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conversions = append(conversions, r.Method+" "+r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 4242, "slug": "marmot-acme", "name": "Marmot acme", "html_url": "https://github.com/apps/marmot-acme",
			"client_id": "Iv1.new", "client_secret": "manifest-client-secret-never-stored-in-clear", "pem": "-----BEGIN RSA PRIVATE KEY-----\n...", "owner": map[string]any{"login": "acme"},
		})
	}))
	defer api.Close()
	s := newTestService(t, &fakeGitHub{})
	s.apiURL = api.URL

	w := httptest.NewRecorder()
	start, err := s.StartManifest(w, "https://marmot.example", "acme", "", "u1")
	require.NoError(t, err)
	u, _ := url.Parse(start.URL)
	assert.Equal(t, "https://github.com/organizations/acme/settings/apps/new", u.Scheme+"://"+u.Host+u.Path)
	var manifest map[string]any
	require.NoError(t, json.Unmarshal([]byte(start.Manifest), &manifest))
	assert.Equal(t, "Marmot marmot.example", manifest["name"])
	assert.Equal(t, "https://marmot.example"+BasePath+"/created", manifest["redirect_url"])
	assert.Equal(t, []any{"https://marmot.example" + BasePath + "/oauth"}, manifest["callback_urls"])
	assert.Equal(t, false, manifest["public"])
	ck := w.Result().Cookies()[0]

	// A redirect whose state is not this browser's is refused before GitHub is asked.
	r := httptest.NewRequest(http.MethodGet, BasePath+"/created?code=c&state=nope", nil)
	r.AddCookie(ck)
	w = httptest.NewRecorder()
	s.HandleCreated(w, r)
	assert.Equal(t, "https://marmot.example"+SettingsPath+"?github=failed", w.Header().Get("Location"))
	assert.Empty(t, conversions)

	r = httptest.NewRequest(http.MethodGet, BasePath+"/created?code=c0de&state="+u.Query().Get("state"), nil)
	r.AddCookie(ck)
	w = httptest.NewRecorder()
	s.HandleCreated(w, r)
	assert.Equal(t, "https://marmot.example"+SettingsPath+"?github=created", w.Header().Get("Location"))
	assert.Equal(t, []string{"POST /app-manifests/c0de/conversions"}, conversions)

	v, err := s.View(context.Background())
	require.NoError(t, err)
	assert.True(t, v.Configured)
	assert.Equal(t, "marmot-acme", v.Slug)
	assert.Equal(t, "acme", v.Owner)
	assert.Equal(t, "https://github.com/apps/marmot-acme/installations/new", v.InstallURL)

	// The credentials are stored encrypted.
	raw := s.store.settings.(*memStore).data[settingsKey]
	assert.NotContains(t, string(raw), "manifest-client-secret-never-stored-in-clear")
	assert.NotContains(t, string(raw), "PRIVATE KEY")
}

func TestManifestRefusesABadOrganisation(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	_, err := s.StartManifest(httptest.NewRecorder(), "https://marmot.example", "acme/../x", "", "u1")
	assert.Error(t, err)
}

func TestSaveExistingChecksTheKeyWithGitHub(t *testing.T) {
	gh := &fakeGitHub{infoErr: &apiError{Status: http.StatusUnauthorized, Op: "read app"}}
	s := newTestService(t, gh)
	_, err := s.SaveExisting(context.Background(), ExistingApp{AppID: "4242", ClientID: "Iv1.c", ClientSecret: "s", PrivateKey: "pem"}, "u1")
	assert.ErrorContains(t, err, "did not accept")
	ok, _ := s.Configured(context.Background())
	assert.False(t, ok)

	gh.infoErr, gh.info = nil, &appInfo{ID: 4242, Slug: "mine", Name: "Mine", HTMLURL: "https://github.com/apps/mine"}
	v, err := s.SaveExisting(context.Background(), ExistingApp{AppID: " 4242 ", ClientID: "Iv1.c", ClientSecret: "s", PrivateKey: "pem"}, "u1")
	require.NoError(t, err)
	assert.Equal(t, "mine", v.Slug)

	_, err = s.SaveExisting(context.Background(), ExistingApp{AppID: "x"}, "u1")
	assert.Error(t, err)
}

func TestRemoveStopsConnecting(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	setUpApp(t, s, 4242)
	require.NoError(t, s.Remove(context.Background(), "u1"))
	ok, err := s.Configured(context.Background())
	require.NoError(t, err)
	assert.False(t, ok)
	_, err = s.Session(context.Background(), testReturnURL, "cs", false)
	assert.True(t, errors.Is(err, githubconnect.ErrNotAvailable))
}

func TestNewNeedsAnEncryptionKey(t *testing.T) {
	enc, err := crypto.NewEncryptor(testKey(1))
	require.NoError(t, err)
	assert.Nil(t, New(&memStore{}, enc, nil))
	assert.Nil(t, New(&memStore{}, nil, testKey(1)))
}

func between(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	s = s[i+len(start):]
	j := strings.Index(s, end)
	if j < 0 {
		return ""
	}
	return s[:j]
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// GitHub sends the new App's private key back to the manifest's address, so only https, or http on this machine, may start one.
func TestManifestNeedsASecureAddress(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	for root, ok := range map[string]bool{
		"https://marmot.example": true,
		"http://localhost:5173":  true,
		"http://127.0.0.1:8080":  true,
		"http://marmot.corp":     false,
		"http://10.0.0.5:8080":   false,
	} {
		_, err := s.StartManifest(httptest.NewRecorder(), root, "", "", "u1")
		assert.Equal(t, ok, err == nil, root)
	}
}

func TestManifestRechecksTheUserOnTheWayBack(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("GitHub must not be asked for a user who can no longer set the App up")
	}))
	defer api.Close()
	s := newTestService(t, &fakeGitHub{})
	s.apiURL = api.URL
	s.AllowUser = func(context.Context, string) (bool, error) { return false, nil }

	w := httptest.NewRecorder()
	start, err := s.StartManifest(w, "https://marmot.example", "", "", "u1")
	require.NoError(t, err)
	u, _ := url.Parse(start.URL)
	r := httptest.NewRequest(http.MethodGet, BasePath+"/created?code=c0de&state="+u.Query().Get("state"), nil)
	r.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	s.HandleCreated(w, r)
	assert.Equal(t, "https://marmot.example"+SettingsPath+"?github=failed", w.Header().Get("Location"))
	ok, _ := s.Configured(context.Background())
	assert.False(t, ok)
}

func TestTokenNamesTheApp(t *testing.T) {
	s := newTestService(t, &fakeGitHub{})
	setUpApp(t, s, 4242)
	grant, err := s.keys.signGrant(Grant{AppID: 4242, Installation: 77, Read: []int64{10}})
	require.NoError(t, err)
	tok, err := s.Token(context.Background(), grant, false)
	require.NoError(t, err)
	assert.Equal(t, "marmot-acme", tok.AppSlug)
}
