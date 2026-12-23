package chatops

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/pkg/config"
)

// hanging is a platform that takes a request and never answers.
type hanging struct{ *platform }

func (hanging) Verify(ctx context.Context, _ *chat.Credentials) (*chat.Bot, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// takesOver starts a replica on conns and returns what using the bot id said as it took over.
func (w *world) takesOver(conns ConnectionSource, bots *Connections, id string, syncWait time.Duration) error {
	w.t.Helper()
	s := w.replica(bots)
	s.conns, s.listener.syncWait = conns, syncWait
	took := make(chan error, 1)
	s.SetConversation(ready{&talk{}, func() error { _, _, err := s.Credentials(w.ctx, id); return err }, took})
	s.Start(w.ctx)
	w.t.Cleanup(s.Stop)
	select {
	case err := <-took:
		return err
	case <-time.After(10 * time.Second):
		require.Fail(w.t, "it never took over")
		return nil
	}
}

// A bot this database knows needs no answer from its platform, so a new one beside it whose platform hangs does not cost it its half written answers, wherever the two stand in the configuration.
func TestAKnownBotIsUsableAtTakeoverBesideOneThatHangs(t *testing.T) {
	known, added := config.ChatBotConfig{Provider: "telegram", BotToken: "one-a"}, config.ChatBotConfig{Provider: "discord", BotToken: "two-a"}
	for name, bots := range map[string][]config.ChatBotConfig{"the known one first": {known, added}, "the one that hangs first": {added, known}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, hanging{newPlatform("discord")})
			before := w.configured(known)
			require.NoError(t, before.Sync(w.ctx))
			conns := w.configured(bots...)
			require.NoError(t, w.takesOver(conns, conns, before.mustOne(t, w), 500*time.Millisecond))
		})
	}
}

// failsOnce is a source whose first use of the database, whichever it is, and whose first Sync meet one that does not answer.
type failsOnce struct {
	*Connections
	failed, unread *atomic.Bool
}

func (c failsOnce) Recognise(ctx context.Context) error {
	if !c.unread.Swap(true) {
		return errors.New("no connection to the database was free")
	}
	return c.Connections.Recognise(ctx)
}

func (c failsOnce) Sync(ctx context.Context) error {
	if !c.failed.Swap(true) {
		return errors.New("no connection to the database was free")
	}
	return c.Connections.Sync(ctx)
}

// One failure of the database as a server starts does not cost a known bot its half written answers either.
func TestAKnownBotIsUsableAtTakeoverAfterSyncFailedOnce(t *testing.T) {
	w := newWorld(t)
	bot := config.ChatBotConfig{Provider: "telegram", BotToken: "one-a"}
	before := w.configured(bot)
	require.NoError(t, before.Sync(w.ctx))
	conns := w.configured(bot)
	require.NoError(t, w.takesOver(failsOnce{conns, new(atomic.Bool), new(atomic.Bool)}, conns, before.mustOne(t, w), 3*time.Second))
}

func TestAStopDuringTheFirstSyncIsPromptAndTakesNothing(t *testing.T) {
	w := newWorld(t)
	s := w.replica(w.conns)
	s.conns, s.listener.syncWait = slowToSync{w.conns, make(chan struct{})}, time.Hour
	s.Start(w.ctx)
	time.Sleep(100 * time.Millisecond)
	began := time.Now()
	s.Stop()
	assert.Less(t, time.Since(began), time.Second)
	assert.Zero(t, w.count(`chat_listener`))
}

// plain is a source that sets nothing up.
type plain struct{ ConnectionSource }

func TestASourceWithNothingToSyncIsHeardAtOnce(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	s := w.replica(w.conns)
	s.conns, s.listener.syncWait = plain{w.conns}, time.Hour
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens", func() bool { return holder(s) })
}

// A replica that waits holds nothing another needs, and takes over when that one stops.
func TestAReplicaThatWaitsKeepsNobodyFromListening(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	waits, other := w.replica(w.conns), w.replica(w.conns)
	waits.conns, waits.listener.syncWait = slowToSync{w.conns, make(chan struct{})}, 2*time.Second
	waits.Start(w.ctx)
	defer waits.Stop()
	other.Start(w.ctx)
	eventually(t, "the other listens", func() bool { return holder(other) })
	assert.False(t, holder(waits))
	other.Stop()
	eventually(t, "it listens after its wait", func() bool { return holder(waits) })
	_, most := w.fake.heard()
	assert.Equal(t, 1, most)
}
