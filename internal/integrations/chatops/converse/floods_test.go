package converse

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

func TestOneConnectionLeavesOthersTheirShareOfTurns(t *testing.T) {
	l := slots{by: map[string]int{}}
	busy := 0
	for l.take("busy") {
		busy++
	}
	assert.Equal(t, maxTurns-turnsEach, busy)
	for range turnsEach {
		require.True(t, l.take("quiet"))
	}
	assert.False(t, l.take("quiet"))
	l.give("busy")
	assert.False(t, l.take("busy"), "what comes free goes to the others first")
	assert.True(t, l.take("third"))
	for range turnsEach {
		l.give("quiet")
	}
	l.give("third")
	assert.Equal(t, map[string]int{"busy": busy - 1}, l.by)
}

func TestAMessageBeingEditedHoldsUpNoOther(t *testing.T) {
	l := messages{open: map[string]*message{}}
	_, slow := l.hold("slow")
	other := make(chan struct{})
	go func() {
		defer close(other)
		m, done := l.hold("other")
		m.shows = "this"
		done(true)
	}()
	select {
	case <-other:
	case <-time.After(5 * time.Second):
		t.Fatal("another message waited")
	}
	slow(false)
	m, done := l.hold("other")
	assert.Equal(t, "this", m.shows)
	done(false)
	assert.Empty(t, l.open, "nothing is kept of a message that is done with")
}

func TestEveryOpenMessageAboutAChangeIsReached(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, kind, ref, state, created_at)
		SELECT $1, 'C', 'm' || n, 'proposal', 'p' || n || ' u v', 'streaming', NOW() - make_interval(mins => n / 3) FROM generate_series(1, $2::int) n`, w.conn, proposalPage+20)
	seen := map[chat.Ref]bool{}
	var after *post
	for pages := 0; ; pages++ {
		require.Less(t, pages, 5)
		posts, err := w.svc.store.openProposals(w.ctx, "", after, time.Now())
		require.NoError(t, err)
		for _, p := range posts {
			seen[p.ref()] = true
		}
		if len(posts) < proposalPage {
			break
		}
		after = &posts[len(posts)-1]
	}
	assert.Len(t, seen, proposalPage+20)
}
