package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testAppID          = "123456"
	testAppSlug        = "marmot-data"
	testInstallationID = 4242
)

var (
	testKeysOnce sync.Once
	testKeys     [2]*rsa.PrivateKey
)

// appTestKeys are two RSA keys, made once: the App's and a stranger's.
func appTestKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	testKeysOnce.Do(func() {
		for i := range testKeys {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			testKeys[i] = k
		}
	})
	return testKeys[0], testKeys[1]
}

// fakeApp is a GitHub App the fake GitHub knows: it checks each JWT
// against the App's public key and mints installation tokens.
type fakeApp struct {
	t       *testing.T
	id      string
	slug    string
	install int64
	key     *rsa.PublicKey
	// granted is what the installation holds; a token request asking for
	// more is refused with 422, as GitHub does.
	granted map[string]string
	// requested is the permissions each token request asked for, nil when
	// it asked for none.
	requested []map[string]string
	tokens    map[string]bool
	lifetime  time.Duration
}

func (f *fakeGitHub) withApp(t *testing.T, key *rsa.PublicKey) *fakeApp {
	f.app = &fakeApp{
		t: t, id: testAppID, slug: testAppSlug, install: testInstallationID, key: key,
		granted: map[string]string{
			"metadata": "read", "contents": "write", "pull_requests": "write",
			"issues": "write", "checks": "read", "statuses": "read",
		},
		tokens: map[string]bool{}, lifetime: time.Hour,
	}
	return f.app
}

// issued reports whether auth carries a token this App minted.
func (a *fakeApp) issued(auth string) bool {
	return a != nil && a.tokens[strings.TrimPrefix(auth, "Bearer ")]
}

// verifyJWT checks a JWT as GitHub does: RS256 by the App's key, issued by
// the App, and living at most ten minutes.
func (a *fakeApp) verifyJWT(auth string) error {
	raw, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return fmt.Errorf("no bearer")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return fmt.Errorf("not a JWT")
	}
	enc := base64.RawURLEncoding
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	h, _ := enc.DecodeString(parts[0])
	if err := json.Unmarshal(h, &header); err != nil || header.Alg != "RS256" {
		return fmt.Errorf("alg %q", header.Alg)
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(a.key, crypto.SHA256, digest[:], sig); err != nil {
		return fmt.Errorf("signature: %w", err)
	}
	var claims struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}
	c, _ := enc.DecodeString(parts[1])
	if err := json.Unmarshal(c, &claims); err != nil {
		return err
	}
	now := appClock().Unix()
	switch {
	case claims.Iss != a.id:
		return fmt.Errorf("iss %q", claims.Iss)
	case claims.Iat > now-59 || claims.Iat < now-61:
		return fmt.Errorf("iat %d is not a minute before %d", claims.Iat, now)
	case claims.Exp <= now || claims.Exp-claims.Iat > 600:
		return fmt.Errorf("exp %d", claims.Exp)
	}
	return nil
}

var permissionLevel = map[string]int{"read": 1, "write": 2}

// serve answers the App endpoints, which take the JWT. It reports whether
// the request was one of them.
func (a *fakeApp) serve(f *fakeGitHub, w http.ResponseWriter, req *http.Request) bool {
	seg := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	isApp := seg[0] == "app" || (len(seg) == 3 && (seg[0] == "orgs" || seg[0] == "users") && seg[2] == "installation")
	if !isApp {
		return false
	}
	if err := a.verifyJWT(req.Header.Get("Authorization")); err != nil {
		a.t.Logf("JWT refused: %v", err)
		fail(w, http.StatusUnauthorized, "A JSON web token could not be decoded")
		return true
	}
	switch {
	case req.Method == "GET" && len(seg) == 1:
		writeJSON(w, 200, map[string]any{"slug": a.slug, "id": 1})
	case req.Method == "GET" && len(seg) == 3:
		if seg[1] != f.owner || (seg[0] == "orgs") != (f.ownerType == "Organization") {
			fail(w, 404, "Not Found")
			return true
		}
		writeJSON(w, 200, map[string]any{"id": a.install})
	case req.Method == "POST" && len(seg) == 4 && seg[1] == "installations" && seg[3] == "access_tokens":
		if seg[2] != strconv.FormatInt(a.install, 10) {
			fail(w, 404, "Not Found")
			return true
		}
		var body struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		a.requested = append(a.requested, body.Permissions)
		for k, v := range body.Permissions {
			if permissionLevel[a.granted[k]] < permissionLevel[v] {
				fail(w, http.StatusUnprocessableEntity, "The permissions requested are not granted to this installation.")
				return true
			}
		}
		token := fmt.Sprintf("ghs_app-token-%d", len(a.requested))
		a.tokens[token] = true
		writeJSON(w, 201, map[string]any{"token": token, "expires_at": appClock().Add(a.lifetime).UTC().Format(time.RFC3339)})
	default:
		fail(w, 404, "Not Found")
	}
	return true
}

