package converse

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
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
