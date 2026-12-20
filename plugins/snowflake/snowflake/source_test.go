package snowflake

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
	"net/http"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestValidateAppliesDefaults(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"account": "myorg-test", "token": "x"})
	require.NoError(t, err)
	assert.True(t, cfg.ExcludeSystemDatabases)
	assert.True(t, cfg.IncludeStages && cfg.IncludePipes && cfg.IncludeStreams && cfg.IncludeTasks && cfg.IncludeDynamicTables)
	assert.True(t, cfg.IncludeFunctions && cfg.IncludeWarehouses && cfg.IncludeTags && cfg.IncludeLineage)
	assert.Equal(t, 7, cfg.LineageLookbackDays)
	assert.Equal(t, 300, cfg.StatementTimeout)
	assert.Equal(t, "programmatic_access_token", cfg.TokenType)

	cfg, err = loadConfig(pluginsdk.RawConfig{"account": "myorg-test", "token": "x", "include_tags": false, "exclude_system_databases": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeTags)
	assert.False(t, cfg.ExcludeSystemDatabases)
}

func TestValidateRefusesBadConfigs(t *testing.T) {
	_, pemKey := testKey(t)
	cases := map[string]pluginsdk.RawConfig{
		"no account":                {"token": "x"},
		"no credential":             {"account": "a"},
		"two credentials":           {"account": "a", "token": "x", "private_key": pemKey, "user": "U"},
		"key without user":          {"account": "a", "private_key": pemKey},
		"not a key":                 {"account": "a", "private_key": "nope", "user": "U"},
		"plain http to a host":      {"account": "a", "token": "x", "url": "http://example.com"},
		"url with a path":           {"account": "a", "token": "x", "url": "https://example.com/api"},
		"account with a slash":      {"account": "a/b", "token": "x"},
		"lookback out of range":     {"account": "a", "token": "x", "lineage_lookback_days": 400},
		"unknown token type":        {"account": "a", "token": "x", "token_type": "password"},
		"statement timeout too big": {"account": "a", "token": "x", "statement_timeout_seconds": 99999},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(raw)
			assert.Error(t, err)
		})
	}
}

func TestEncryptedKeyIsRefused(t *testing.T) {
	_, err := parsePrivateKey("-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n")
	assert.ErrorIs(t, err, errEncryptedKey)
}

func TestBaseURL(t *testing.T) {
	for account, want := range map[string]string{
		"myorg-analytics":                          "https://myorg-analytics.snowflakecomputing.com",
		"MyOrg_Analytics":                          "https://myorg-analytics.snowflakecomputing.com",
		"xy12345.eu-west-1":                        "https://xy12345.eu-west-1.snowflakecomputing.com",
		"xy12345.eu-west-1.snowflakecomputing.com": "https://xy12345.eu-west-1.snowflakecomputing.com",
	} {
		u, err := (&Config{Account: account}).baseURL()
		require.NoError(t, err)
		assert.Equal(t, want, u.String())
	}
	u, err := (&Config{Account: "a", URL: "http://127.0.0.1:9999/"}).baseURL()
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:9999", u.String())
	assert.Equal(t, "myorg-analytics.snowflakecomputing.com:443", (&Config{Account: "MYORG-ANALYTICS"}).zoneHost())
}

func TestConfigSpecHidesConnectedFields(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		fields[f.Name] = f
	}
	conn := fields["connection"]
	assert.True(t, conn.Hidden)
	assert.True(t, conn.Sensitive)
	for _, name := range []string{"token", "private_key"} {
		assert.True(t, fields[name].Sensitive, name)
		require.NotNil(t, fields[name].ShowWhen, name)
		assert.Equal(t, "connection", fields[name].ShowWhen.Field, name)
		assert.Equal(t, pluginsdk.ShowWhenUnset, fields[name].ShowWhen.Operator, name)
	}
	for name, f := range fields {
		if name != "account" && name != "user" && name != "role" && name != "warehouse" && name != "connection" {
			assert.NotEmpty(t, f.Group, "field %s has no group", name)
		}
	}
}

