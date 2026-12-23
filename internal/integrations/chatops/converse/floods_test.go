package converse

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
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
	a := withTools(t)
	first := a.proposes("bob", "scale", a.ofTeam("carol"))
	second := a.proposes("bob", "scale", actions.ApproverRef{Type: actions.ApproverTeam, ID: a.team})
	a.exec(`UPDATE task_action_proposals SET expires_at = NOW() - INTERVAL '1 minute', status = 'expired'`)
	stuck, free := make(chan struct{}), make(chan struct{})
	a.platform.Fail = func(op string, n int) error {
		if op == "edit" && n == 1 {
			close(stuck)
			<-free
		}
		return nil
	}
	slow, other := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(slow)
		a.svc.refresh(a.ctx, first.ID)
	}()
	<-stuck
	go func() {
		defer close(other)
		a.svc.refresh(a.ctx, second.ID)
	}()
	select {
	case <-other:
	case <-time.After(10 * time.Second):
		t.Error("another message waited")
	}
	close(free)
	<-slow
	<-other
	assert.Contains(t, a.theirCard("carol").Card.Body, "Nobody decided in time")
	assert.Empty(t, a.svc.messages.open, "nothing is kept of a message that is done with")
}

func TestEveryOpenMessageAboutAChangeIsReached(t *testing.T) {
	a := withTools(t)
	waits := a.proposes("bob", "scale", a.ofTeam("carol"))
	ended := a.proposes("bob", "scale", actions.ApproverRef{Type: actions.ApproverTeam, ID: a.team})
	// Many messages that read as they should come before the one that does not
	a.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, kind, ref, state, created_at)
		SELECT connection_id, 'C', 'm' || n, kind, ref, state, created_at - make_interval(mins => n / 3) FROM chat_posts, generate_series(1, $2::int) n WHERE starts_with(ref, $1)`, waits.ID, proposalPage+20)
	a.exec(`UPDATE task_action_proposals SET expires_at = NOW() - INTERVAL '1 minute', status = 'expired' WHERE id = $1`, ended.ID)
	a.svc.refresh(a.ctx, "")
	assert.Contains(t, a.theirCard("carol").Card.Body, "Nobody decided in time")
}
