package chatops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// platform is a chat platform whose tokens read "<workspace>-<anything>". It counts who listens with each token, so that a test sees two at once.
type platform struct {
	*chattest.Platform
	// needsApp makes it want an app-level token as well.
	needsApp bool

	mu         sync.Mutex
	verifyErr  error
	missing    []string
	noList     bool
	asked      int
	handlers   map[string]chat.Handler
	listening  map[string]int
	most       int
	started    []string
	listenErrs map[string]error
	// external are the channels another company reads, and externalErr why the platform does not say.
	external    map[string]bool
	externalErr error
}

func newPlatform(name string) *platform {
	p := &platform{Platform: chattest.NewPlatform(), handlers: map[string]chat.Handler{}, listening: map[string]int{}, listenErrs: map[string]error{}, external: map[string]bool{}}
	p.Name = name
	p.ChannelList = []chat.Channel{{ID: "C1", Name: "data"}, {ID: "C2", Name: "finance"}}
	return p
}

func workspaceOf(token string) string { w, _, _ := strings.Cut(token, "-"); return w }

func (p *platform) Verify(_ context.Context, creds *chat.Credentials) (*chat.Bot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	if p.verifyErr != nil {
		return nil, p.verifyErr
	}
	w := workspaceOf(creds.BotToken)
	return &chat.Bot{UserID: "bot", Username: "marmot_bot", Name: "Marmot", WorkspaceID: w, WorkspaceName: "Space " + w, URL: "https://t.me/marmot_bot", Missing: p.missing}, nil
}

func (p *platform) ListenKey(creds *chat.Credentials) string {
	if p.needsApp {
		if creds.AppToken == "" {
			return ""
		}
		return chat.TokenKey(p.Name, creds.AppToken)
	}
	return p.Platform.ListenKey(creds)
}

func (p *platform) Channels(ctx context.Context, creds *chat.Credentials) ([]chat.Channel, error) {
	if p.noList {
		return nil, chat.ErrNoChannelList
	}
	list, err := p.Platform.Channels(ctx, creds)
	list = slices.Clone(list)
	for i := range list {
		list[i].External = p.external[list[i].ID]
	}
	return list, err
}

func (p *platform) External(_ context.Context, _ *chat.Credentials, channelID string) (bool, error) {
	return p.external[channelID], p.externalErr
}

func (p *platform) Listen(ctx context.Context, creds *chat.Credentials, _ chat.Cursor, h chat.Handler) error {
	key := p.ListenKey(creds)
	p.mu.Lock()
	p.started = append(p.started, creds.BotToken)
	if err := p.listenErrs[creds.BotToken]; err != nil {
		p.mu.Unlock()
		return err
	}
	w := workspaceOf(creds.BotToken)
	p.listening[w]++
	p.most = max(p.most, p.listening[w])
	p.handlers[key] = h
	p.mu.Unlock()
	h.Connected(true)
	<-ctx.Done()
	// Closing takes a moment, as it does over a network
	time.Sleep(20 * time.Millisecond)
	h.Connected(false)
	p.mu.Lock()
	p.listening[w]--
	p.mu.Unlock()
	return nil
}

func (p *platform) set(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

// heard returns the tokens listened with so far, and how many listeners one workspace ever had at once.
func (p *platform) heard() ([]string, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.started...), p.most
}

func (p *platform) busy() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, v := range p.listening {
		n += v
	}
	return n
}

// talk is a Conversation that remembers what it was told.
type talk struct {
	mu       sync.Mutex
	fail     error
	messages []chat.Inbound
	commands []chat.Command
	presses  []chat.Press
	took     int
	// full has it allow nothing, and heldBack counts the messages that met it.
	full     bool
	heldBack int
	// lost are the mentions in a workspace nobody connected.
	lost []chat.Inbound
}

func (c *talk) NotConnected(_ string, in chat.Inbound) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lost = append(c.lost, in)
}

func (c *talk) Allow(string, chat.Actor, string) bool { return !c.full }

func (c *talk) TooFast(string, chat.Inbound) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.heldBack++
}

func (c *talk) Message(_ context.Context, _ string, in chat.Inbound) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail != nil {
		return c.fail
	}
	c.messages = append(c.messages, in)
	return nil
}

func (c *talk) Command(_ context.Context, _ string, cmd chat.Command) chat.Outgoing {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commands = append(c.commands, cmd)
	return chat.Outgoing{Text: "ok"}
}

func (c *talk) Press(_ context.Context, _ string, p chat.Press) chat.PressResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.presses = append(c.presses, p)
	return chat.PressResult{Reply: "ok"}
}

func (c *talk) TookOver(context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.took++
}

// world is an instance's chat on a database of its own.
type world struct {
	// noCard has the cards of changes be unreadable.
	noCard    bool
	t         *testing.T
	ctx       context.Context
	db        *pgxpool.Pool
	encryptor *crypto.Encryptor
	users     user.Service
	teams     *team.Service
	platforms []chat.Platform
	fake      *platform
	conns     *Connections
	svc       *Service
	alice     *user.User
	bob       *user.User
	admin     *user.User
	team      string
	now       time.Time
	agents    Agents
	changes   Changes
	audience  auth.AudienceResolver

	mu       sync.Mutex
	notified []string
}

