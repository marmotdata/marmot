package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestTheConfigurationSaysWhetherTheSetupPageIsOpen(t *testing.T) {
	db := pgtest.EmptyDB(t)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	cfg := &config.Config{}
	cfg.Auth.FirstVisitorSetup = true
	setup := user.NewSetup(db)
	h := NewHandler(cfg, true).WithSetup(setup, true)
	page := func(host string) UIConfigResponse {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/ui/config", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.getUIConfig(rec, req)
		var answer UIConfigResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answer))
		return answer
	}

	assert.Equal(t, "open", page("127.0.0.1:8080").SetupPage, "also with single sign-on")
	assert.Equal(t, "address", page("marmot.example.com").SetupPage)
	cfg.Server.RootURL = "https://marmot.example.com"
	assert.Equal(t, "open", page("marmot.example.com").SetupPage)
	cfg.Auth.AdminPasswordFile = "/run/password"
	assert.Empty(t, page("127.0.0.1:8080").SetupPage)
	cfg.Auth.AdminPasswordFile = ""
	cfg.Auth.FirstVisitorSetup = false
	assert.Empty(t, page("127.0.0.1:8080").SetupPage)
	cfg.Auth.FirstVisitorSetup = true

	_, err := db.Exec(t.Context(), `UPDATE system_secrets SET created_at = NOW() - INTERVAL '31 minutes' WHERE key = 'setup_open'`)
	require.NoError(t, err)
	late := page("127.0.0.1:8080")
	assert.Equal(t, "expired", late.SetupPage)
	assert.True(t, late.AdminMissing)
}

func TestTheConfigurationNamesOnlyTheHostedClientsThatMaySignIn(t *testing.T) {
	for _, c := range []struct{ allowed, told []string }{
		{nil, []string{}},
		{[]string{"claude.ai"}, []string{"claude.ai"}},
		{[]string{"chat.corp.example.com", "www.cursor.com:443"}, []string{"www.cursor.com"}},
		{[]string{"claude.ai:8443", "cursor.com", "claude.ai.example.com"}, []string{}},
	} {
		cfg := &config.Config{}
		cfg.Auth.DCR.AllowedRedirectHosts = c.allowed
		rec := httptest.NewRecorder()
		NewHandler(cfg, true).getUIConfig(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/ui/config", nil))
		var answer UIConfigResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answer))
		assert.Equal(t, c.told, answer.SignInHosts, "allowed: %v", c.allowed)
	}
}
