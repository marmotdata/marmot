package converse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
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

const root = "https://marmot.example"

// world is chat on a database of its own, with the real assistant behind it and a script in place of a model. Events go in as a platform hands them over.
type world struct {
	t        *testing.T
	ctx      context.Context
	db       *pgxpool.Pool
	users    user.Service
	platform *chattest.Platform
	model    *llmtest.Scripted
	api      *api
	mux      *http.ServeMux
	// refuses is the account the fake Slack does not deliver to.
	refuses string
	chat    *assistant.Service
	bots    *chatops.Service
	conns   *chatops.Connections
	svc     *Service
	conn    string
	team    string
	people  map[string]*user.User
	events  int
}

// api stands for Marmot's API: it answers reads from get, records every request with who made it, and lets nothing without a chat token through.
type api struct {
	auth  auth.Service
	users user.Service

	mu   sync.Mutex
	get  map[string]string
	seen []request
	// wrote is the answer to a write.
	wrote string
}

type request struct {
	method, path, body string
	principal          auth.Principal
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	common.WithAuth(a.users, a.auth, &config.Config{})(func(w http.ResponseWriter, r *http.Request) {
		p, _ := common.PrincipalFromContext(r.Context())
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.seen = append(a.seen, request{r.Method, r.URL.Path, string(body), p})
		w.Header().Set("Content-Type", "application/json")
		answer, ok := a.get[r.URL.Path]
		if r.Method == http.MethodGet && !ok {
			w.WriteHeader(http.StatusNotFound)
			answer = `{"error":"not found"}`
		}
		if r.Method != http.MethodGet && !ok {
			answer = a.wrote
		}
		if answer == "" {
			answer = `{}`
		}
		_, _ = w.Write([]byte(answer))
	})(w, r)
}

func (a *api) writes() []request {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []request
	for _, r := range a.seen {
		if r.method != http.MethodGet && r.path != "/api/v1/mcp" {
			out = append(out, r)
		}
	}
	return out
}

func newWorld(t *testing.T, replies ...any) *world {
	t.Helper()
	platform := chattest.NewPlatform()
	platform.Name = "discord"
	platform.Limit.EditInterval, platform.Limit.GroupEditInterval = time.Millisecond, time.Millisecond
	w := &world{t: t, ctx: context.Background(), db: pgtest.TempDB(t), platform: platform, model: &llmtest.Scripted{Replies: replies}, people: map[string]*user.User{}}
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	encryptor, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	w.users = user.NewService(user.NewPostgresRepository(w.db))
	authService := auth.NewService(auth.NewPostgresRepository(w.db), w.users)
	audience := auth.NewFlatAudience(w.db)
	common.SetAudienceResolver(audience)
	common.SetChatWrites([]common.Route{{Method: http.MethodPut, Path: "/api/v1/assets/{id}"}})
	store := settings.NewPostgresStore(w.db)

	w.conns = chatops.NewConnections(w.db, encryptor, platform)
	w.bots = chatops.NewService(chatops.Config{RootURL: root}, chatops.Deps{
		DB: w.db, Conns: w.conns, Platforms: []chat.Platform{platform}, Users: w.users, Teams: team.NewService(team.NewPostgresRepository(w.db)), Settings: store,
	})
	models := modelconn.NewService(w.db, store, nil)
	require.NoError(t, models.AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "scripted", Name: "Scripted", Model: "scripted", ContextTokens: 200_000, ReadOnly: true, Location: modelconn.LocationLocal},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return w.model, nil },
	}))
	w.api = &api{auth: authService, users: w.users, get: map[string]string{}}
	mux := http.NewServeMux()
	w.mux = mux
	mux.Handle("/", w.api)
	mux.Handle("PUT /api/v1/assets/{id}", w.api)
	w.chat = assistant.New(w.db, models, assistant.Config{BaseURL: root})
	w.chat.SetAPI(mux)
	w.chat.SetChatApprovals(func(ctx context.Context) (bool, error) {
		set, err := w.bots.Settings(ctx)
		return set.ApproveFromChat, err
	})
	w.svc = New(Deps{
		DB: w.db, Bots: w.bots, Assistant: w.chat, Tokens: authService, Audience: audience, Users: w.users,
		Authenticate: func(ctx context.Context, token string) (auth.Principal, auth.Credential, int) {
			return common.AuthenticateChatToken(ctx, w.users, authService, &config.Config{}, token)
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		w.svc.Close(ctx)
	})

	token := "token"
	c, err := w.conns.Create(w.ctx, chatops.Editor{Name: "test"}, chatops.ConnectionInput{Provider: "discord", BotToken: &token})
	require.NoError(t, err)
	w.conn = c.ID
	require.NoError(t, w.db.QueryRow(w.ctx, `INSERT INTO teams (name) VALUES ('Data') RETURNING id::text`).Scan(&w.team))
	w.person("alice", "user")
	w.person("bob", "user")
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	_, err := w.db.Exec(w.ctx, sql, args...)
	require.NoError(w.t, err)
}

