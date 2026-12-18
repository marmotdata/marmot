package oauthconnect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	pluginID     = "kelp-data/catalog"
	field        = "access_token"
	clientID     = "client-123"
	clientSecret = "client-secret-shh"
	redirectURI  = "https://marmot.example.com" + CallbackPath
)

type approved map[string]pluginsdk.Permissions

func (a approved) ApprovedPermissions(_ context.Context, id string) (pluginsdk.Permissions, error) {
	p, ok := a[id]
	if !ok {
		return pluginsdk.Permissions{}, fmt.Errorf("plugin %s is not approved", id)
	}
	return p, nil
}

func signInPermissions(tokenHost string) pluginsdk.Permissions {
	return pluginsdk.Permissions{
		Network: []pluginsdk.NetworkRule{{Host: "auth.example.com", Port: 443}},
		SignIn: []pluginsdk.HostSignIn{{
			Type:         pluginsdk.HostSignInOAuth2,
			AuthorizeURL: "https://auth.example.com/oauth/authorize",
			TokenURL:     "https://" + tokenHost + "/oauth/token",
			Scopes:       []string{"catalog.read", "offline"},
			TokenField:   field,
		}},
	}
}

// provider is a token endpoint that checks PKCE and the client's credentials and rotates refresh tokens.
type provider struct {
	mu         sync.Mutex
	challenge  string
	issued     int
	refreshed  []string
	failWith   int
	refreshTok string
	// postOnly makes the provider take the client's credentials only in the form body and refuse HTTP Basic, and refuseClient makes it refuse the client however it is sent.
	postOnly     bool
	refuseClient bool
	// basicCalls and postCalls count the requests that carried the client's credentials each way.
	basicCalls, postCalls int
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		p.basicCalls++
	} else if r.PostForm.Has("client_secret") {
		p.postCalls++
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if p.refuseClient || (basic && p.postOnly) || id != clientID || secret != clientSecret {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
		return
	}
	if p.failWith != 0 {
		w.WriteHeader(p.failWith)
		// A careless provider echoes what it was sent.
		_, _ = fmt.Fprintf(w, `{"error":"invalid_grant","error_description":"refresh token %s and secret %s refused"}`, r.Form.Get("refresh_token"), secret) //nolint:gosec // G705: a test server answering JSON to the client under test
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "the-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge || r.Form.Get("redirect_uri") != redirectURI {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
	case "refresh_token":
		p.refreshed = append(p.refreshed, r.Form.Get("refresh_token"))
		if r.Form.Get("refresh_token") != p.refreshTok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.issued++
	p.refreshTok = fmt.Sprintf("refresh-%d", p.issued)
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("access-%d", p.issued), "token_type": "Bearer", "expires_in": 3600, "refresh_token": p.refreshTok})
}

type harness struct {
	s        *Service
	provider *provider
	clock    *time.Time
}

func newHarness(t *testing.T, perms approved) *harness {
	t.Helper()
	p := &provider{}
	server := httptest.NewTLSServer(p)
	t.Cleanup(server.Close)
	// Every name the tests use reaches the test provider, which holds a certificate for example.com.
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: transport.TLSClientConfig.RootCAs, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	key := bytes.Repeat([]byte{7}, 32)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	h := &harness{provider: p, clock: &now}
	h.s = New(Config{DB: pgtest.TempDB(t), Encryptor: enc, EncryptionKey: key, Approvals: perms, HTTPClient: &http.Client{Transport: transport}, Now: func() time.Time { return *h.clock }})
	require.NotNil(t, h.s)
	return h
}

// connect runs the whole flow for user and returns the grant.
func (h *harness) connect(t *testing.T, user string) *Connected {
	t.Helper()
	ctx := context.Background()
	started, err := h.s.Start(ctx, pluginID, field, user, redirectURI)
	require.NoError(t, err)
	u, err := url.Parse(started.URL)
	require.NoError(t, err)
	h.provider.challenge = u.Query().Get("code_challenge")
	connected, err := h.s.Finish(ctx, started.Cookie, "the-code", u.Query().Get("state"), user)
	require.NoError(t, err)
	return connected
}

