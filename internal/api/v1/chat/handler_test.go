package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// Tokens of the fake platform read "<workspace>-<secret>". No answer, log line or stored value may hold a secret.
const (
	botToken = "one-bot5ecret4f8a2c"
	newToken = "one-new5ecret9b1d7e"
	appToken = "xapp-app5ecret77c0aa"
)

var secrets = []string{"bot5ecret4f8a2c", "new5ecret9b1d7e", "app5ecret77c0aa"}

// slackLike is a platform that needs an app-level token, as Slack does. Its errors repeat the token, as those about an address that holds one do.
type slackLike struct {
	*chattest.Platform
	verifyErr error
	missing   []string
	notes     []string
	noList    bool
	listErr   error
}

func (p *slackLike) Verify(_ context.Context, creds *chat.Credentials) (*chat.Bot, error) {
	if p.verifyErr != nil {
		return nil, fmt.Errorf("calling /bot%s/me: %w", creds.BotToken, p.verifyErr)
	}
	w, _, _ := strings.Cut(creds.BotToken, "-")
	return &chat.Bot{UserID: "B1", Name: "marmot", WorkspaceID: w, WorkspaceName: "Space " + w, URL: "https://chat.example/add", Missing: slices.Clone(p.missing), Notes: slices.Clone(p.notes)}, nil
}

func (p *slackLike) ListenKey(creds *chat.Credentials) string {
	if creds.AppToken == "" {
		return ""
	}
	return chat.TokenKey(p.Name, creds.AppToken)
}

func (p *slackLike) Channels(ctx context.Context, creds *chat.Credentials) ([]chat.Channel, error) {
	if p.noList {
		return nil, chat.ErrNoChannelList
	}
	if p.listErr != nil {
		return nil, fmt.Errorf("calling /bot%s/channels: %w", creds.BotToken, p.listErr)
	}
	return p.Platform.Channels(ctx, creds)
}

type fixture struct {
	t        *testing.T
	db       *pgxpool.Pool
	users    user.Service
	auth     auth.Service
	enc      *crypto.Encryptor
	platform *slackLike
	conns    *chatops.Connections
	svc      *chatops.Service
	mux      *http.ServeMux
	// admin manages chat, owner owns the team and member is only in it, all with their own sign-in. key is the admin's API key.
	admin, owner, member, key string
	adminUser, ownerUser      *user.User
	team                      string
	logs                      *bytes.Buffer
}

type option func(*fixture, *config.Config)

func withoutKey(f *fixture, _ *config.Config) { f.enc = nil }

