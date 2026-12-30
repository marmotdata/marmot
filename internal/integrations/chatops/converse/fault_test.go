package converse

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// logged is what was logged.
type logged struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (w *world) free() {
	w.t.Helper()
	assert.Empty(w.t, w.text(`SELECT COALESCE(MAX(lock_token), '') FROM chat_threads`), "the thread is free")
	assert.Equal(w.t, "0", w.text(`SELECT COUNT(*)::text FROM assistant_conversations WHERE busy_until > NOW()`), "the conversation is free")
}

func TestAnAnswerThatPanicsSaysSoAndThePersonAsksAgain(t *testing.T) {
	said, before := &logged{}, log.Logger
	log.Logger = zerolog.New(said)
	t.Cleanup(func() { log.Logger = before })
	w := newWorld(t, func(llm.Turn) *llm.Reply { panic("how many orders did Ada make") }, says("Seven."))
	w.say(w.dm("alice", "how many orders?"))
	require.Len(t, w.platform.Texts(), 1)
	assert.Contains(t, w.last(), tryLater)
	assert.Equal(t, 1, strings.Count(said.String(), `"stack"`))
	assert.NotContains(t, said.String(), "Ada")
	assert.NotContains(t, said.String(), "how many orders")
	w.free()
	assert.Empty(t, w.svc.turns.by)

	w.say(w.dm("alice", "how many orders?"))
	assert.Contains(t, w.last(), "Seven.")
}

// breaks is an assistant that panics in what is set.
type breaks struct {
	Assistant
	send, decide bool
}

func (b breaks) SendPieces(ctx context.Context, c assistant.Caller, id string, said []modelconn.Piece, page *assistant.PageContext, sink assistant.Sink) error {
	if b.send {
		panic("send")
	}
	return b.Assistant.SendPieces(ctx, c, id, said, page, sink)
}

func (b breaks) DecideOn(ctx context.Context, c assistant.Caller, id string, d assistant.Decision, sink assistant.Sink) error {
	if b.decide {
		panic("decide")
	}
	return b.Assistant.DecideOn(ctx, c, id, d, sink)
}

// strangers are bots that panic at who someone is.
type strangers struct{ Bots }

func (strangers) LinkedUser(context.Context, chat.Actor) (*user.User, auth.Principal, error) {
	panic("who")
}

func TestWhatPanicsBeforeAnAnswerBeginsIsSaid(t *testing.T) {
	w := newWorld(t, says("Seven."))
	bots := w.svc.deps.Bots
	w.svc.deps.Bots = strangers{bots}
	w.say(w.dm("alice", "hello"))
	assert.Contains(t, w.last(), tryLater)
	w.svc.deps.Bots = bots
	w.svc.deps.Assistant = breaks{Assistant: w.chat, send: true}
	w.say(w.dm("alice", "hello"))
	assert.Contains(t, w.last(), tryLater)
	w.free()
	w.svc.deps.Assistant = w.chat
	w.say(w.dm("alice", "hello"))
	assert.Contains(t, w.last(), "Seven.")
}

func TestADecisionThatPanicsLeavesTheChangeToDecide(t *testing.T) {
	w := asking(t, describes("Every order."), says("I described orders."))
	w.say(w.dm("alice", "Describe orders"))
	w.svc.deps.Assistant = breaks{Assistant: w.chat, decide: true}
	w.pressed("alice", "Approve")
	assert.Contains(t, w.sent(), tryLater)
	w.free()
	assert.Empty(t, w.api.writes())
	w.svc.deps.Assistant = w.chat
	w.pressed("alice", "Approve")
	assert.Len(t, w.api.writes(), 1)
}

// The API is served inside Marmot, so its panic is on the goroutine that asked.
func TestAChangeWhoseWritePanicsFreesTheConversation(t *testing.T) {
	w := asking(t, describes("Every order."), says("Seven."))
	w.mux.HandleFunc("PUT /api/v1/assets/a1", func(http.ResponseWriter, *http.Request) { panic("write") })
	w.say(w.dm("alice", "Describe orders"))
	w.pressed("alice", "Approve")
	assert.Contains(t, w.sent(), tryLater)
	w.free()
	w.say(w.dm("alice", "how many orders?"))
	assert.Contains(t, w.last(), "Seven.")
}

func TestWhatPanicsAgainAndAgainGoesOn(t *testing.T) {
	w := newWorld(t)
	calls := make(chan struct{}, 3)
	ctx, cancel := context.WithCancel(w.ctx)
	w.svc.every(ctx, 1, func(context.Context) {
		select {
		case calls <- struct{}{}:
		default:
		}
		panic("again")
	})
	for range 3 {
		<-calls
	}
	cancel()
	w.settle()
}