func TestConnectWithPKCEAndInject(t *testing.T) {
	h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
	ctx := context.Background()
	require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))

	started, err := h.s.Start(ctx, pluginID, field, "u1", redirectURI)
	require.NoError(t, err)
	u, err := url.Parse(started.URL)
	require.NoError(t, err)
	q := u.Query()
	assert.Equal(t, "auth.example.com", u.Host)
	assert.Equal(t, "code", q.Get("response_type"))
	assert.Equal(t, clientID, q.Get("client_id"))
	assert.Equal(t, redirectURI, q.Get("redirect_uri"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.Len(t, q.Get("code_challenge"), 43)
	assert.Equal(t, "catalog.read offline", q.Get("scope"))
	assert.NotContains(t, started.URL, clientSecret)
	assert.True(t, h.s.CheckState(started.Cookie, q.Get("state")))
	assert.False(t, h.s.CheckState(started.Cookie, "other"))

	t.Run("without the verifier the provider refuses the code", func(t *testing.T) {
		h.provider.challenge = "not-the-challenge"
		_, err := h.s.Finish(ctx, started.Cookie, "the-code", q.Get("state"), "u1")
		require.ErrorIs(t, err, ErrProvider)
		assert.ErrorContains(t, err, "invalid_grant")
	})

	h.provider.challenge = q.Get("code_challenge")
	connected, err := h.s.Finish(ctx, started.Cookie, "the-code", q.Get("state"), "u1")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(connected.Grant, GrantPrefix))
	assert.Equal(t, pluginID, connected.PluginID)
	assert.Equal(t, field, connected.TokenField)
	for _, secret := range []string{"refresh-1", "access-1", clientSecret} {
		assert.NotContains(t, connected.Grant, secret)
	}

	config := map[string]any{field: connected.Grant, "host": "catalog.example.com"}
	keys, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
	require.NoError(t, err)
	assert.Equal(t, []string{field}, keys)
	assert.Equal(t, "access-1", config[field])
	assertNoSecrets(t, config)

	t.Run("a token still good is used without asking the provider", func(t *testing.T) {
		*h.clock = h.clock.Add(30 * time.Minute)
		config := map[string]any{field: connected.Grant}
		_, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
		require.NoError(t, err)
		assert.Equal(t, "access-1", config[field])
		assert.Empty(t, h.provider.refreshed)
	})

	t.Run("an expiring token is refreshed and the refresh token rotated", func(t *testing.T) {
		*h.clock = h.clock.Add(2 * time.Hour)
		config := map[string]any{field: connected.Grant}
		_, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
		require.NoError(t, err)
		assert.Equal(t, "access-2", config[field])
		assertNoSecrets(t, config)

		*h.clock = h.clock.Add(2 * time.Hour)
		config = map[string]any{field: connected.Grant}
		_, err = h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
		require.NoError(t, err)
		assert.Equal(t, "access-3", config[field])
		assert.Equal(t, []string{"refresh-1", "refresh-2"}, h.provider.refreshed)
	})

	t.Run("a refused refresh names neither the refresh token nor the secret", func(t *testing.T) {
		*h.clock = h.clock.Add(2 * time.Hour)
		h.provider.failWith = http.StatusBadRequest
		defer func() { h.provider.failWith = 0 }()
		config := map[string]any{field: connected.Grant}
		_, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
		require.ErrorIs(t, err, ErrProvider)
		assert.ErrorContains(t, err, "invalid_grant")
		for _, secret := range []string{"refresh-3", clientSecret} {
			assert.NotContains(t, err.Error(), secret)
		}
		assert.Equal(t, connected.Grant, config[field], "nothing is written on failure")
	})

	t.Run("a pasted token is left alone", func(t *testing.T) {
		config := map[string]any{field: "pasted-token"}
		keys, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
		require.NoError(t, err)
		assert.Empty(t, keys)
		assert.Equal(t, "pasted-token", config[field])
	})

	t.Run("the grant is good only for its plugin and setting", func(t *testing.T) {
		other := signInPermissions("auth.example.com")
		_, err := h.s.Inject(ctx, "mallory/catalog", other, map[string]any{field: connected.Grant})
		require.ErrorIs(t, err, ErrConnection)
		moved := signInPermissions("auth.example.com")
		moved.SignIn[0].TokenField = "password"
		_, err = h.s.Inject(ctx, pluginID, moved, map[string]any{"password": connected.Grant})
		require.ErrorIs(t, err, ErrConnection)
		forged := connected.Grant[:strings.LastIndexByte(connected.Grant, '.')] + ".AAAA"
		_, err = h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), map[string]any{field: forged})
		require.ErrorIs(t, err, ErrConnection)
	})

	t.Run("replacing the OAuth app ends the connections made through the old one", func(t *testing.T) {
		require.NoError(t, h.s.SetApp(ctx, pluginID, field, "client-456", "other-secret", "admin"))
		_, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), map[string]any{field: connected.Grant})
		require.ErrorIs(t, err, ErrConnection)
	})
}

