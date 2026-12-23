package chatops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/pkg/config"
)

// replica is one more copy of Marmot on the same database, in a hurry.
func (w *world) replica(conns *Connections) *Service {
	s := w.service(conns, nil)
	s.now = time.Now
	s.lease.length, s.lease.grace = 1500*time.Millisecond, 500*time.Millisecond
	s.listener.try, s.listener.extend = 40*time.Millisecond, 100*time.Millisecond
	s.listener.tick, s.listener.reconcileEvery = 10*time.Millisecond, 30*time.Millisecond
	return s
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	require.NoError(t, chattest.Eventually(ok), what)
}

func holder(s *Service) bool { return len(s.listener.listening()) > 0 }

func TestTwoReplicasNeverListenToOneBot(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	replicas := []*Service{w.replica(w.conns), w.replica(NewConnections(w.db, w.encryptor, w.platforms...))}
	for _, s := range replicas {
		s.Start(w.ctx)
		defer s.Stop()
	}
	for range 4 {
		eventually(t, "somebody listens", func() bool { return holder(replicas[0]) || holder(replicas[1]) })
		for i := range replicas {
			eventually(t, "every replica says so", func() bool {
				v, err := replicas[i].Workspaces(w.ctx)
				return err == nil && len(v) == 1 && v[0].ConnectionID == c.ID && v[0].Listening
			})
		}
		i := 0
		if holder(replicas[1]) {
			i = 1
		}
		require.False(t, holder(replicas[1-i]))
		replicas[i].Stop()
		eventually(t, "the other takes over", func() bool { return holder(replicas[1-i]) })
		replicas[i] = w.replica(NewConnections(w.db, w.encryptor, w.platforms...))
		replicas[i].Start(w.ctx)
		defer replicas[i].Stop()
	}
	_, most := w.fake.heard()
	assert.Equal(t, 1, most)
}

func TestAReplicaStopsWhenItCannotExtendItsLease(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	s := w.replica(w.conns)
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens", func() bool { return holder(s) })

	// Another writer holds the row, so the extension neither works nor fails
	tx, err := w.db.Begin(w.ctx)
	require.NoError(t, err)
	_, err = tx.Exec(w.ctx, `SELECT 1 FROM chat_listener FOR UPDATE`)
	require.NoError(t, err)
	var expires time.Time
	require.NoError(t, w.db.QueryRow(w.ctx, `SELECT expires_at FROM chat_listener`).Scan(&expires))
	eventually(t, "it stops", func() bool { return w.fake.busy() == 0 })
	assert.Less(t, time.Now(), expires, "while the lease still kept others away")
	require.NoError(t, tx.Rollback(w.ctx))
	eventually(t, "and carries on once it can", func() bool { return holder(s) })
	_, most := w.fake.heard()
	assert.Equal(t, 1, most)
}

func TestALeaseIsLostToWhoeverTookIt(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	s := w.replica(w.conns)
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens", func() bool { return holder(s) })
	w.exec(`UPDATE chat_listener SET holder = 'another', expires_at = NOW() + INTERVAL '1 hour'`)
	eventually(t, "it stops", func() bool { return w.fake.busy() == 0 && !holder(s) })
	s.Stop()
	assert.Equal(t, 1, w.count(`chat_listener WHERE holder = 'another' AND expires_at > NOW()`), "and leaves the other's lease alone")
}

func TestALeaseLapsesByEitherClock(t *testing.T) {
	now := time.Now()
	h := held{until: now.Add(time.Second)}
	assert.False(t, h.lapsed(now))
	assert.True(t, h.lapsed(now.Add(time.Second)))
	assert.True(t, h.lapsed(now.Round(0).Add(2*time.Second)), "after a sleep that the steady clock did not count")
}

func TestAChangedTokenReplacesTheListener(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	s := w.replica(w.conns)
	heard := &talk{}
	s.SetConversation(heard)
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens", func() bool { return holder(s) })
	_, err := w.conns.Update(w.ctx, w.editor(), c.ID, ConnectionInput{BotToken: ptr("one-b")})
	require.NoError(t, err)
	eventually(t, "it listens with the new token", func() bool { got, _ := w.fake.heard(); return len(got) == 2 && holder(s) })

	// The configuration takes the bot over on the only replica
	s.Stop()
	configured := w.configured(config.ChatBotConfig{Provider: "telegram", BotToken: "one-config"})
	s = w.replica(configured)
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens with the configuration's", func() bool {
		got, _ := w.fake.heard()
		return got[len(got)-1] == "one-config" && holder(s)
	})
	got, most := w.fake.heard()
	assert.Equal(t, []string{"one-a", "one-b"}, got[:2])
	assert.Equal(t, 1, most)
	assert.Equal(t, 1, heard.took)
}

func TestABotAddedSwitchedOffOrRemovedIsNoticed(t *testing.T) {
	w := newWorld(t)
	s := w.replica(w.conns)
	s.Start(w.ctx)
	defer s.Stop()
	c := w.connect("one-a")
	eventually(t, "added", func() bool { return holder(s) })
	_, err := w.conns.Update(w.ctx, w.editor(), c.ID, ConnectionInput{Enabled: ptr(false)})
	require.NoError(t, err)
	eventually(t, "switched off", func() bool { return w.fake.busy() == 0 })
	_, err = w.conns.Update(w.ctx, w.editor(), c.ID, ConnectionInput{Enabled: ptr(true)})
	require.NoError(t, err)
	eventually(t, "switched on", func() bool { return holder(s) })
	require.NoError(t, w.conns.Delete(w.ctx, w.editor(), c.ID))
	eventually(t, "removed", func() bool { return w.fake.busy() == 0 && !holder(s) })
}