func newWorld(t *testing.T, more ...chat.Platform) *world {
	t.Helper()
	w := &world{t: t, ctx: context.Background(), db: pgtest.TempDB(t), fake: newPlatform("telegram"), now: time.Now()}
	w.platforms = append([]chat.Platform{w.fake}, more...)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	w.encryptor, err = crypto.NewEncryptor(key)
	require.NoError(t, err)
	w.users = user.NewService(user.NewPostgresRepository(w.db))
	w.teams = team.NewService(team.NewPostgresRepository(w.db))
	w.alice, w.bob, w.admin = w.person("alice", "user"), w.person("bob", "user"), w.person("ada", "admin")
	w.exec(`INSERT INTO teams (name) VALUES ('Data')`)
	require.NoError(t, w.db.QueryRow(w.ctx, `SELECT id::text FROM teams WHERE name = 'Data'`).Scan(&w.team))
	w.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'owner', 'manual'), ($1, $3, 'member', 'manual')`, w.team, w.alice.ID, w.bob.ID)
	w.conns = NewConnections(w.db, w.encryptor, w.platforms...)
	w.svc = w.service(w.conns, nil)
	return w
}

func (w *world) service(conns *Connections, approve *bool) *Service {
	s := NewService(Config{RootURL: "https://marmot.example", ApproveFromChat: approve, CodeKey: []byte("a key of this server")}, Deps{
		DB: w.db, Conns: conns, Platforms: w.platforms, Users: w.users, Teams: w.teams, Settings: settings.NewPostgresStore(w.db),
		Agents: w.agents, Changes: w.changes, Audience: w.audience, Notify: w.notify,
	})
	s.now = func() time.Time { return w.now }
	return s
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	_, err := w.db.Exec(w.ctx, sql, args...)
	require.NoError(w.t, err)
}

func (w *world) count(sql string, args ...any) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.db.QueryRow(w.ctx, `SELECT COUNT(*) FROM `+sql, args...).Scan(&n))
	return n
}

func (w *world) person(name, role string) *user.User {
	w.t.Helper()
	var id string
	require.NoError(w.t, w.db.QueryRow(w.ctx, `INSERT INTO users (username, name, active) VALUES ($1, $1, TRUE) RETURNING id::text`, name).Scan(&id))
	w.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = $2`, id, role)
	u, err := w.users.Get(w.ctx, id)
	require.NoError(w.t, err)
	return u
}

func (w *world) as(u *user.User) auth.Principal { return auth.NewUserPrincipal(u) }

func (w *world) editor() Editor { return Editor{UserID: w.admin.ID, Name: w.admin.Username} }

func (w *world) connect(token string) *Connection {
	w.t.Helper()
	c, err := w.conns.Create(w.ctx, w.editor(), ConnectionInput{Provider: "telegram", BotToken: &token})
	require.NoError(w.t, err)
	return c
}

// handler is what a listener of the connection hands its events to.
func (w *world) handler(c *Connection) *handler {
	return &handler{svc: w.svc, provider: c.Provider, connections: []string{c.ID}, onConnected: func(bool) {}}
}

func actor(id string) chat.Actor {
	return chat.Actor{Provider: "telegram", WorkspaceID: "one", UserID: id, Name: "Name of " + id}
}

var events int

// say sends a command and presses the button of the question it may be answered with. It returns the last answer.
func (w *world) say(h *handler, who, name, arg string) string {
	out := w.ask(h, who, name, arg)
	if len(out.Buttons) == 0 {
		return out.Text
	}
	return w.press(h, who, out.Buttons[0].ID)
}

func (w *world) ask(h *handler, who, name, arg string) chat.Outgoing {
	events++
	return h.Command(w.ctx, chat.Command{EventID: fmt.Sprint("event ", events), Actor: actor(who), Direct: true, Name: name, Arg: arg})
}

func (w *world) press(h *handler, who, button string) string {
	events++
	res := h.Press(w.ctx, chat.Press{EventID: fmt.Sprint("event ", events), Actor: actor(who), Direct: true, ButtonID: button})
	if res.Update != nil {
		return res.Update.Text
	}
	return res.Reply
}

func (w *world) code(u *user.User) string {
	w.t.Helper()
	c, err := w.svc.CreateLinkCode(w.ctx, u.ID, "telegram")
	require.NoError(w.t, err)
	return c.Code
}

func (w *world) linkedTo(who string) string {
	w.t.Helper()
	u, _, err := w.svc.LinkedUser(w.ctx, actor(who))
	if errors.Is(err, ErrNotLinked) {
		return ""
	}
	require.NoError(w.t, err)
	return u.Username
}

func ptr[T any](v T) *T { return &v }

func (w *world) notify(_ context.Context, userID, title, message string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.notified = append(w.notified, userID+": "+title+": "+message)
	return nil
}
