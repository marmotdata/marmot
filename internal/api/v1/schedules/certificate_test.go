package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	shownFingerprint   = strings.TrimSuffix(strings.Repeat("AA:", 32), ":")
	trustedFingerprint = strings.TrimSuffix(strings.Repeat("BB:", 32), ":")
)

// guardedSource shows one certificate and connects once it is trusted.
type guardedSource struct{}

func (guardedSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return c, nil
}

func (guardedSource) Discover(_ context.Context, c plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	switch c[pluginsdk.CertificateFingerprintField] {
	case shownFingerprint:
		return &plugin.DiscoveryResult{}, nil
	case nil, "":
		return nil, &pluginsdk.CertificateError{Message: "not trusted", Fingerprint: shownFingerprint, Product: "server hunter2 " + strings.Repeat("y", 400), Where: "its\nown page " + strings.Repeat("x", 400)}
	}
	return nil, &pluginsdk.CertificateError{Message: "changed", Fingerprint: shownFingerprint, Changed: true}
}

func registerGuardedPlugin(t *testing.T) {
	t.Helper()
	plugin.GetLoadState().MarkReady()
	if _, err := plugin.GetRegistry().Get("schedtest-guarded"); err == nil {
		return
	}
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "schedtest-guarded", ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "password", Sensitive: true}, {Name: pluginsdk.CertificateFingerprintField}}}, guardedSource{}))
}

func TestTestConnectionShowsTheCertificate(t *testing.T) {
	registerGuardedPlugin(t)
	h, repo, enc := newTestHandler(t, storedSchedule("schedtest-guarded"))
	test := func(id, fingerprint string) *runs.UntrustedCertificate {
		t.Helper()
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-guarded", ScheduleID: id, Config: map[string]interface{}{"host": "db.internal", "password": "hunter2", pluginsdk.CertificateFingerprintField: fingerprint}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, resp.Result)
		require.False(t, resp.Result.Succeeded)
		return resp.Result.Certificate
	}

	first := test("", "")
	require.NotNil(t, first)
	assert.False(t, first.Changed)
	assert.Equal(t, shownFingerprint, first.Fingerprint)
	assert.True(t, strings.HasPrefix(first.Product, "server [redacted] yy"), first.Product)
	assert.LessOrEqual(t, len(first.Product), 70)
	assert.NotContains(t, first.Where, "\n")
	assert.LessOrEqual(t, len(first.Where), 210)

	unread, _ := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-guarded", Config: map[string]interface{}{"host": "db.internal", "Certificate_Fingerprint": shownFingerprint}})
	assert.Equal(t, http.StatusBadRequest, unread.Code, unread.Body.String())

	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	saved := storedSchedule("schedtest-guarded")
	saved.Config[pluginsdk.CertificateFingerprintField] = trustedFingerprint
	saved.Certificate = &runs.TrustedCertificate{Fingerprint: trustedFingerprint, TrustedBy: "Alice", TrustedAt: &at}
	require.NoError(t, runs.EncryptScheduleConfig(saved, enc))
	repo.schedules[saved.ID] = saved
	for _, fingerprint := range []string{"", trustedFingerprint} {
		changed := test("sched-1", fingerprint)
		require.NotNil(t, changed)
		assert.True(t, changed.Changed)
		assert.Equal(t, trustedFingerprint, changed.TrustedFingerprint)
		assert.Equal(t, "Alice", changed.TrustedBy)
		assert.Equal(t, &at, changed.TrustedAt)
	}
}

// appTokens is an auth service that knows one token, given to an app.
type appTokens struct{ auth.Service }

func (appTokens) ValidateToken(_ context.Context, token string) (*auth.Claims, error) {
	switch token {
	case "own":
		return &auth.Claims{}, nil
	case "app":
		return &auth.Claims{ClientID: "some-agent"}, nil
	}
	return nil, errors.New("unknown token")
}

