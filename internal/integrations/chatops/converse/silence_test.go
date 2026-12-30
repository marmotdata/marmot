package converse

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// told are the messages sent to one account alone.
func (w *world) told(name string) []chat.Outgoing {
	var out []chat.Outgoing
	for _, c := range w.platform.Calls() {
		if c.Op == "send" && c.Err == nil && (c.Out.OnlyTo == name || c.Ref.ChannelID == "dm-"+name) {
			out = append(out, c.Out)
		}
	}
	return out
}

func TestAMentionWhoseTeamIsEmptySaysWhoCanPutItRight(t *testing.T) {
	w := newWorld(t)
	w.answersIn("C1")
	w.person("root", "admin")
	w.say(w.mention("alice", "C1", "", "What is in orders?"))
	w.say(w.mention("root", "C1", "", "What is in orders?"))
	require.Len(t, w.told("alice"), 1)
	require.Len(t, w.told("root"), 1)
	assert.Contains(t, w.told("alice")[0].Text, "nobody is in its team")
	assert.Contains(t, w.told("alice")[0].Text, "ask a Marmot administrator")
	assert.Empty(t, w.told("alice")[0].Buttons)
	require.Len(t, w.told("root")[0].Buttons, 1)
	assert.Equal(t, root+"/settings/teams/"+w.team, w.told("root")[0].Buttons[0].URL)
	assert.Empty(t, w.model.Turns)

	w.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, w.team, w.people["root"].ID)
	w.model.Replies = []any{says("Orders.")}
	w.say(w.mention("alice", "C1", "", "hello"))
	assert.Contains(t, w.last(), "Orders.", "as soon as somebody is in the team")
}

func TestAskingAgainLaterIsNotMetWithSilence(t *testing.T) {
	w := newWorld(t)
	now := time.Now()
	w.svc.now = func() time.Time { return now }
	for range 3 {
		w.say(w.mention("alice", "C9", "", "hello"))
	}
	assert.Len(t, w.told("alice"), 1, "once for several in a row")
	now = now.Add(againEvery + time.Second)
	w.say(w.mention("alice", "C9", "", "hello"))
	assert.Len(t, w.told("alice"), 2)
}

func TestAWorkspaceNobodyConnectedIsToldOnce(t *testing.T) {
	w := newWorld(t)
	for i := range 2 * accountPerMinute {
		in := w.mention([]string{"mallory", "trudy"}[i%2], "C1", "", "hello")
		in.Actor.WorkspaceID = "elsewhere"
		w.svc.NotConnected(w.conn, in)
	}
	w.settle()
	require.Len(t, w.platform.Texts(), 1)
	assert.Contains(t, w.last(), "Your server is not connected to Marmot")
	assert.Len(t, w.told("mallory"), 1, "to whoever asked alone")
}

type noAudience struct{}

func (noAudience) Audience(context.Context, string) (auth.Principal, error) {
	return nil, errors.New("the database is away")
}

func TestAFaultOfMarmotIsSaid(t *testing.T) {
	w := newWorld(t)
	w.answersIn("C1", "alice")
	w.svc.deps.Audience = noAudience{}
	require.NoError(t, w.svc.Message(w.ctx, w.conn, w.mention("alice", "C1", "", "hello")))
	require.Len(t, w.told("alice"), 1)
	assert.Equal(t, tryLater, w.last())

	// Someone else, so that it is due again
	w.platform.Fail = func(string, int) error { return errors.New("no way out") }
	require.Error(t, w.svc.Message(w.ctx, w.conn, w.mention("bob", "C1", "", "hello")), "nobody was told, so it is to be delivered again")
}

func TestAnAnswerThatMayNotBePostedIsSaid(t *testing.T) {
	w := newWorld(t, says("Orders."))
	w.answersIn("C1", "alice")
	w.platform.Fail = func(op string, n int) error {
		if op == "send" && n == 1 {
			return chat.ErrFatal
		}
		return nil
	}
	w.say(w.mention("alice", "C1", "", "What is in orders?"))
	require.Len(t, w.told("alice"), 1)
	assert.Equal(t, cannotPost, w.told("alice")[0].Text)
}

func TestSomebodySwitchedOffIsNotToldToLinkAgainOnly(t *testing.T) {
	w := newWorld(t)
	w.exec(`UPDATE users SET active = FALSE WHERE username = 'bob'`)
	w.say(w.dm("bob", "hello"))
	assert.Contains(t, w.last(), "Ask a Marmot administrator")
	w.say(w.dm("mallory", "hello"))
	out := w.told("mallory")[0]
	require.Len(t, out.Buttons, 1)
	assert.Equal(t, root+"/account/chat?link=discord", out.Buttons[0].URL)
	assert.Equal(t, root, out.LinkBase)
}
