package users

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// setupCall sends one request through the route's middleware, each caller from an address of its own.
func setupCall(t *testing.T, h *Handler, address, body string) *httptest.ResponseRecorder {
	t.Helper()
	route := h.setupRoute()
	handler := route.Handler
	for i := len(route.Middleware) - 1; i >= 0; i-- {
		handler = route.Middleware[i](handler)
	}
	req := httptest.NewRequestWithContext(t.Context(), route.Method, route.Path, strings.NewReader(body))
	req.RemoteAddr = address + ":1234"
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestSetupRoute(t *testing.T) {
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	cfg := &config.Config{}
	h := NewHandler(users, auth.NewService(auth.NewPostgresRepository(db), users), cfg)
	cfg.Auth.SetupLinkCommand = "marmot setup-link"
	const body = `{"code":"guess","new_password":"a password of my own"}`
	assert.Equal(t, http.StatusNotFound, setupCall(t, h, "198.51.100.10", body).Code, "without the setting there is no such route")

	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	h.WithSetup(setup)
	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)

	wrong := setupCall(t, h, "198.51.100.11", body)
	assert.Equal(t, http.StatusGone, wrong.Code)
	assert.Contains(t, wrong.Body.String(), cfg.Auth.SetupLinkCommand)
	assert.Equal(t, http.StatusBadRequest, setupCall(t, h, "198.51.100.11", `{"code":"`+code+`","new_password":"short"}`).Code)

	claimed := setupCall(t, h, "198.51.100.12", `{"code":"`+code+`","new_password":"a password of my own"}`)
	require.Equal(t, http.StatusOK, claimed.Code, claimed.Body.String())
	assert.Equal(t, "no-store", claimed.Header().Get("Cache-Control"))
	var token TokenResponse
	require.NoError(t, json.Unmarshal(claimed.Body.Bytes(), &token))
	assert.NotEmpty(t, token.AccessToken)
	assert.False(t, token.RequiresPasswordChange)

	assert.Equal(t, http.StatusNotFound, setupCall(t, h, "198.51.100.12", `{"code":"`+code+`","new_password":"a password of my own"}`).Code)
}

// Behind Docker every caller has the same address.
func TestWrongCodesDoNotKeepTheRightOneOut(t *testing.T) {
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	h := NewHandler(users, auth.NewService(auth.NewPostgresRepository(db), users), &config.Config{}).WithSetup(setup)
	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)

	const shared = "198.51.100.40"
	for range 12 {
		assert.NotEqual(t, http.StatusOK, setupCall(t, h, shared, `{"code":"another","new_password":"a password of my own"}`).Code)
	}
	claimed := setupCall(t, h, shared, `{"code":"`+code+`","new_password":"a password of my own"}`)
	assert.Equal(t, http.StatusOK, claimed.Code, claimed.Body.String())
}

func TestSetupGivesNoSessionBeforeARequiredSecondFactor(t *testing.T) {
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	encryptor, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	cfg := &config.Config{}
	cfg.Auth.TOTP.Enabled, cfg.Auth.TOTP.Required = true, true
	h := NewHandler(users, auth.NewService(auth.NewPostgresRepository(db), users), cfg).WithMFA(mfa.NewService(db, encryptor, "Marmot")).WithSetup(setup)
	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)

	claimed := setupCall(t, h, "198.51.100.41", `{"code":"`+code+`","new_password":"a password of my own"}`)
	require.Equal(t, http.StatusOK, claimed.Code, claimed.Body.String())
	var answer TokenResponse
	require.NoError(t, json.Unmarshal(claimed.Body.Bytes(), &answer))
	assert.Empty(t, answer.AccessToken)
	assert.True(t, answer.RequiresTOTPEnrollment)
}

func TestTheFirstVisitorNeedsNoLink(t *testing.T) {
	db := pgtest.EmptyDB(t)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	users := user.NewService(user.NewPostgresRepository(db))
	cfg := &config.Config{}
	cfg.Auth.SetupLinkCommand = "the way to run setup-link"
	h := NewHandler(users, auth.NewService(auth.NewPostgresRepository(db), users), cfg).WithSetup(user.NewSetup(db))
	call := func(host, origin string) *httptest.ResponseRecorder {
		t.Helper()
		route := h.setupRoute()
		req := httptest.NewRequestWithContext(t.Context(), route.Method, route.Path, strings.NewReader(`{"new_password":"a password of my own"}`))
		req.Host, req.RemoteAddr = host, "198.51.100.20:1234"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		route.Handler(rec, req)
		return rec
	}

	off := call("127.0.0.1:8080", "http://127.0.0.1:8080")
	assert.Equal(t, http.StatusGone, off.Code, "turned off")
	assert.Contains(t, off.Body.String(), cfg.Auth.SetupLinkCommand)
	cfg.Auth.FirstVisitorSetup = true
	cfg.Auth.AdminPassword = "given beforehand"
	assert.Equal(t, http.StatusGone, call("127.0.0.1:8080", "http://127.0.0.1:8080").Code)
	cfg.Auth.AdminPassword = ""
	assert.Equal(t, http.StatusForbidden, call("127.0.0.1:8080", "https://attacker.example").Code)
	assert.Equal(t, http.StatusForbidden, call("attacker.example", "http://attacker.example").Code)

	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })
	claimed := call("127.0.0.1:8080", "http://127.0.0.1:8080")
	require.Equal(t, http.StatusOK, claimed.Code, claimed.Body.String())
	var token TokenResponse
	require.NoError(t, json.Unmarshal(claimed.Body.Bytes(), &token))
	assert.NotEmpty(t, token.AccessToken)
	assert.Contains(t, logged.String(), `"address":"198.51.100.20"`)
	assert.NotContains(t, logged.String(), "a password of my own")

	second := call("127.0.0.1:8080", "http://127.0.0.1:8080")
	assert.Equal(t, http.StatusNotFound, second.Code)
	assert.Contains(t, second.Body.String(), "already set up")
}

func TestAnAdministratorWhoCameFirstIsNamedAsTheReason(t *testing.T) {
	db := pgtest.EmptyDB(t)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	_, err := db.Exec(t.Context(), `WITH u AS (INSERT INTO users (username, name) VALUES ('mary', 'Mary') RETURNING id)
		INSERT INTO user_roles (user_id, role_id) SELECT u.id, r.id FROM u, roles r WHERE r.name = 'admin'`)
	require.NoError(t, err)
	users := user.NewService(user.NewPostgresRepository(db))
	cfg := &config.Config{}
	cfg.Auth.FirstVisitorSetup, cfg.Auth.SetupLinkCommand = true, "the way to run setup-link"
	h := NewHandler(users, auth.NewService(auth.NewPostgresRepository(db), users), cfg).WithSetup(user.NewSetup(db))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/setup", strings.NewReader(`{"new_password":"a password of my own"}`))
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.setupRoute().Handler(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "Someone else is an administrator now")
	assert.Contains(t, rec.Body.String(), cfg.Auth.SetupLinkCommand)
}