func (w *world) text(sql string, args ...any) string {
	w.t.Helper()
	var s string
	require.NoError(w.t, w.db.QueryRow(w.ctx, sql, args...).Scan(&s))
	return s
}

// person adds a user, linked to a chat account of the same name.
func (w *world) person(name, role string) *user.User {
	w.t.Helper()
	u, err := w.users.Create(w.ctx, user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
	require.NoError(w.t, err)
	w.exec(`UPDATE users SET must_change_password = FALSE WHERE id = $1`, u.ID)
	w.exec(`INSERT INTO chat_account_links (user_id, provider, workspace_id, external_user_id) VALUES ($1, 'discord', 'workspace', $2)`, u.ID, name)
	w.people[name] = u
	return u
}

// answersIn has Marmot answer in a channel for the team Data, which gets these members.
func (w *world) answersIn(channel string, members ...string) {
	w.t.Helper()
	w.exec(`INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, events, answers) VALUES ($1, 'discord', $2, $3, '{}', TRUE)`, w.team, w.conn, channel)
	for _, m := range members {
		w.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, w.team, w.people[m].ID)
	}
}

func account(name string) chat.Actor {
	return chat.Actor{Provider: "discord", WorkspaceID: "workspace", UserID: name, Name: name}
}

// dm is a direct message, and mention one in a channel's thread.
func (w *world) dm(who, text string) chat.Inbound {
	w.events++
	id := fmt.Sprint("in-", w.events)
	return chat.Inbound{EventID: id, MessageID: id, Actor: account(who), Direct: true, Target: chat.Target{ChannelID: "dm-" + who}, Text: text}
}

func (w *world) mention(who, channel, thread, text string) chat.Inbound {
	in := w.dm(who, text)
	in.Direct, in.Target, in.ThreadKey = false, chat.Target{ChannelID: channel, ThreadID: thread}, thread
	return in
}

// say hands a message over and waits for what comes of it.
func (w *world) say(in chat.Inbound) {
	w.t.Helper()
	channel := in.Target.ChannelID
	if in.Direct {
		channel = ""
	}
	if w.svc.Allow(w.conn, in.Actor, channel) {
		require.NoError(w.t, w.svc.Message(w.ctx, w.conn, in))
	} else {
		w.svc.TooFast(w.conn, in)
	}
	w.settle()
}

func (w *world) settle() { w.svc.wg.Wait() }

func (w *world) last() string {
	w.t.Helper()
	texts := w.platform.Texts()
	require.NotEmpty(w.t, texts)
	return texts[len(texts)-1]
}

func (w *world) conversations() int {
	var n int
	require.NoError(w.t, w.db.QueryRow(w.ctx, `SELECT COUNT(*) FROM assistant_conversations`).Scan(&n))
	return n
}

// heard is everything the model was sent.
func (w *world) heard() string {
	b, err := json.Marshal(w.model.Turns)
	require.NoError(w.t, err)
	return string(b)
}

func says(text string) *llm.Reply { return &llm.Reply{Text: text, Stop: llm.StopEnd} }

// pressed presses the button a message has under label, on what the platform shows now.
func (w *world) pressed(who, label string) chat.PressResult {
	w.t.Helper()
	id, on := w.button(label)
	require.NotEmpty(w.t, id, "no message shows the button %s", label)
	return w.press(who, id, on)
}

func (w *world) press(who, id string, on chat.Ref) chat.PressResult {
	w.events++
	res := w.svc.Press(w.ctx, w.conn, chat.Press{EventID: fmt.Sprint("press-", w.events), Actor: account(who), ButtonID: id, On: on, Direct: strings.HasPrefix(on.ChannelID, "dm-")})
	w.settle()
	return res
}

// button finds the last message that shows a button now.
func (w *world) button(label string) (string, chat.Ref) {
	latest := map[chat.Ref]chat.Outgoing{}
	var order []chat.Ref
	for _, c := range w.platform.Calls() {
		if c.Err != nil {
			continue
		}
		if c.Op == "send" {
			order = append(order, c.Ref)
		}
		latest[c.Ref] = c.Out
		if c.Op == "delete" {
			delete(latest, c.Ref)
		}
	}
	for i := len(order) - 1; i >= 0; i-- {
		for _, b := range latest[order[i]].Buttons {
			if b.Label == label && b.ID != "" {
				return b.ID, order[i]
			}
		}
	}
	return "", chat.Ref{}
}

// card is the last card on screen of a kind.
func (w *world) card(kind string) *chat.Card {
	w.t.Helper()
	screen := w.platform.Screen()
	for i := len(screen) - 1; i >= 0; i-- {
		if c := screen[i].Card; c != nil && c.Kind == kind {
			return c
		}
	}
	w.t.Fatalf("no card of kind %s in %v", kind, w.platform.Texts())
	return nil
}

// everything a platform was sent, whatever became of it.
func (w *world) sent() string {
	var b strings.Builder
	for _, c := range w.platform.Calls() {
		fmt.Fprintf(&b, "%+v %+v\n", c.Out, c.Out.Card)
	}
	return b.String()
}
