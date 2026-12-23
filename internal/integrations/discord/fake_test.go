package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

const (
	fakeToken = "MTk4.fake-bot_token"
	botID     = "500"
	botRole   = "501"
	server    = "900"
)

// world is a fake Discord with a client that listens to it.
type world struct {
	t    *testing.T
	api  *chattest.API
	dial *chattest.Dialer
	h    *chattest.Handler
	cur  *chattest.Cursor
	c    *Client
	done chan error
	stop context.CancelFunc

	mu     sync.Mutex
	waited []time.Duration
	seq    int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, api: chattest.NewAPI(t), dial: chattest.NewDialer(), h: chattest.NewHandler(), cur: chattest.NewCursor(0), done: make(chan error, 1)}
	w.c = New()
	w.c.API, w.c.Dial = w.api.URL, w.dial.Dial
	w.c.sleep = func(ctx context.Context, d time.Duration) error {
		w.mu.Lock()
		w.waited = append(w.waited, d)
		w.mu.Unlock()
		return ctx.Err()
	}
	w.api.Handle("/gateway/bot", func(chattest.Request) chattest.Reply { return sessions(900) })
	w.api.Handle("/commands", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: []any{}} })
	w.api.Handle("/callback", func(chattest.Request) chattest.Reply { return chattest.Reply{Status: http.StatusNoContent, Body: ""} })
	w.api.Handle("/messages/@original", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{}} })
	w.api.Handle("/webhooks/600/tok", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{}} })
	w.api.Handle("/messages", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{"id": "7001"}} })
	w.api.Handle("/users/@me/channels", func(chattest.Request) chattest.Reply { return chattest.Reply{Body: map[string]any{"id": "333"}} })
	return w
}

func sessions(remaining int) chattest.Reply {
	return chattest.Reply{Body: map[string]any{"url": "wss://gateway.test", "session_start_limit": map[string]any{"total": 1000, "remaining": remaining, "reset_after": 3600000, "max_concurrency": 1}}}
}

func refused(status, code int, text string) chattest.Reply {
	return chattest.Reply{Status: status, Body: map[string]any{"code": code, "message": text}}
}

func (w *world) listen() {
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	go func() { w.done <- w.c.Listen(ctx, creds(), w.cur, w.h) }()
	w.t.Cleanup(cancel)
}

// ended waits for Listen to return.
func (w *world) ended() error {
	w.t.Helper()
	select {
	case err := <-w.done:
		return err
	case <-time.After(5 * time.Second):
		w.t.Fatal("Listen is still going")
		return nil
	}
}

// accept takes the next connection, says hello and returns what the client signed in with.
func (w *world) accept() (*chattest.Conn, map[string]any) {
	w.t.Helper()
	conn, err := w.dial.Accept()
	require.NoError(w.t, err)
	conn.Send(`{"op":10,"d":{"heartbeat_interval":600000}}`)
	b, err := conn.Next()
	require.NoError(w.t, err)
	var m map[string]any
	require.NoError(w.t, json.Unmarshal(b, &m))
	return conn, m
}

// ready brings a listening bot up in one server with a channel, a thread and the bot's role.
func (w *world) ready() *chattest.Conn {
	w.t.Helper()
	w.listen()
	conn, _ := w.accept()
	w.event(conn, "READY", `{"session_id":"sess1","resume_gateway_url":"wss://resume.test","user":{"id":"500","username":"marmot","bot":true},"application":{"id":"600"}}`)
	w.event(conn, "GUILD_CREATE", `{"id":"900","name":"Acme","channels":[{"id":"111","name":"ops","type":0},{"id":"222","name":"Voice","type":2}],
		"threads":[{"id":"444","type":11,"parent_id":"111"}],"roles":[{"id":"900"},{"id":"501","tags":{"bot_id":"500"}}]}`)
	require.NoError(w.t, w.h.WaitConnected(true))
	return conn
}

func (w *world) event(conn *chattest.Conn, name, data string) {
	w.seq++
	conn.Send(fmt.Sprintf(`{"op":0,"t":%q,"s":%d,"d":%s}`, name, w.seq, data))
}

func (w *world) messages(n int) []chat.Inbound {
	w.t.Helper()
	require.NoError(w.t, chattest.Eventually(func() bool { return len(w.h.Messages()) >= n }))
	return w.h.Messages()
}

func creds() *chat.Credentials {
	return &chat.Credentials{Workspace: chat.Workspace{ConnectionID: "conn_1", Provider: chat.ProviderDiscord, WorkspaceID: server, OK: true}, BotToken: fakeToken}
}

// captureLog returns what is logged from now on.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))
	t.Cleanup(func() { log.Logger = old })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func body(t *testing.T, r chattest.Request) messageBody {
	t.Helper()
	var b messageBody
	r.JSON(t, &b)
	return b
}

func TestATokenThatCannotBeOneIsRefusedWithoutBeingRepeated(t *testing.T) {
	w := newWorld(t)
	bad := creds()
	bad.BotToken = "two words\n"
	_, err := w.c.Verify(context.Background(), bad)
	require.ErrorIs(t, err, chat.ErrFatal)
	assert.NotContains(t, err.Error(), "two words")
	require.ErrorIs(t, w.c.Listen(context.Background(), bad, nil, w.h), chat.ErrFatal)
	assert.Empty(t, w.api.Requests(""))
}

func TestListenKeyHidesTheToken(t *testing.T) {
	assert.Empty(t, New().ListenKey(&chat.Credentials{}))
	key := New().ListenKey(creds())
	assert.NotEmpty(t, key)
	assert.NotContains(t, key, fakeToken)
}