func newFixture(t *testing.T, options ...option) *fixture {
	t.Helper()
	ctx := t.Context()
	f := &fixture{t: t, db: pgtest.TempDB(t), logs: &bytes.Buffer{}}
	before := log.Logger
	log.Logger = zerolog.New(f.logs)
	t.Cleanup(func() { log.Logger = before })
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	f.enc, err = crypto.NewEncryptor(key)
	require.NoError(t, err)
	cfg := &config.Config{}
	cfg.Chat.Enabled = true
	for _, o := range options {
		o(f, cfg)
	}
	f.users = user.NewService(user.NewPostgresRepository(f.db))
	f.auth = auth.NewService(auth.NewPostgresRepository(f.db), f.users)
	teams := team.NewService(team.NewPostgresRepository(f.db))
	common.SetAudienceResolver(auth.NewFlatAudience(f.db))
	f.platform = &slackLike{Platform: chattest.NewPlatform()}
	f.platform.Name = "slack"
	f.platform.ChannelList = []chat.Channel{{ID: "C1", Name: "data"}, {ID: "C2", Name: "secret-takeover"}}
	f.conns = chatops.NewConnections(f.db, f.enc, f.platform)
	f.svc = chatops.NewService(chatops.Config{RootURL: cfg.Server.RootURL, Disabled: !cfg.Chat.Enabled, ApproveFromChat: cfg.Chat.ApproveFromChat},
		chatops.Deps{DB: f.db, Conns: f.conns, Platforms: []chat.Platform{f.platform}, Users: f.users, Teams: teams, Settings: settings.NewPostgresStore(f.db)})
	h := NewHandler(Deps{Service: f.svc, Connections: f.conns, Platforms: []Platform{{Provider: "slack", AppManifest: "{}", CreateURL: "https://chat.example/new"}}, Teams: teams, HasKey: f.enc != nil}, f.users, f.auth, cfg)
	f.mux = http.NewServeMux()
	for _, rt := range h.Routes() {
		handler := rt.Handler
		for _, m := range slices.Backward(rt.Middleware) {
			handler = m(handler)
		}
		f.mux.HandleFunc(rt.Method+" "+rt.Path, handler)
	}

	person := func(name, role string) *user.User {
		u, err := f.users.Create(ctx, user.CreateUserInput{Username: name, Name: strings.ToUpper(name), Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		f.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		u, err = f.users.Get(ctx, u.ID)
		require.NoError(t, err)
		return u
	}
	ada, olga, mia := person("ada", "admin"), person("olga", "user"), person("mia", "user")
	f.adminUser, f.ownerUser = ada, olga
	require.NoError(t, f.db.QueryRow(ctx, `INSERT INTO teams (name, description) VALUES ('Data', '') RETURNING id::text`).Scan(&f.team))
	f.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'owner', 'manual'), ($1, $3, 'member', 'manual')`, f.team, olga.ID, mia.ID)
	for u, token := range map[*user.User]*string{ada: &f.admin, olga: &f.owner, mia: &f.member} {
		*token, err = f.auth.GenerateToken(ctx, u, nil)
		require.NoError(t, err)
	}
	k, err := f.users.CreateAPIKey(ctx, ada.ID, "automation", nil)
	require.NoError(t, err)
	f.key = k.Key
	return f
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(f.t.Context(), sql, args...)
	require.NoError(f.t, err)
}

// call makes a request, and whatever it answers checks that no secret is in it.
func (f *fixture) call(as, method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.send(httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body)), as)
}

func (f *fixture) send(r *http.Request, as string) *httptest.ResponseRecorder {
	f.t.Helper()
	if as == f.key {
		r.Header.Set("X-API-Key", as)
	} else {
		r.Header.Set("Authorization", "Bearer "+as)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	for _, s := range secrets {
		assert.NotContains(f.t, w.Body.String(), s, "%s %s", r.Method, r.URL)
		assert.NotContains(f.t, f.logs.String(), s, "%s %s", r.Method, r.URL)
	}
	return w
}

// want is call for an answer with a status, read into out when that is not nil.
func (f *fixture) want(status int, as, method, path, body string, out any) string {
	f.t.Helper()
	w := f.call(as, method, path, body)
	require.Equal(f.t, status, w.Code, "%s %s: %s\n%s", method, path, w.Body, f.logs)
	if out != nil {
		require.NoError(f.t, json.Unmarshal(w.Body.Bytes(), out))
	}
	return w.Body.String()
}

// refused is want for an error with a code.
func (f *fixture) refused(status int, code, as, method, path, body string) string {
	f.t.Helper()
	var e common.CodedError
	f.want(status, as, method, path, body, &e)
	assert.Equal(f.t, code, e.Code, "%s %s", method, path)
	return e.Error
}

// adminToken is a session of the admin with claims of its own.
func (f *fixture) adminToken(claims map[string]any) string {
	f.t.Helper()
	token, err := f.auth.GenerateToken(f.t.Context(), f.adminUser, claims)
	require.NoError(f.t, err)
	return token
}

const both = `"bot_token":"` + botToken + `","app_token":"` + appToken + `"`

func (f *fixture) connect() Connection {
	f.t.Helper()
	var c Connection
	f.want(http.StatusCreated, f.admin, "POST", "/chat/connections", `{"provider":"slack",`+both+`,"link_base":"http://marmot.lan:8080"}`, &c)
	return c
}

func TestABotIsConnectedAndItsTokensNeverComeBack(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	assert.Equal(t, "slack", c.Provider)
	assert.Equal(t, "marmot", c.BotName)
	assert.Equal(t, "Space one", c.WorkspaceName)
	assert.Equal(t, StateConnecting, c.State)
	assert.Equal(t, "http://marmot.lan:8080", c.LinkBase)
	assert.False(t, c.Provided)

	var list Connections
	raw := f.want(http.StatusOK, f.admin, "GET", "/chat/connections", "", &list)
	assert.True(t, list.Enabled)
	assert.False(t, list.NeedsEncryptionKey)
	assert.Equal(t, []Connection{c}, list.Connections)
	assert.NotContains(t, raw, "token")
	assert.NotContains(t, f.want(http.StatusOK, f.admin, "GET", "/chat/connections/"+c.ID, "", nil), "token")

	var stored string
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT row_to_json(c)::text FROM chat_connections c`).Scan(&stored))
	for _, s := range secrets {
		assert.NotContains(t, stored, s)
	}
	assert.Contains(t, f.refused(http.StatusConflict, "already_connected", f.admin, "POST", "/chat/connections", `{"provider":"slack",`+both+`}`), "already connected")

	// Whatever goes wrong at the platform, its words come through without the token they repeat
	f.platform.verifyErr = chat.ErrUnreachable
	assert.Contains(t, f.refused(http.StatusBadGateway, "platform", f.admin, "PUT", "/chat/connections/"+c.ID, `{`+both+`}`), "[token]")
	f.platform.listErr = &chat.APIError{Provider: "Slack", Status: 401, Code: "invalid_auth"}
	assert.Contains(t, f.refused(http.StatusBadGateway, "platform", f.admin, "GET", "/chat/connections/"+c.ID+"/channels", ""), "invalid_auth")

	f.want(http.StatusNoContent, f.admin, "DELETE", "/chat/connections/"+c.ID, "", nil)
	f.refused(http.StatusNotFound, "not_found", f.admin, "GET", "/chat/connections/"+c.ID, "")
}