func TestOneBrokenBotDoesNotHoldUpTheOthers(t *testing.T) {
	w := newWorld(t)
	broken, refused := w.connect("one-a"), w.connect("two-a")
	w.exec(`UPDATE chat_connections SET bot_token_encrypted = 'nonsense' WHERE id = $1`, broken.ID)
	w.fake.set(func() { w.fake.listenErrs["two-a"] = errors.Join(chat.ErrFatal, errors.New("two-a was refused")) })
	s := w.replica(w.conns)
	s.Start(w.ctx)
	defer s.Stop()
	fine := w.connect("three-a")
	eventually(t, "the third listens", func() bool { l := s.listener.listening(); return len(l) == 1 && l[0] == fine.ID })
	eventually(t, "what the platform said is kept", func() bool {
		c, err := w.conns.Get(w.ctx, refused.ID)
		return err == nil && c.LastError != "" && !c.OK
	})
	c, err := w.conns.Get(w.ctx, refused.ID)
	require.NoError(t, err)
	assert.NotContains(t, c.LastError, "two-a")
	time.Sleep(100 * time.Millisecond)
	got, _ := w.fake.heard()
	tries := 0
	for _, token := range got {
		if token == "two-a" {
			tries++
		}
	}
	assert.Equal(t, 1, tries, "a refused token is not tried again soon")
}

func TestAListenerIsLeftAloneWhileTheDatabaseCannotBeRead(t *testing.T) {
	w := newWorld(t)
	sv := w.svc.listener
	w1 := wanted{creds: &chat.Credentials{Workspace: chat.Workspace{Provider: "telegram", ConnectionID: "a"}, BotToken: "one-a"}, connections: []string{"a"}, version: "1"}
	active := map[string]*running{}
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	sv.reconcile(ctx, active, map[string]wanted{"k": w1}, unread{})
	eventually(t, "it listens", func() bool { return w.fake.busy() == 1 })
	sv.reconcile(ctx, active, nil, unread{providers: map[string]bool{"telegram": true}})
	sv.reconcile(ctx, active, nil, unread{connections: map[string]bool{"a": true}})
	assert.Equal(t, 1, w.fake.busy())
	sv.reconcile(ctx, active, nil, unread{connections: map[string]bool{"b": true}})
	assert.Zero(t, w.fake.busy())
	assert.Empty(t, active)
}

func TestNothingListensWhenChatIsOff(t *testing.T) {
	w := newWorld(t)
	c := w.connect("one-a")
	s := NewService(Config{Disabled: true}, Deps{DB: w.db, Conns: w.conns, Platforms: w.platforms, Users: w.users})
	s.Start(w.ctx)
	defer s.Stop()
	_, err := s.CreateLinkCode(w.ctx, w.alice.ID, "telegram")
	require.ErrorIs(t, err, ErrDisabled)
	_, err = s.Channels(w.ctx, c.ID)
	require.ErrorIs(t, err, ErrDisabled)
	time.Sleep(50 * time.Millisecond)
	got, _ := w.fake.heard()
	assert.Empty(t, got)
}

// slowToSync knows the configuration's bots only once let go.
type slowToSync struct {
	*Connections
	let chan struct{}
}

func (c slowToSync) Sync(ctx context.Context) error {
	select {
	case <-c.let:
		return c.Connections.Sync(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ready notes, each time this replica takes over, whether it could already use the bot.
type ready struct {
	*talk
	can  func() error
	took chan error
}

func (r ready) TookOver(context.Context) { r.took <- r.can() }

// What takes over closes the answers another replica left half written, and gives up those of a bot it has no tokens for, so it must know the configuration's bots first.
func TestAReplicaKnowsTheConfigurationsBotsBeforeItTakesOver(t *testing.T) {
	w := newWorld(t)
	bot := config.ChatBotConfig{Provider: "telegram", BotToken: "one-a"}
	first := w.configured(bot)
	require.NoError(t, first.Sync(w.ctx))
	id := first.mustOne(t, w)

	conns := slowToSync{w.configured(bot), make(chan struct{})}
	s := w.replica(conns.Connections)
	s.conns = conns
	s.listener.reconcileEvery = time.Hour
	took := make(chan error, 1)
	s.SetConversation(ready{&talk{}, func() error { _, _, err := s.Credentials(w.ctx, id); return err }, took})
	s.Start(w.ctx)
	defer s.Stop()
	select {
	case err := <-took:
		require.Fail(t, "it took over before it knew the bots", "%v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(conns.let)
	select {
	case err := <-took:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.Fail(t, "it never took over")
	}
	eventually(t, "it is heard at the first look", func() bool { return holder(s) })
}

func TestABotOfTheConfigurationThatHangsDoesNotHoldUpTheOthers(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	conns := slowToSync{w.conns, make(chan struct{})}
	s := w.replica(w.conns)
	s.conns, s.listener.syncWait = conns, 50*time.Millisecond
	s.Start(w.ctx)
	defer s.Stop()
	eventually(t, "it listens", func() bool { return holder(s) })
}