func writeKey(t *testing.T, path string, key *rsa.PrivateKey) {
	t.Helper()
	data := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

// appConfig is f's config signed in as the fake App instead of a token.
func appConfig(t *testing.T, f *fakeGitHub, extra map[string]any) (pluginsdk.RawConfig, string) {
	t.Helper()
	key, _ := appTestKeys(t)
	if f.app == nil {
		f.withApp(t, &key.PublicKey)
	}
	path := filepath.Join(t.TempDir(), "app.pem")
	writeKey(t, path, key)
	raw := f.config(map[string]any{"app_id": testAppID, "app_private_key_file": path})
	delete(raw, "token")
	maps.Copy(raw, extra)
	return raw, path
}

func discoverRaw(t *testing.T, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	s := &Source{}
	if _, err := s.Validate(raw); err != nil {
		return nil, err
	}
	return s.Discover(context.Background(), raw)
}

// frozenClock pins appClock for one test, returning a way to move it.
func frozenClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Now()
	appClock = func() time.Time { return now }
	t.Cleanup(func() { appClock = time.Now })
	return func(d time.Duration) { now = now.Add(d) }
}

// Discovery signs in as the App: it finds the owner's installation, mints
// a token holding only what discovery reads, and lists the installation.
func TestDiscoverAsGitHubApp(t *testing.T) {
	frozenClock(t)
	f := installationFixture(t)
	raw, _ := appConfig(t, f, nil)

	result, err := discoverRaw(t, raw)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"acme/pipelines", "acme/internal-tools"}, assetNames(result))
	assert.True(t, f.requested("GET /orgs/acme/installation"))
	assert.True(t, f.requested("GET /installation/repositories"), "an App token is an installation's, so its repositories are listed")
	require.Len(t, f.app.requested, 1)
	assert.Equal(t, map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read"}, f.app.requested[0])
}

func TestGitHubAppInstallationForAUser(t *testing.T) {
	frozenClock(t)
	f := installationFixture(t)
	f.ownerType = "User"
	raw, _ := appConfig(t, f, nil)
	_, err := discoverRaw(t, raw)
	require.NoError(t, err)
	assert.True(t, f.requested("GET /users/acme/installation"))
}

func TestGitHubAppConfiguredInstallationSkipsDiscovery(t *testing.T) {
	frozenClock(t)
	f := installationFixture(t)
	raw, _ := appConfig(t, f, map[string]any{"installation_id": testInstallationID, "limit_permissions": false})
	_, err := discoverRaw(t, raw)
	require.NoError(t, err)
	assert.False(t, f.requested("GET /orgs/acme/installation"))
	require.Len(t, f.app.requested, 1)
	assert.Nil(t, f.app.requested[0], "limit_permissions off asks for everything the installation holds")

}

func TestGitHubAppNotInstalled(t *testing.T) {
	frozenClock(t)
	f := installationFixture(t)
	f.owner = "elsewhere"
	raw, _ := appConfig(t, f, nil)
	raw["owner"] = "acme"
	_, err := discoverRaw(t, raw)
	require.ErrorContains(t, err, "not installed on acme")
}

// A token is reused until five minutes before it expires.
func TestGitHubAppTokenIsCachedUntilNearExpiry(t *testing.T) {
	advance := frozenClock(t)
	f := installationFixture(t)
	raw, _ := appConfig(t, f, nil)

	for range 2 {
		_, err := discoverRaw(t, raw)
		require.NoError(t, err)
	}
	assert.Len(t, f.app.requested, 1, "the second run reuses the token")

	advance(54 * time.Minute)
	_, err := discoverRaw(t, raw)
	require.NoError(t, err)
	assert.Len(t, f.app.requested, 1, "six minutes left is still enough")

	advance(2 * time.Minute)
	_, err = discoverRaw(t, raw)
	require.NoError(t, err)
	assert.Len(t, f.app.requested, 2, "four minutes left gets a new token")
}

// The key file is read again when it changes, so a rotated key takes effect
// without a restart.
func TestGitHubAppKeyFileIsReReadWhenItChanges(t *testing.T) {
	frozenClock(t)
	f := installationFixture(t)
	key, stranger := appTestKeys(t)
	raw, path := appConfig(t, f, nil)
	writeKey(t, path, stranger)
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(path, later, later))

	_, err := discoverRaw(t, raw)
	require.ErrorContains(t, err, "401")

	writeKey(t, path, key)
	later = later.Add(time.Hour)
	require.NoError(t, os.Chtimes(path, later, later))
	_, err = discoverRaw(t, raw)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("not a key"), 0o600))
	require.NoError(t, os.Chtimes(path, later.Add(time.Hour), later.Add(time.Hour)))
	_, err = discoverRaw(t, raw)
	require.ErrorContains(t, err, "no PEM block")
	assert.NotContains(t, err.Error(), "not a key", "errors never quote the key file")
}