// assertNoSecrets checks that nothing the plugin receives is a credential it must never hold.
func assertNoSecrets(t *testing.T, config map[string]any) {
	t.Helper()
	data, err := json.Marshal(config)
	require.NoError(t, err)
	for _, secret := range []string{clientSecret, "refresh-", GrantPrefix} {
		assert.NotContains(t, string(data), secret)
	}
}

func TestClientCredentialsInTheFormWhenBasicIsRefused(t *testing.T) {
	ctx := context.Background()

	t.Run("a provider that takes HTTP Basic is never sent the secret in the form", func(t *testing.T) {
		h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
		require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
		h.connect(t, "u1")
		assert.Equal(t, 1, h.provider.basicCalls)
		assert.Zero(t, h.provider.postCalls)
	})

	t.Run("a provider that answers invalid_client to HTTP Basic is asked again with the form", func(t *testing.T) {
		h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
		h.provider.postOnly = true
		require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
		connected := h.connect(t, "u1")
		assert.Equal(t, 1, h.provider.basicCalls)
		assert.Equal(t, 1, h.provider.postCalls)

		*h.clock = h.clock.Add(2 * time.Hour)
		config := map[string]any{field: connected.Grant}
		_, err := h.s.Inject(ctx, pluginID, signInPermissions("auth.example.com"), config)
		require.NoError(t, err)
		assert.Equal(t, "access-2", config[field], "the refresh goes through the form too")
		assertNoSecrets(t, config)
	})

	t.Run("a client refused both ways is asked once more and no more", func(t *testing.T) {
		h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
		h.provider.refuseClient = true
		require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
		started, err := h.s.Start(ctx, pluginID, field, "u1", redirectURI)
		require.NoError(t, err)
		u, err := url.Parse(started.URL)
		require.NoError(t, err)
		_, err = h.s.Finish(ctx, started.Cookie, "the-code", u.Query().Get("state"), "u1")
		require.ErrorIs(t, err, ErrProvider)
		assert.ErrorContains(t, err, "invalid_client")
		assert.NotContains(t, err.Error(), clientSecret)
		assert.Equal(t, 1, h.provider.basicCalls)
		assert.Equal(t, 1, h.provider.postCalls)
	})

	t.Run("another refusal is not retried", func(t *testing.T) {
		h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
		require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
		started, err := h.s.Start(ctx, pluginID, field, "u1", redirectURI)
		require.NoError(t, err)
		u, err := url.Parse(started.URL)
		require.NoError(t, err)
		h.provider.challenge = "not-the-challenge"
		_, err = h.s.Finish(ctx, started.Cookie, "the-code", u.Query().Get("state"), "u1")
		require.ErrorIs(t, err, ErrProvider)
		assert.ErrorContains(t, err, "invalid_grant")
		assert.Equal(t, 1, h.provider.basicCalls)
		assert.Zero(t, h.provider.postCalls)
	})
}

func TestStateTampering(t *testing.T) {
	h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
	ctx := context.Background()
	require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
	started, err := h.s.Start(ctx, pluginID, field, "u1", redirectURI)
	require.NoError(t, err)
	u, _ := url.Parse(started.URL)
	h.provider.challenge = u.Query().Get("code_challenge")
	state := u.Query().Get("state")

	flipped := []byte(started.Cookie)
	flipped[len(flipped)/2] ^= 1
	cases := map[string]func() error{
		"another state": func() error {
			_, err := h.s.Finish(ctx, started.Cookie, "the-code", state+"x", "u1")
			return err
		},
		"no state": func() error {
			_, err := h.s.Finish(ctx, started.Cookie, "the-code", "", "u1")
			return err
		},
		"a changed cookie": func() error {
			_, err := h.s.Finish(ctx, string(flipped), "the-code", state, "u1")
			return err
		},
		"another user": func() error {
			_, err := h.s.Finish(ctx, started.Cookie, "the-code", state, "u2")
			return err
		},
		"another instance's cookie": func() error {
			other, err := newKeys(bytes.Repeat([]byte{8}, 32))
			require.NoError(t, err)
			cookie, err := other.seal(purposeFlow, flow{State: state, User: "u1", PluginID: pluginID, Field: field}, flowTTL, *h.clock)
			require.NoError(t, err)
			_, err = h.s.Finish(ctx, cookie, "the-code", state, "u1")
			return err
		},
		"an expired connect": func() error {
			later := h.clock.Add(flowTTL + time.Second)
			s := *h.s
			s.now = func() time.Time { return later }
			_, err := s.Finish(ctx, started.Cookie, "the-code", state, "u1")
			return err
		},
	}
	for name, finish := range cases {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, finish(), ErrFlow)
		})
	}
	assert.Zero(t, h.provider.issued, "no code was traded")
}