func TestABotSaysWhetherItHears(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	state := func() Connection {
		var now Connection
		f.want(http.StatusOK, f.admin, "GET", "/chat/connections/"+c.ID, "", &now)
		return now
	}
	f.exec(`INSERT INTO chat_listener (holder, connected, expires_at) VALUES ('replica', ARRAY[$1], NOW() + interval '1 minute')`, c.ID)
	assert.Equal(t, StateListening, state().State)
	f.exec(`UPDATE chat_listener SET expires_at = NOW() - interval '1 second'`)
	assert.Equal(t, StateConnecting, state().State)
	f.exec(`UPDATE chat_connections SET last_error = 'Slack refused the token'`)
	assert.Equal(t, StateFailed, state().State)
	assert.Equal(t, "Slack refused the token", state().LastError)
}

func TestTokensAreCheckedBeforeTheyAreSaved(t *testing.T) {
	f := newFixture(t)
	check := func(body string) Check {
		var c Check
		f.want(http.StatusOK, f.admin, "POST", "/chat/connections/verify", body, &c)
		return c
	}
	tokens := `{"provider":"slack",` + both + `}`
	assert.Equal(t, Check{OK: true, BotName: "marmot", WorkspaceName: "Space one", Problems: []string{}}, check(tokens))

	f.platform.missing, f.platform.notes = []string{"Add the scope chat:write."}, []string{"It is in two workspaces."}
	assert.Equal(t, Check{BotName: "marmot", WorkspaceName: "Space one", Problems: []string{"Add the scope chat:write.", "It is in two workspaces."}}, check(tokens))
	assert.Contains(t, f.refused(http.StatusBadRequest, "not_ready", f.admin, "POST", "/chat/connections", tokens), "chat:write")
	f.platform.missing, f.platform.notes = nil, nil

	f.platform.verifyErr = chat.ErrFatal
	refused := check(tokens)
	assert.False(t, refused.OK)
	require.Len(t, refused.Problems, 1)
	assert.Contains(t, refused.Problems[0], "Slack refused the token")
	f.platform.verifyErr = chat.ErrUnreachable
	f.refused(http.StatusBadGateway, "platform", f.admin, "POST", "/chat/connections/verify", tokens)
	f.platform.verifyErr = nil

	assert.Contains(t, f.refused(http.StatusBadRequest, "invalid", f.admin, "POST", "/chat/connections/verify", `{"provider":"slack","bot_token":"`+botToken+`"}`), "app-level token")
	assert.Contains(t, f.refused(http.StatusBadRequest, "invalid", f.admin, "POST", "/chat/connections/verify", `{"provider":"irc","bot_token":"x"}`), "slack")

	c := f.connect()
	id := `","id":"` + c.ID + `"}`
	assert.True(t, check(`{"provider":"slack","app_token":"`+appToken+`","bot_token":"`+newToken+id).OK)
	other := check(`{"provider":"slack","app_token":"` + appToken + `","bot_token":"two-other` + id)
	assert.False(t, other.OK)
	assert.Contains(t, other.Problems[0], "another workspace")
	var stored int
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM chat_connections`).Scan(&stored))
	assert.Equal(t, 1, stored)
}

func TestAnotherTokenNeedsARecentSignIn(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	path, change := "/chat/connections/"+c.ID, `{"bot_token":"`+newToken+`","app_token":"`+appToken+`"}`
	token := func() string {
		creds, err := f.conns.ChatCredentials(t.Context(), c.ID)
		require.NoError(t, err)
		return creds.BotToken
	}
	f.refused(http.StatusForbidden, "own_sign_in_required", f.key, "PUT", path, change)
	f.refused(http.StatusForbidden, "reauth_required", f.adminToken(map[string]any{"auth_time": time.Now().Add(-24 * time.Hour)}), "PUT", path, change)
	assert.Equal(t, botToken, token())

	// A name is no secret, and what is left out stays
	var now Connection
	f.want(http.StatusOK, f.key, "PUT", path, `{"name":"Team chat"}`, &now)
	assert.Equal(t, "Team chat", now.Name)
	assert.Equal(t, c.LinkBase, now.LinkBase)
	assert.Equal(t, botToken, token())

	f.want(http.StatusOK, f.admin, "PUT", path, change, &now)
	assert.Equal(t, newToken, token())
	assert.Equal(t, "Team chat", now.Name)
	assert.Equal(t, c.LinkBase, now.LinkBase, "a new token leaves the address of links alone")
	assert.Contains(t, f.refused(http.StatusBadRequest, "invalid", f.admin, "PUT", path, `{"bot_token":"two-other","app_token":"`+appToken+`"}`), "another workspace")
}

func TestAChannelAnotherCompanyReadsIsConfirmed(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	f.platform.ChannelList = []chat.Channel{{ID: "C1", Name: "partner", External: true}}
	path := "/teams/" + f.team + "/chat-destinations"
	channel := `{"connection_id":"` + c.ID + `","channel_id":"C1","answers":true`
	assert.Contains(t, f.refused(http.StatusConflict, "external_channel", f.owner, "POST", path, channel+`}`), "People outside your company")
	var d Destination
	f.want(http.StatusCreated, f.owner, "POST", path, channel+`,"external_confirmed":true}`, &d)
	assert.True(t, d.External)
	assert.True(t, d.ExternalConfirmed)
	f.want(http.StatusOK, f.owner, "PUT", path+"/"+d.ID, `{"answers":true}`, &d)
	assert.True(t, d.ExternalConfirmed, "what is left out stays")
	f.want(http.StatusOK, f.owner, "PUT", path+"/"+d.ID, `{"external_confirmed":false}`, &d)
	assert.False(t, d.ExternalConfirmed)
}

func TestOnlyAPersonConfirmsThatAnotherCompanyReads(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	f.platform.ChannelList = []chat.Channel{{ID: "C1", Name: "partner", External: true}}
	app, err := f.auth.GenerateTokenForClient(t.Context(), f.ownerUser, "an-app", "", nil)
	require.NoError(t, err)
	path := "/teams/" + f.team + "/chat-destinations"
	channel := `{"connection_id":"` + c.ID + `","channel_id":"C1","answers":true,"external_confirmed":`
	for name, credential := range map[string]string{"an app": app, "an API key": f.key} {
		w := f.call(credential, http.MethodPost, path, channel+`true}`)
		require.Equal(t, http.StatusForbidden, w.Code, name+" "+w.Body.String())
		assert.Contains(t, w.Body.String(), "own_sign_in_required")
	}
	var d Destination
	f.want(http.StatusCreated, f.owner, "POST", path, channel+`true}`, &d)
	f.want(http.StatusOK, app, "PUT", path+"/"+d.ID, `{"external_confirmed":false}`, &d)
	assert.False(t, d.ExternalConfirmed, "an app may still have Marmot keep quiet")
	assert.Equal(t, http.StatusForbidden, f.call(app, http.MethodPut, path+"/"+d.ID, `{"external_confirmed":true}`).Code)
	f.want(http.StatusOK, f.owner, "PUT", path+"/"+d.ID, `{"external_confirmed":true}`, &d)
}

func TestWhereLinksLeadNeedsARecentSignIn(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	path, change := "/chat/connections/"+c.ID, `{"link_base":"https://other.example"}`
	old := f.adminToken(map[string]any{"auth_time": time.Now().Add(-24 * time.Hour)})
	f.refused(http.StatusForbidden, "own_sign_in_required", f.key, "PUT", path, change)
	f.refused(http.StatusForbidden, "reauth_required", old, "PUT", path, change)

	// What stays as it is asks for nothing
	var now Connection
	f.want(http.StatusOK, old, "PUT", path, `{"name":"Team chat","link_base":"`+c.LinkBase+`"}`, &now)
	assert.Equal(t, c.LinkBase, now.LinkBase)
	f.want(http.StatusOK, f.admin, "PUT", path, change, &now)
	assert.Equal(t, "https://other.example", now.LinkBase)
}

func TestALinkCodeNeedsARecentSignIn(t *testing.T) {
	f := newFixture(t)
	f.connect()
	body := `{"provider":"slack"}`
	f.refused(http.StatusForbidden, "reauth_required", f.adminToken(map[string]any{"auth_time": time.Now().Add(-24 * time.Hour)}), "POST", "/chat/links/code", body)
	var code chatops.LinkCode
	f.want(http.StatusCreated, f.admin, "POST", "/chat/links/code", body, &code)
	assert.NotEmpty(t, code.Code)
}

func TestWithoutAnEncryptionKeyNoTokenIsTaken(t *testing.T) {
	f := newFixture(t, withoutKey)
	var list Connections
	f.want(http.StatusOK, f.admin, "GET", "/chat/connections", "", &list)
	assert.True(t, list.NeedsEncryptionKey)
	f.platform.verifyErr = errors.New("the platform must not be asked")
	said := f.refused(http.StatusBadRequest, "no_encryption_key", f.admin, "POST", "/chat/connections", `{"provider":"slack",`+both+`}`)
	assert.Contains(t, said, "server.encryption_key")
	assert.Contains(t, said, "generate-encryption-key")
}

func TestTheConfigurationWins(t *testing.T) {
	no := false
	f := newFixture(t, withoutKey, func(_ *fixture, c *config.Config) {
		c.Server.RootURL = "https://marmot.example.com/"
		c.Chat.ApproveFromChat = &no
	})
	bots, err := chatops.FromConfig(config.ChatConfig{ChatBotConfig: config.ChatBotConfig{Provider: "slack", Name: "Ops bot", BotToken: botToken, AppToken: appToken}}, f.platform)
	require.NoError(t, err)
	f.conns.UseConfig(bots)

	// Before the platform answered, and after
	for _, reached := range []bool{false, true} {
		if reached {
			require.NoError(t, f.conns.Sync(t.Context()))
		}
		var list Connections
		f.want(http.StatusOK, f.admin, "GET", "/chat/connections", "", &list)
		require.Len(t, list.Connections, 1)
		c := list.Connections[0]
		assert.True(t, c.Provided)
		assert.Equal(t, "Ops bot", c.Name)
		assert.NotEmpty(t, c.BotName)
		assert.Equal(t, "https://marmot.example.com", c.LinkBase)
		assert.Equal(t, StateConnecting, c.State)
		path := "/chat/connections/" + url.PathEscape(c.ID)
		assert.Contains(t, f.refused(http.StatusConflict, "from_config", f.admin, "PUT", path, `{`+both+`}`), "configuration")
		f.refused(http.StatusConflict, "from_config", f.admin, "DELETE", path, "")
		assert.JSONEq(t, `{"links":[]}`, f.want(http.StatusOK, f.admin, "GET", path+"/links", "", nil))
	}

	assert.JSONEq(t, `{"approve_from_chat":false,"approve_from_chat_from_config":true}`, f.want(http.StatusOK, f.admin, "GET", "/chat/settings", "", nil))
	assert.Contains(t, f.refused(http.StatusConflict, "from_config", f.admin, "PUT", "/chat/settings", `{"approve_from_chat":true}`), "chat.approve_from_chat")
}

func TestApprovingFromChatIsOneSwitch(t *testing.T) {
	f := newFixture(t)
	assert.JSONEq(t, `{"approve_from_chat":true}`, f.want(http.StatusOK, f.admin, "GET", "/chat/settings", "", nil))
	f.refused(http.StatusBadRequest, "invalid", f.admin, "PUT", "/chat/settings", `{}`)
	assert.JSONEq(t, `{"approve_from_chat":false}`, f.want(http.StatusOK, f.admin, "PUT", "/chat/settings", `{"approve_from_chat":false}`, nil))
	assert.JSONEq(t, `{"approve_from_chat":false}`, f.want(http.StatusOK, f.admin, "GET", "/chat/settings", "", nil))
}

func TestSwitchedOffNothingIsConnected(t *testing.T) {
	f := newFixture(t, func(_ *fixture, c *config.Config) { c.Chat.Enabled = false })
	assert.JSONEq(t, `{"connections":[],"enabled":false,"needs_encryption_key":false}`, f.want(http.StatusOK, f.admin, "GET", "/chat/connections", "", nil))
	for _, path := range []string{"/chat/connections", "/chat/connections/verify"} {
		assert.Contains(t, f.refused(http.StatusConflict, "chat_disabled", f.admin, "POST", path, `{"provider":"slack",`+both+`}`), "chat.enabled")
	}
}

func TestATeamsOwnerChoosesItsChannels(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	base := "/teams/" + f.team
	var channels Channels
	f.want(http.StatusOK, f.owner, "GET", base+"/chat-channels?connection_id="+c.ID, "", &channels)
	assert.Equal(t, f.platform.ChannelList, channels.Channels)
	f.refused(http.StatusBadRequest, "invalid", f.owner, "GET", base+"/chat-channels", "")
	assert.Contains(t, f.want(http.StatusOK, f.owner, "GET", base+"/chat-workspaces", "", nil), c.ID)

	var d Destination
	f.want(http.StatusCreated, f.admin, "POST", base+"/chat-destinations", `{"connection_id":"`+c.ID+`","channel_id":"C1","answers":true,"events":["task_result","task_run_failed","task_proposal"]}`, &d)
	assert.Equal(t, "Data", d.TeamName)
	assert.Equal(t, "data", d.ChannelName)
	assert.Equal(t, "Space one", d.WorkspaceName)
	assert.Equal(t, f.team, d.TeamID)
	at := base + "/chat-destinations/" + d.ID
	f.want(http.StatusOK, f.owner, "PUT", at, `{"events":[]}`, &d)
	assert.True(t, d.Answers, "what is left out stays")
	assert.Empty(t, d.Events)
	f.refused(http.StatusBadRequest, "invalid", f.owner, "PUT", at, `{"answers":false}`)

	var list Destinations
	f.want(http.StatusOK, f.owner, "GET", base+"/chat-destinations", "", &list)
	assert.Equal(t, []string{d.ID}, []string{list.Destinations[0].ID})
	f.want(http.StatusOK, f.admin, "GET", "/chat/destinations", "", &list)
	require.Len(t, list.Destinations, 1)
	assert.Equal(t, "Data", list.Destinations[0].TeamName)

	// A failure shown on the channel goes once a message gets through
	f.exec(`UPDATE chat_destinations SET last_error = 'not in the channel'`)
	f.want(http.StatusNoContent, f.admin, "POST", "/chat/connections/"+c.ID+"/test", `{"channel_id":"C1"}`, nil)
	var left int
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM chat_destinations WHERE last_error IS NOT NULL`).Scan(&left))
	assert.Zero(t, left)
	f.want(http.StatusNoContent, f.owner, "POST", at+"/test", "", nil)
	f.want(http.StatusNoContent, f.admin, "POST", "/chat/connections/"+c.ID+"/test", `{"channel_id":"C2"}`, nil)
	f.refused(http.StatusBadRequest, "invalid", f.admin, "POST", "/chat/connections/"+c.ID+"/test", `{"channel_id":"U999"}`)
	f.refused(http.StatusConflict, "not_linked", f.admin, "POST", "/chat/connections/"+c.ID+"/test", "")

	f.want(http.StatusNoContent, f.owner, "DELETE", at, "", nil)
	f.refused(http.StatusNotFound, "not_found", f.owner, "GET", at, "")
	f.refused(http.StatusNotFound, "not_found", f.owner, "DELETE", base+"/chat-destinations/nonsense", "")
}