func TestGitHubAppKeyInPKCS8(t *testing.T) {
	key, _ := appTestKeys(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	got, err := parseRSAKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	require.NoError(t, err)
	assert.True(t, key.Equal(got))
}

// Tools ask for write access only when the runner lets them change a
// repository, and write as the App's bot.
func TestToolsAsGitHubApp(t *testing.T) {
	frozenClock(t)
	f := toolFixture(t)
	f.login = ""
	raw, _ := appConfig(t, f, nil)

	e, err := newEngine(raw, "task_run:42")
	require.NoError(t, err)
	_, err = e.Execute(context.Background(), request(toolReadFile, map[string]any{"repo": "pipelines", "path": "README.md"}))
	require.NoError(t, err)
	readOnly := map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read", "checks": "read", "statuses": "read"}
	assert.Equal(t, readOnly, f.app.requested[len(f.app.requested)-1])

	raw["tools"] = map[string]any{"repos": []string{"pipelines"}}
	e, err = newEngine(raw, "task_run:42")
	require.NoError(t, err)
	openOne(t, f, e)
	got := f.app.requested[len(f.app.requested)-1]
	assert.Equal(t, "write", got["contents"])
	assert.Equal(t, "write", got["pull_requests"])
	assert.Equal(t, "write", got["issues"])

	// The App's own bot wrote comment 2; comment 1 is another app's.
	markedComment(f, 1, "github-actions[bot]", "github-actions")
	markedComment(f, 2, testAppSlug+"[bot]", testAppSlug)
	_, err = e.Plan(context.Background(), deleteRequest(1))
	require.ErrorIs(t, err, ErrNotOurs)
	planAndExecute(t, f, e, deleteRequest(2))
	assert.NotContains(t, f.comments, int64(2))
}

func TestGitHubAppMissingPermissionIsExplained(t *testing.T) {
	frozenClock(t)
	f := toolFixture(t)
	raw, _ := appConfig(t, f, map[string]any{"tools": map[string]any{"repos": []string{"pipelines"}}})
	f.app.granted["issues"] = "read"
	e, err := newEngine(raw, "task_run:42")
	require.NoError(t, err)
	_, err = e.Execute(context.Background(), request(toolReadFile, map[string]any{"repo": "pipelines", "path": "README.md"}))
	require.ErrorContains(t, err, "issues: write")
}

func TestGitHubAppConfigValidation(t *testing.T) {
	f := newFake(t)
	key, _ := appTestKeys(t)
	path := filepath.Join(t.TempDir(), "app.pem")
	writeKey(t, path, key)
	for name, tc := range map[string]struct {
		extra map[string]any
		want  string
	}{
		"token and app":    {map[string]any{"app_id": testAppID, "app_private_key_file": path}, "mutually exclusive"},
		"no key file":      {map[string]any{"token": nil, "app_id": testAppID}, "app_private_key_file is required"},
		"no app id":        {map[string]any{"token": nil, "app_private_key_file": path}, "app_id must be"},
		"bad app id":       {map[string]any{"token": nil, "app_id": "12; rm", "app_private_key_file": path}, "app_id must be"},
		"with connection":  {map[string]any{"token": nil, "connection": "mgg1.x.y", "app_id": testAppID, "app_private_key_file": path}, "Connect to GitHub"},
		"bad installation": {map[string]any{"token": nil, "app_id": testAppID, "app_private_key_file": path, "installation_id": -1}, "installation_id"},
	} {
		raw := f.config(nil)
		for k, v := range tc.extra {
			if v == nil {
				delete(raw, k)
			} else {
				raw[k] = v
			}
		}
		_, err := (&Source{}).Validate(raw)
		require.ErrorContains(t, err, tc.want, name)
	}
	raw := f.config(map[string]any{"app_id": "Iv23liABCdef.123", "app_private_key_file": path})
	delete(raw, "token")
	_, err := (&Source{}).Validate(raw)
	require.NoError(t, err, "a client ID is an issuer too")
}

func TestGitHubAppFieldsInTheForm(t *testing.T) {
	spec := Meta().ConfigSpec
	byName := map[string]pluginsdk.ConfigField{}
	for _, f := range spec {
		byName[f.Name] = f
	}
	tokenUnset := &pluginsdk.ShowWhen{Field: "token", Operator: pluginsdk.ShowWhenUnset}
	for _, name := range []string{"app_id", "app_private_key_file", "installation_id"} {
		f, ok := byName[name]
		require.True(t, ok, name)
		assert.Equal(t, tokenUnset, f.ShowWhen, name)
		assert.False(t, f.Sensitive, "%s is not a secret: the key stays in its file", name)
	}
	assert.Equal(t, &pluginsdk.ShowWhen{Field: "app_id", Operator: pluginsdk.ShowWhenSet}, byName["limit_permissions"].ShowWhen)
	assert.Equal(t, "true", fmt.Sprint(byName["limit_permissions"].Default))
	for _, name := range []string{"app_id", "app_private_key_file", "installation_id", "limit_permissions"} {
		assert.Equal(t, 1, strings.Count(strings.TrimSuffix(byName[name].Description, "."), ". ")+1, "%s: one sentence", name)
		label := byName[name].Label
		words := strings.Fields(label)
		for _, w := range words[1:] {
			if w != "GitHub" && w != "App" && w != "ID" {
				assert.Equal(t, strings.ToLower(w), w, "%s: sentence case", label)
			}
		}
	}
	assert.True(t, slices.ContainsFunc(spec, func(f pluginsdk.ConfigField) bool { return f.Name == "token" }))
}