func TestSignInURLsMustBeCovered(t *testing.T) {
	uncovered := signInPermissions("tokens.example.net")
	h := newHarness(t, approved{pluginID: uncovered})
	ctx := context.Background()

	require.ErrorIs(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"), ErrNotCovered)
	_, err := h.s.Start(ctx, pluginID, field, "u1", redirectURI)
	require.ErrorIs(t, err, ErrNotCovered)
	list, err := h.s.SignIns(ctx, pluginID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Contains(t, list[0].Problem, "tokens.example.net:443")
	assert.False(t, list[0].Configured)

	grant, err := h.s.keys.signGrant(grantClaims{Connection: "00000000-0000-0000-0000-000000000000", PluginID: pluginID, Field: field})
	require.NoError(t, err)
	_, err = h.s.Inject(ctx, pluginID, uncovered, map[string]any{field: grant})
	require.ErrorIs(t, err, ErrNotCovered)
	assert.Zero(t, h.provider.issued)

	t.Run("an http URL is never covered", func(t *testing.T) {
		plain := signInPermissions("auth.example.com")
		plain.SignIn[0].TokenURL = "http://auth.example.com/oauth/token"
		require.ErrorIs(t, covered(plain, plain.SignIn[0]), ErrNotCovered)
	})
	t.Run("a sign-in the plugin does not declare is refused", func(t *testing.T) {
		require.ErrorIs(t, h.s.SetApp(ctx, pluginID, "password", clientID, clientSecret, "admin"), ErrNoSignIn)
		require.ErrorIs(t, h.s.SetApp(ctx, "postgresql", field, clientID, clientSecret, "admin"), ErrNoSignIn)
	})
}

func TestTokenURLAddressesMarmotNeverDials(t *testing.T) {
	client := New(Config{DB: &pgxpool.Pool{}, Encryptor: &crypto.Encryptor{}, EncryptionKey: bytes.Repeat([]byte{7}, 32), Approvals: approved{}}).http
	for _, target := range []string{"https://169.254.169.254/token", "https://127.0.0.1:1/token", "https://[fd00:ec2::254]/token", "https://10.0.0.1:1/token", "https://192.168.1.1:1/token", "https://[::1]:1/token"} {
		_, err := client.Post(target, "application/x-www-form-urlencoded", strings.NewReader("")) //nolint:noctx // a refused dial, no request is sent
		require.Error(t, err, target)
		assert.Contains(t, err.Error(), "not one Marmot connects to", target)
	}
}

func TestStoredSecretsAreEncrypted(t *testing.T) {
	h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
	ctx := context.Background()
	require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
	h.connect(t, "u1")
	var raw string
	require.NoError(t, h.s.store.db.QueryRow(ctx, `SELECT a.client_secret || c.refresh_token || c.access_token FROM community_oauth_apps a JOIN community_oauth_connections c USING (plugin_id, token_field)`).Scan(&raw))
	for _, secret := range []string{clientSecret, "refresh-1", "access-1"} {
		assert.NotContains(t, raw, secret)
	}
}

func TestAGrantBelongsToThePipelineThatFirstUsedIt(t *testing.T) {
	h := newHarness(t, approved{pluginID: signInPermissions("auth.example.com")})
	ctx := context.Background()
	require.NoError(t, h.s.SetApp(ctx, pluginID, field, clientID, clientSecret, "admin"))
	connected := h.connect(t, "u1")
	perms := signInPermissions("auth.example.com")
	const orders, other = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"

	// Testing the settings before the pipeline is saved does not bind the connection.
	_, err := h.s.Inject(ctx, pluginID, perms, map[string]any{field: connected.Grant})
	require.NoError(t, err)

	_, err = h.s.Inject(plugin.WithScheduleID(ctx, orders), pluginID, perms, map[string]any{field: connected.Grant})
	require.NoError(t, err)
	_, err = h.s.Inject(plugin.WithScheduleID(ctx, orders), pluginID, perms, map[string]any{field: connected.Grant})
	require.NoError(t, err)

	config := map[string]any{field: connected.Grant}
	_, err = h.s.Inject(plugin.WithScheduleID(ctx, other), pluginID, perms, config)
	require.ErrorIs(t, err, ErrConnection)
	assert.Equal(t, connected.Grant, config[field], "nothing is written when the grant is refused")
	_, err = h.s.Inject(ctx, pluginID, perms, map[string]any{field: connected.Grant})
	require.ErrorIs(t, err, ErrConnection, "a bound grant is not used outside its pipeline")
}