func TestOnlyAPersonTrustsACertificate(t *testing.T) {
	registerGuardedPlugin(t)
	person := auth.NewUserPrincipal(&user.User{ID: "u-1", Username: "alice", Name: "Alice", Active: true})
	cases := map[string]struct {
		credential string
		token      string
		assistant  bool
		may        bool
	}{
		"their own sign-in":        {credential: auth.CredentialSession, token: "own", may: true},
		"an API key":               {credential: auth.CredentialUserAPIKey, may: true},
		"a provider's own token":   {credential: auth.CredentialOIDC, token: "ci"},
		"an app signed in as them": {credential: auth.CredentialSession, token: "app"},
		"a chat":                   {credential: auth.CredentialChat},
		"the assistant":            {credential: auth.CredentialSession, token: "own", assistant: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h, repo, _ := newTestHandler(t, storedSchedule("schedtest-guarded"))
			h.authSvc = appTokens{}
			put := func(password, fingerprint string) *httptest.ResponseRecorder {
				body, err := json.Marshal(UpdateScheduleRequest{Name: "warehouse", PluginID: "schedtest-guarded", Enabled: true, Config: map[string]interface{}{"host": "db.internal", "password": password, pluginsdk.CertificateFingerprintField: fingerprint}})
				require.NoError(t, err)
				ctx := context.WithValue(context.Background(), common.PrincipalContextKey, person)
				ctx = context.WithValue(ctx, common.ContextKey("credential"), auth.Credential{Type: tc.credential})
				if tc.assistant {
					ctx = origin.WithAssistant(ctx)
				}
				r := httptest.NewRequest(http.MethodPut, "/api/v1/ingestion/schedules/sched-1", strings.NewReader(string(body))).WithContext(ctx)
				r.SetPathValue("id", "sched-1")
				r.Header.Set("Authorization", "Bearer "+tc.token)
				rec := httptest.NewRecorder()
				h.updateSchedule(rec, r)
				return rec
			}

			// What a plugin would read all the same, though Marmot looks for it elsewhere or cannot read it, is refused to everybody.
			for _, config := range []map[string]interface{}{
				{"Certificate_Fingerprint": shownFingerprint},
				{"CERTIFICATE_FINGERPRINT": ""},
				{"<<": map[string]interface{}{pluginsdk.CertificateFingerprintField: shownFingerprint}},
				{pluginsdk.CertificateFingerprintField: []string{shownFingerprint}},
				{pluginsdk.CertificateFingerprintField: "\u0085" + shownFingerprint},
				{pluginsdk.CertificateFingerprintField: shownFingerprint[:5] + "\u0085" + shownFingerprint[5:]},
				{pluginsdk.CertificateFingerprintField: "\u00a0" + shownFingerprint},
			} {
				body, err := json.Marshal(CreateScheduleRequest{Name: "odd", PluginID: "schedtest-guarded", Config: config})
				require.NoError(t, err)
				ctx := context.WithValue(context.WithValue(context.Background(), common.PrincipalContextKey, person), common.ContextKey("credential"), auth.Credential{Type: tc.credential})
				r := httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/schedules", strings.NewReader(string(body))).WithContext(ctx)
				r.Header.Set("Authorization", "Bearer "+tc.token)
				odd := httptest.NewRecorder()
				h.createSchedule(odd, r)
				assert.Equal(t, http.StatusBadRequest, odd.Code, odd.Body.String())
			}

			// A save that leaves the certificate alone is nobody's business.
			require.Equal(t, http.StatusOK, put(plugin.SensitiveMask, "").Code)
			rec := put("hunter2", shownFingerprint)
			if tc.may {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Equal(t, shownFingerprint, repo.schedules["sched-1"].Config[pluginsdk.CertificateFingerprintField])
				assert.Equal(t, map[bool]string{false: "Alice", true: "Alice (API key)"}[tc.credential == auth.CredentialUserAPIKey], repo.schedules["sched-1"].Certificate.TrustedBy)
				// Trusting another server never hands it the stored password (D-14).
				assert.Equal(t, http.StatusBadRequest, put(plugin.SensitiveMask, trustedFingerprint).Code)
				assert.Equal(t, shownFingerprint, repo.schedules["sched-1"].Config[pluginsdk.CertificateFingerprintField])
				return
			}
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			assert.Empty(t, repo.schedules["sched-1"].Config[pluginsdk.CertificateFingerprintField])

			body, err := json.Marshal(CreateScheduleRequest{Name: "other", PluginID: "schedtest-guarded", Config: map[string]interface{}{pluginsdk.CertificateFingerprintField: shownFingerprint}})
			require.NoError(t, err)
			ctx := context.WithValue(context.WithValue(context.Background(), common.PrincipalContextKey, person), common.ContextKey("credential"), auth.Credential{Type: tc.credential})
			if tc.assistant {
				ctx = origin.WithAssistant(ctx)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/schedules", strings.NewReader(string(body))).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+tc.token)
			created := httptest.NewRecorder()
			h.createSchedule(created, r)
			assert.Equal(t, http.StatusForbidden, created.Code, created.Body.String())
		})
	}
}