// The bot may be in private channels. Only who manages chat, or the channels of a team, is told their names.
func TestNamesOfPrivateChannelsStayWithWhoChoosesThem(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	f.exec(`INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, channel_name, events, answers) VALUES ($1, 'slack', $2, 'C2', 'secret-takeover', '{}', TRUE)`, f.team, c.ID)
	var other string
	require.NoError(t, f.db.QueryRow(t.Context(), `INSERT INTO teams (name, description) VALUES ('Other', '') RETURNING id::text`).Scan(&other))

	paths := func(team string) []string {
		return []string{"/teams/" + team + "/chat-channels?connection_id=" + c.ID, "/teams/" + team + "/chat-workspaces", "/teams/" + team + "/chat-destinations"}
	}
	for name, who := range map[string]struct {
		token string
		paths []string
	}{
		"a member":                  {f.member, append(paths(f.team)[:2], "/chat/connections/"+c.ID+"/channels", "/chat/destinations", "/chat/connections")},
		"an owner, of another team": {f.owner, append(paths(other), "/chat/connections/"+c.ID+"/channels", "/chat/destinations", "/chat/connections")},
	} {
		for _, path := range who.paths {
			w := f.call(who.token, "GET", path, "")
			assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, w.Code, "%s: %s", name, path)
			assert.NotContains(t, w.Body.String(), "takeover", "%s: %s", name, path)
		}
	}

	// The owner may look, but not where the rest of the team reads the answer
	for audience, status := range map[string]int{"": http.StatusOK, f.team: http.StatusForbidden} {
		token, err := f.auth.GenerateChatToken(t.Context(), f.ownerUser, audience, time.Minute)
		require.NoError(t, err)
		for _, path := range paths(f.team) {
			r := httptest.NewRequest("GET", "/api/v1"+path, nil)
			assert.Equal(t, status, f.send(r.WithContext(origin.WithAssistant(r.Context())), token).Code, "audience %q: %s", audience, path)
		}
	}
}