func TestConnectedPipelineSignsInWithTheExchangedToken(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	// Connected, Marmot sets token to the OAuth access token it got for the connection before the run.
	raw := pluginsdk.RawConfig{"account": "myorg-test", "url": f.srv.URL, "connection": "conn-123", "token": "oauth-access", "databases": []string{"SHOP"}}
	_, err := (&Source{}).Validate(raw)
	require.NoError(t, err)
	_, err = testSource().Discover(context.Background(), raw)
	require.NoError(t, err)
	for _, req := range f.requests() {
		assert.Equal(t, "Bearer oauth-access", req.Header.Get("Authorization"))
		assert.Equal(t, "OAUTH", req.Header.Get("X-Snowflake-Authorization-Token-Type"))
	}
}

func TestConnectedPipelineWithoutATokenIsRefused(t *testing.T) {
	f := newFake(t)
	raw := pluginsdk.RawConfig{"account": "myorg-test", "url": f.srv.URL, "connection": "conn-123"}
	_, err := (&Source{}).Validate(raw)
	require.NoError(t, err, "a connected config needs no credential of its own")
	_, err = testSource().Discover(context.Background(), raw)
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.requests(), "nothing is sent without a credential")
}

func TestOAuthTokenType(t *testing.T) {
	f := newFake(t)
	_, err := testSource().Discover(context.Background(), f.config(map[string]any{"token_type": "oauth", "databases": []string{"NONE"}}))
	require.NoError(t, err)
	assert.Equal(t, "OAUTH", f.requests()[0].Header.Get("X-Snowflake-Authorization-Token-Type"))
}

func TestKeyPairJWT(t *testing.T) {
	key, pemKey := testKey(t)
	f := newFake(t)
	now := time.Unix(1700000000, 0)
	src := testSource()
	src.now = func() time.Time { return now }
	raw := pluginsdk.RawConfig{"account": "myorg-test.eu-west-1", "user": "marmot_svc", "private_key": strings.ReplaceAll(pemKey, "\n", `\n`), "url": f.srv.URL, "databases": []string{"NONE"}}
	_, err := src.Discover(context.Background(), raw)
	require.NoError(t, err)

	req := f.requests()[0]
	assert.Equal(t, "KEYPAIR_JWT", req.Header.Get("X-Snowflake-Authorization-Token-Type"))
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)

	var header, claims map[string]any
	decodePart(t, parts[0], &header)
	decodePart(t, parts[1], &claims)
	assert.Equal(t, map[string]any{"alg": "RS256", "typ": "JWT"}, header)

	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	sum := sha256.Sum256(pub)
	assert.Equal(t, "MYORG-TEST.MARMOT_SVC.SHA256:"+base64.StdEncoding.EncodeToString(sum[:]), claims["iss"])
	assert.Equal(t, "MYORG-TEST.MARMOT_SVC", claims["sub"])
	assert.Equal(t, float64(now.Unix()), claims["iat"])
	assert.Equal(t, float64(now.Add(59*time.Minute).Unix()), claims["exp"])

	signed := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	require.NoError(t, err)
	assert.NoError(t, rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, signed[:], sig))
}

func decodePart(t *testing.T, part string, into any) {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(part)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, into))
}

func TestMetaIsValid(t *testing.T) {
	m := Meta()
	assert.Equal(t, "snowflake", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateManifest((&Source{}).Tools()))
}

func TestStatementFailureIsReported(t *testing.T) {
	f := newFake(t)
	f.errors["databases"] = http.StatusUnauthorized
	_, err := testSource().Discover(context.Background(), f.config(nil))
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnauthorized, apiErr.Status)
	assert.NotContains(t, err.Error(), "pat-secret")
}
