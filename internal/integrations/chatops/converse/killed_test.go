package converse

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// A process that is killed after a press leaves both messages of the change saying that it runs, with no buttons.
func TestTheMessagesOfAKilledChangeSayHowItEnded(t *testing.T) {
	for name, end := range map[string]struct {
		sql, says string
		approve   bool
	}{
		"nobody knows how it ended":  {`UPDATE assistant_actions SET status = 'failed', response_status = NULL`, "It may or may not have run.", false},
		"it was made":                {`UPDATE assistant_actions SET status = 'done', response_status = NULL`, "Done.", false},
		"it was refused":             {`UPDATE assistant_actions SET status = 'failed', response_status = 403`, "It did not work.", false},
		"the press was never heeded": {`UPDATE assistant_actions SET status = 'pending', decided_at = NULL`, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := asking(t, describes("Every order."))
			k := inThread(t, w, "bob: orders needs a description")
			k.tag("alice", "Describe orders")
			w.exec(`UPDATE assistant_actions SET status = 'running', decided_at = NOW()`)
			w.exec(`UPDATE chat_posts SET state = 'streaming' WHERE ref <> ''`)
			w.exec(`UPDATE chat_buttons SET used_at = NOW()`)
			edits := len(k.fake.Requests("/chat.update"))
			w.svc.catchUp(w.ctx)
			w.svc.closeOrphans(w.ctx)
			assert.Len(t, k.fake.Requests("/chat.update"), edits, "it may still run")

			w.exec(end.sql)
			w.svc.catchUp(w.ctx)
			for _, channel := range []string{"C1", "DALICE"} {
				assert.Contains(t, k.change(channel).text, end.says, channel)
			}
			_, approve := k.change("DALICE").buttons["Approve"]
			assert.Equal(t, end.approve, approve)
			edits = len(k.fake.Requests("/chat.update"))
			w.svc.catchUp(w.ctx)
			assert.Len(t, k.fake.Requests("/chat.update"), edits, "it is said once")
			if end.approve {
				alone := k.change("DALICE")
				require.Empty(t, k.press("alice", alone.buttons["Approve"], alone))
				assert.Len(t, w.api.writes(), 1)
				assert.Contains(t, k.change("C1").text, "Done.")
			}
		})
	}
}

// The person who approved it undoes it in Marmot, after its messages said that it was done.
func TestTheMessagesOfAChangeSayThatItWasUndoneSince(t *testing.T) {
	w := asking(t, describes("Every order."), says("Done that."))
	k := inThread(t, w, "bob: orders needs a description")
	k.tag("alice", "Describe orders")
	alone := k.change("DALICE")
	require.Empty(t, k.press("alice", alone.buttons["Approve"], alone))
	require.Contains(t, k.change("C1").text, "Done.")
	w.exec(`UPDATE assistant_actions SET undone_at = NOW()`)
	edits := len(k.fake.Requests("/chat.update"))
	for range 3 {
		require.NoError(t, chatops.ReopenUndone(w.ctx, w.db, w.svc.now()))
		w.svc.catchUp(w.ctx)
	}
	for _, channel := range []string{"C1", "DALICE"} {
		assert.Contains(t, k.change(channel).text, "It was done, and undone since.", channel)
	}
	assert.Len(t, k.fake.Requests("/chat.update"), edits+2, "it is said once in each")
}

func TestAMessageThatCouldNotBeReachedIsEditedLater(t *testing.T) {
	w := asking(t, describes("Every order."))
	k := inThread(t, w, "bob: orders needs a description")
	k.tag("alice", "Describe orders")
	w.exec(`UPDATE assistant_actions SET status = 'done', decided_at = NOW()`)
	before := len(k.fake.Requests("/chat.update"))
	k.fake.Next("/chat.update", chattest.Reply{Status: http.StatusBadGateway}, chattest.Reply{Status: http.StatusBadGateway})
	w.svc.catchUp(w.ctx)
	w.svc.catchUp(w.ctx)
	assert.Len(t, k.fake.Requests("/chat.update"), before+4, "each of the two is tried again")
	w.svc.catchUp(w.ctx)
	assert.Len(t, k.fake.Requests("/chat.update"), before+4)
	assert.Contains(t, k.change("C1").text, "Done.")
	assert.Contains(t, k.change("DALICE").text, "Done.")
}

// The server stops during a press, and the edit that makes the button again gets no answer.
func TestAButtonThatCouldNotBeShownAgainIsMadeLater(t *testing.T) {
	w := asking(t, describes("Every order."), says("Done that."))
	k := inThread(t, w, "bob: orders needs a description")
	k.tag("alice", "Describe orders")
	w.exec(`UPDATE chat_buttons SET used_at = NOW() - INTERVAL '10 minutes'`)
	before := len(k.fake.Requests("/chat.update"))
	k.fake.Next("/chat.update", chattest.Reply{Status: http.StatusBadGateway}, chattest.Reply{Status: http.StatusBadGateway})
	for range 3 {
		w.svc.catchUp(w.ctx)
	}
	assert.Len(t, k.fake.Requests("/chat.update"), before+4, "each of the two is tried again, once")
	assert.Equal(t, "1", w.text(`SELECT COUNT(*)::text FROM chat_buttons WHERE kind = 'change_approve'`))
	alone := k.change("DALICE")
	require.NotEmpty(t, alone.buttons["Approve"])
	require.Empty(t, k.press("alice", alone.buttons["Approve"], alone))
	assert.Len(t, w.api.writes(), 1)
	assert.Contains(t, k.change("C1").text, "Done.")
}

// The server stops once the messages say that the change runs, and before anything was decided.
func TestAMessageThatSaysRunningTooSoonIsPutRight(t *testing.T) {
	for name, end := range map[string]struct {
		sql, says string
		approves  bool
	}{
		"still waits": {`SELECT 1`, "Approve it to go ahead", true},
		"ran out":     {`UPDATE assistant_actions SET expires_at = NOW() - INTERVAL '1 second'`, "in time", false},
		"failed":      {`UPDATE assistant_actions SET status = 'failed', response_status = 500, decided_at = NOW()`, "It did not work.", false},
	} {
		// By either record: the open message or the used button
		for _, recorded := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				w := asking(t, describes("Every order."), says("Done that."))
				k := inThread(t, w, "bob: orders needs a description")
				k.tag("alice", "Describe orders")
				thread := &thread{}
				var action string
				require.NoError(t, w.db.QueryRow(w.ctx, `SELECT t.id::text, t.conversation_id::text, a.id::text FROM chat_threads t JOIN assistant_actions a ON a.conversation_id = t.conversation_id`).Scan(&thread.id, &thread.conversationID, &action))
				require.NoError(t, w.svc.store.redrawing(w.ctx, thread, &assistant.Action{ID: action, Status: assistant.ActionRunning}, w.svc.now()))
				if !recorded {
					w.exec(`UPDATE chat_posts SET state = 'done'`)
				}
				w.exec(end.sql)
				w.svc.catchUp(w.ctx)
				alone := k.change("DALICE")
				assert.Contains(t, alone.text, end.says)
				assert.Equal(t, end.approves, alone.buttons["Approve"] != "")
				edits := len(k.fake.Requests("/chat.update"))
				w.svc.catchUp(w.ctx)
				assert.Len(t, k.fake.Requests("/chat.update"), edits, "it is put right once")
			})
		}
	}
}