// Everyone in a team may have an agent report to its channels, so they are told which there are. Choosing them stays with whoever manages the team.
func TestEveryoneInATeamReadsItsChannels(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	const agent = "6f1c1c1e-0000-4000-8000-0000000000aa"
	var id string
	require.NoError(t, f.db.QueryRow(t.Context(), `INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, channel_name, events, task_ids, include_results, last_error)
		VALUES ($1, 'slack', $2, 'C1', 'data', '{task_result}', ARRAY[$3]::uuid[], TRUE, 'the bot was removed') RETURNING id::text`, f.team, c.ID, agent).Scan(&id))
	base := "/teams/" + f.team + "/chat-destinations"
	at := base + "/" + id
	token := func(name, role string) string {
		u, err := f.users.Create(t.Context(), user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		f.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		out, err := f.auth.GenerateToken(t.Context(), u, nil)
		require.NoError(t, err)
		return out
	}
	outsider := token("oscar", "user")
	read := func(as string) Destination {
		t.Helper()
		var one Destination
		var list Destinations
		f.want(http.StatusOK, as, "GET", at, "", &one)
		f.want(http.StatusOK, as, "GET", base, "", &list)
		assert.Equal(t, []Destination{one}, list.Destinations)
		assert.Equal(t, []string{id, "data", "slack", "Data", "Space one"}, []string{one.ID, one.ChannelName, one.Provider, one.TeamName, one.WorkspaceName})
		assert.True(t, one.Enabled)
		return one
	}

	for _, manager := range []string{f.owner, f.admin} {
		d := read(manager)
		require.NotNil(t, d.LastError)
		assert.Equal(t, "the bot was removed", *d.LastError)
	}
	d := read(f.member)
	assert.Nil(t, d.LastError)
	assert.Equal(t, []string{"task_result"}, d.Events)
	assert.Equal(t, []string{agent}, d.TaskIDs)
	assert.True(t, d.IncludeResults)
	for _, who := range []string{f.member, outsider} {
		f.refused(http.StatusForbidden, "not_allowed", who, "POST", base, `{"connection_id":"`+c.ID+`","channel_id":"C2","answers":true}`)
		f.refused(http.StatusForbidden, "not_allowed", who, "PUT", at, `{"enabled":false}`)
		f.refused(http.StatusForbidden, "not_allowed", who, "POST", at+"/test", "")
		f.refused(http.StatusForbidden, "not_allowed", who, "DELETE", at, "")
	}
	for _, path := range []string{base, at} {
		assert.NotContains(t, f.refused(http.StatusForbidden, "not_allowed", outsider, "GET", path, ""), "data")
	}
	f.refused(http.StatusNotFound, "not_found", f.member, "GET", base+"/"+agent, "")

	// A member who may not see agents is not told what the channel hears of them
	f.exec(`DELETE FROM role_permissions WHERE role_id IN (SELECT id FROM roles WHERE name = 'user') AND permission_id IN (SELECT id FROM permissions WHERE resource_type = 'tasks')`)
	d = read(f.member)
	assert.Empty(t, d.Events)
	assert.Empty(t, d.TaskIDs)
	assert.False(t, d.IncludeResults)
}

func TestAPlatformWithNoListShowsWhereTheBotWasSeen(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	f.platform.noList = true
	assert.JSONEq(t, `{"channels":[],"seen_only":true}`, f.want(http.StatusOK, f.admin, "GET", "/chat/connections/"+c.ID+"/channels", "", nil))
}

func TestPeopleLinkTheirOwnAccounts(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	var status chatops.Status
	f.want(http.StatusOK, f.member, "GET", "/chat/status", "", &status)
	assert.Equal(t, []chatops.PlatformStatus{{Provider: "slack", Connected: true}}, status.Platforms)

	var code chatops.LinkCode
	f.want(http.StatusCreated, f.member, "POST", "/chat/links/code", `{"provider":"slack"}`, &code)
	assert.Contains(t, code.Command, code.Code)
	f.refused(http.StatusForbidden, "own_sign_in_required", f.key, "POST", "/chat/links/code", `{"provider":"slack"}`)

	link := func(name string) string {
		var id string
		require.NoError(t, f.db.QueryRow(t.Context(), `INSERT INTO chat_account_links (user_id, provider, workspace_id, external_user_id, external_name)
			SELECT id, 'slack', 'one', 'U-' || username, username FROM users WHERE username = $1 RETURNING id::text`, name).Scan(&id))
		return id
	}
	mia, olga := link("mia"), link("olga")
	var mine Links
	f.want(http.StatusOK, f.member, "GET", "/chat/links", "", &mine)
	require.Len(t, mine.Links, 1)
	assert.Equal(t, mia, mine.Links[0].ID)
	var all LinkedUsers
	f.want(http.StatusOK, f.admin, "GET", "/chat/connections/"+c.ID+"/links", "", &all)
	require.Len(t, all.Links, 2)
	assert.Equal(t, "MIA", all.Links[0].UserName)
	f.refused(http.StatusNotFound, "not_found", f.admin, "GET", "/chat/connections/none/links", "")

	f.refused(http.StatusNotFound, "not_found", f.member, "DELETE", "/chat/links/"+olga, "")
	f.want(http.StatusNoContent, f.member, "DELETE", "/chat/links/"+mia, "", nil)
	f.want(http.StatusNoContent, f.admin, "DELETE", "/chat/links/"+olga, "", nil)
	f.refused(http.StatusNotFound, "not_found", f.admin, "DELETE", "/chat/links/nonsense", "")
}

// An app may be signed in as an admin, and must not leave a bot, a link or a switch behind that outlives it.
func TestAnAppCannotActAsThePersonHere(t *testing.T) {
	f := newFixture(t)
	c := f.connect()
	app, err := f.auth.GenerateTokenForClient(t.Context(), f.adminUser, "an-app", "", nil)
	require.NoError(t, err)
	for _, call := range [][3]string{
		{"POST", "/chat/connections", `{"provider":"slack",` + both + `}`},
		{"POST", "/chat/connections/verify", `{"provider":"slack",` + both + `}`},
		{"PUT", "/chat/connections/" + c.ID, `{"link_base":"https://elsewhere.example"}`},
		{"PUT", "/chat/settings", `{"approve_from_chat":true}`},
		{"POST", "/chat/links/code", `{"provider":"slack"}`},
	} {
		f.want(http.StatusForbidden, app, call[0], call[1], call[2], nil)
	}
	f.want(http.StatusOK, app, "GET", "/chat/connections", "", nil)
}

func TestEveryRouteAsksWhoAndWhetherTheyMay(t *testing.T) {
	f := newFixture(t)
	f.exec(`INSERT INTO roles (name, description) VALUES ('nothing', '')`)
	u, err := f.users.Create(t.Context(), user.CreateUserInput{Username: "nemo", Name: "Nemo", Password: "a-long-password", RoleNames: []string{"nothing"}})
	require.NoError(t, err)
	f.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
	nemo, err := f.auth.GenerateToken(t.Context(), u, nil)
	require.NoError(t, err)
	fill := strings.NewReplacer("/api/v1", "", "{id}", f.team, "{destinationId}", f.team)
	for _, rt := range NewHandler(Deps{}, f.users, f.auth, &config.Config{}).Routes() {
		path := fill.Replace(rt.Path)
		assert.Equal(t, http.StatusUnauthorized, f.call("nobody", rt.Method, path, "{}").Code, "%s %s", rt.Method, path)
		assert.Equal(t, http.StatusForbidden, f.call(nemo, rt.Method, path, "{}").Code, "%s %s", rt.Method, path)
	}
}
