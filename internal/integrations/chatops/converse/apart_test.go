package converse

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/api/v1/docpages"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/pkg/config"
)

// shown is a message as Slack shows it now.
type shown struct {
	channel, ts, text string
	buttons           map[string]string
}

// screen is what a channel shows, oldest first.
func (k *talk) screen(channel string) []shown {
	k.t.Helper()
	latest := map[string]map[string]any{}
	var order []string
	for i, r := range k.fake.Requests("/chat.postMessage") {
		ts := fmt.Sprintf("1700000001.%06d", i+1)
		b := bodyOf(k.t, r)
		if to := fmt.Sprint(b["channel"]); to == channel || strings.HasPrefix(to, "U") && "D"+to[1:] == channel {
			order = append(order, ts)
			latest[ts] = b
		}
	}
	for _, r := range k.fake.Requests("/chat.update") {
		b := bodyOf(k.t, r)
		if ts := fmt.Sprint(b["ts"]); latest[ts] != nil && b["channel"] == channel {
			latest[ts] = b
		}
	}
	var out []shown
	for _, ts := range order {
		s := shown{channel: channel, ts: ts, buttons: map[string]string{}}
		var walk func(v any)
		walk = func(v any) {
			switch v := v.(type) {
			case []any:
				for _, e := range v {
					walk(e)
				}
			case map[string]any:
				if id, ok := chat.ButtonID(fmt.Sprint(v["action_id"])); ok {
					label, _ := v["text"].(map[string]any)
					s.buttons[fmt.Sprint(label["text"])] = id
					return
				}
				if text, ok := v["text"].(string); ok {
					s.text += text + "\n"
				}
				for _, e := range v {
					walk(e)
				}
			}
		}
		walk(latest[ts])
		out = append(out, s)
	}
	return out
}

// change is the last message of a channel about a change.
func (k *talk) change(channel string) shown {
	k.t.Helper()
	for _, s := range backwards(k.screen(channel)) {
		if len(s.buttons) > 0 || strings.Contains(s.text, "Nothing changed") || strings.Contains(s.text, "Done.") || strings.Contains(s.text, "in Marmot") {
			return s
		}
	}
	return shown{}
}

func backwards(in []shown) []shown {
	out := make([]shown, 0, len(in))
	for i := len(in) - 1; i >= 0; i-- {
		out = append(out, in[i])
	}
	return out
}

// press presses a button as Slack reports it, and returns what the person is told.
func (k *talk) press(who, id string, on shown) string {
	k.t.Helper()
	require.NotEmpty(k.t, id)
	k.events++
	told := len(k.fake.Requests("/respond"))
	payload, err := json.Marshal(map[string]any{
		"type": "block_actions", "user": map[string]string{"id": "U" + strings.ToUpper(who), "team_id": "T1"}, "team": map[string]string{"id": "T1"},
		"container": map[string]any{"channel_id": on.channel, "message_ts": on.ts}, "response_url": k.fake.URL + "/respond",
		"actions": []any{map[string]string{"action_id": chat.ButtonData(id), "action_ts": fmt.Sprint(k.events)}},
	})
	require.NoError(k.t, err)
	updates := len(k.fake.Requests("/chat.update"))
	k.conn.Send(fmt.Sprintf(`{"type":"interactive","envelope_id":"p%d","payload":%s}`, k.events, payload))
	require.Eventually(k.t, func() bool {
		return len(k.fake.Requests("/respond")) > told || len(k.fake.Requests("/chat.update")) > updates && k.free()
	}, 10*time.Second, 10*time.Millisecond)
	if r := k.fake.Requests("/respond"); len(r) > told {
		return fmt.Sprint(bodyOf(k.t, r[len(r)-1])["text"])
	}
	return ""
}

func (k *talk) free() bool {
	var free bool
	err := k.db.QueryRow(k.ctx, `SELECT NOT EXISTS (SELECT 1 FROM chat_threads WHERE locked_until > NOW())`).Scan(&free)
	return err == nil && free
}

func notes(content string) *llm.Reply {
	in, _ := json.Marshal(map[string]any{"operation": "postDocsEntityPages", "path_params": map[string]string{"entityType": "data_product", "entityId": "7b0f7c1e-6f0e-4a63-9d55-0d2d5c1d9a11"}, "body": map[string]string{"title": "Refunds", "content": content}})
	return &llm.Reply{Calls: []llm.ToolCall{{ID: "c1", Name: "call_api", Input: in}}, Stop: llm.StopToolUse}
}

// savesNotes has the world save documentation pages as the server does.
func (w *world) savesNotes() {
	common.SetChatWrites([]common.Route{{Method: http.MethodPost, Path: "/api/v1/docs/entity/{entityType}/{entityId}/pages"}, {Method: http.MethodPut, Path: "/api/v1/assets/{id}"}})
	w.exec(`INSERT INTO data_products (id, name) VALUES ('7b0f7c1e-6f0e-4a63-9d55-0d2d5c1d9a11', 'Refunds')`)
	h := docpages.NewHandler(docs.NewService(docs.NewPostgresRepository(w.db)), w.users, w.api.auth, &config.Config{})
	for _, r := range h.Routes() {
		f := r.Handler
		for i := len(r.Middleware) - 1; i >= 0; i-- {
			f = r.Middleware[i](f)
		}
		w.mux.HandleFunc(r.Method+" "+r.Path, f)
	}
}

// Someone asks in a thread for what was decided to be written down, approves it alone, and it is saved as them.
func TestFromAThreadToASavedNote(t *testing.T) {
	const decided = "Refunds are read from refunds_v2. Sam and Bob decided it."
	w := newWorld(t, notes(decided), says("I wrote it down."))
	w.savesNotes()
	// Alice may write documentation, which not everyone in the channel may
	w.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, w.people["alice"].ID)
	k := inThread(t, w, "sam: Which table has refunds?", "bob: refunds_v2 from now on")
	k.tag("alice", "write down what we decided here")
	assert.Contains(t, k.turn(0), "refunds_v2 from now on")

	inChannel, alone := k.change("C1"), k.change("DALICE")
	assert.Contains(t, inChannel.text, "I sent it to you in a direct message, where you can approve it.")
	assert.NotContains(t, inChannel.buttons, "Approve")
	assert.Contains(t, inChannel.buttons, "Cancel")
	assert.Contains(t, alone.text, decided)
	assert.Contains(t, alone.text, "POST /api/v1/docs/entity/data_product")
	require.Contains(t, alone.buttons, "Approve")
	assert.Contains(t, alone.buttons, "Cancel")
	assert.Equal(t, "0", w.text(`SELECT COUNT(*)::text FROM doc_pages`))

	assert.Empty(t, k.press("alice", alone.buttons["Approve"], alone))
	assert.Equal(t, decided, w.text(`SELECT content FROM doc_pages`))
	assert.Equal(t, w.people["alice"].ID, w.text(`SELECT created_by FROM doc_pages`))
	for _, channel := range []string{"C1", "DALICE"} {
		now := k.change(channel)
		assert.Contains(t, now.text, "Done.", channel)
		assert.Empty(t, now.buttons, channel)
	}
	all := k.screen("C1")
	assert.Contains(t, all[len(all)-1].text, "I wrote it down.", "the conversation goes on in the thread")
	assert.Len(t, k.screen("DALICE"), 1)
	assert.Equal(t, pressedLate, k.press("alice", alone.buttons["Approve"], alone), "it works once")
	assert.Equal(t, "1", w.text(`SELECT COUNT(*)::text FROM doc_pages`))
}

// What came of a change made with the person's own access is not told to a conversation the channel reads.
func TestTheChannelHearsOnlyHowItEnded(t *testing.T) {
	w := asking(t, describes("Every order."), says("Done that."))
	w.answersIn("C1", "alice", "bob")
	w.api.wrote = `{"id":"a1","secret_field":"only for alice"}`
	w.say(w.mention("alice", "C1", "T1", "Describe orders"))
	assert.Empty(t, w.pressed("alice", "Approve").Reply)
	writes := w.api.writes()
	require.Len(t, writes, 1)
	assert.False(t, auth.IsNarrowed(writes[0].principal), "it is made with her own access")
	assert.NotContains(t, w.heard(), "only for alice")
	assert.Contains(t, w.heard(), "approved this change in a direct message, and it was made")
	for _, r := range w.api.seen {
		if r.method == http.MethodGet {
			assert.True(t, auth.IsNarrowed(r.principal) || r.path == "/api/v1/assets/a1", r.path)
		}
	}
	assert.Contains(t, w.last(), "Done that.")
}

func TestCancellingEitherMessageCancelsBoth(t *testing.T) {
	for _, from := range []string{"C1", "DALICE"} {
		t.Run(from, func(t *testing.T) {
			w := asking(t, describes("Every order."), says("Left as it is."))
			k := inThread(t, w, "bob: orders needs a description")
			k.tag("alice", "Describe orders")
			before := k.change("DALICE")
			on := k.change(from)
			assert.Empty(t, k.press("alice", on.buttons["Cancel"], on))
			for _, channel := range []string{"C1", "DALICE"} {
				now := k.change(channel)
				assert.Contains(t, now.text, "Nothing changed", channel)
				assert.Empty(t, now.buttons, channel)
			}
			assert.Equal(t, pressedLate, k.press("alice", before.buttons["Approve"], before))
			assert.Empty(t, w.api.writes())
		})
	}
}

func TestNobodyElseDecidesEitherMessage(t *testing.T) {
	w := asking(t, describes("Every order."))
	k := inThread(t, w, "sam: orders needs a description")
	k.tag("alice", "Describe orders")
	inChannel, alone := k.change("C1"), k.change("DALICE")
	assert.Equal(t, notYours, k.press("bob", inChannel.buttons["Cancel"], inChannel))
	assert.Equal(t, notYours, k.press("bob", alone.buttons["Approve"], alone))
	assert.Contains(t, k.press("sam", inChannel.buttons["Cancel"], inChannel), "/marmot link")
	// The button that approves works on the message it came with and nowhere else
	assert.Contains(t, k.press("alice", alone.buttons["Approve"], inChannel), "direct message")
	assert.Equal(t, pressedLate, k.press("alice", alone.buttons["Approve"], shown{channel: "DALICE", ts: "1.1"}))
	assert.Empty(t, w.api.writes())
	assert.Equal(t, assistant.ActionPending, w.text(`SELECT status FROM assistant_actions`))
	assert.Contains(t, k.change("DALICE").buttons, "Approve")
}

func TestAChangeTooLongIsSentWithoutApprove(t *testing.T) {
	w := asking(t, describes(strings.Repeat("A long description. ", 300)))
	k := inThread(t, w, "bob: orders needs a description")
	k.tag("alice", "Describe orders")
	assert.Contains(t, k.change("C1").text, "too long to approve there")
	alone := k.change("DALICE")
	assert.Contains(t, alone.text, "too long to show here in full")
	assert.NotContains(t, alone.buttons, "Approve")
	assert.Contains(t, alone.buttons, "Cancel")
}

func TestADirectMessageThatCannotBeSent(t *testing.T) {
	w := asking(t, describes("Every order."))
	k := inThread(t, w, "bob: orders needs a description")
	k.refuses = "UALICE"
	k.tag("alice", "Describe orders")
	inChannel := k.change("C1")
	assert.Contains(t, inChannel.text, "To approve it, open it in Marmot.")
	assert.NotContains(t, inChannel.text, "I sent it")
	assert.Contains(t, inChannel.buttons, "Cancel")
	assert.Equal(t, "0", w.text(`SELECT COUNT(*)::text FROM chat_buttons WHERE kind = 'change_approve' AND used_at IS NULL`))
}

func TestApprovingFromChatSwitchedOffSendsNothing(t *testing.T) {
	w := asking(t, describes("Every order."))
	w.answersIn("C1", "alice")
	_, err := w.bots.SetApproveFromChat(w.ctx, false, w.people["alice"].ID)
	require.NoError(t, err)
	w.say(w.mention("alice", "C1", "T1", "Describe orders"))
	assert.Contains(t, w.card("change").Body, toApproveOpen)
	for _, c := range w.platform.Calls() {
		assert.Equal(t, "C1", c.Ref.ChannelID)
	}
}

func TestAChangeDecidedElsewhereShowsOnBoth(t *testing.T) {
	for what, end := range map[string]struct {
		sql, says string
	}{
		"approved in Marmot": {`UPDATE assistant_actions SET status = 'done', decided_at = NOW()`, "Done."},
		"nobody decided":     {`UPDATE assistant_actions SET expires_at = NOW() - INTERVAL '1 second'`, "Nobody decided in time"},
	} {
		t.Run(what, func(t *testing.T) {
			w := asking(t, describes("Every order."))
			k := inThread(t, w, "bob: orders needs a description")
			k.tag("alice", "Describe orders")
			alone := k.change("DALICE")
			w.svc.catchUp(w.ctx)
			assert.Contains(t, k.change("DALICE").buttons, "Approve", "it still waits")
			w.exec(end.sql)
			assert.NotEmpty(t, alone.buttons["Approve"])
			w.svc.catchUp(w.ctx)
			for _, channel := range []string{"C1", "DALICE"} {
				now := k.change(channel)
				assert.Contains(t, now.text, end.says, channel)
				assert.Empty(t, now.buttons, channel)
			}
			edits := len(k.fake.Requests("/chat.update"))
			w.svc.catchUp(w.ctx)
			assert.Len(t, k.fake.Requests("/chat.update"), edits, "it is said once")
		})
	}
}

func TestAChannelNobodyAnswersForKeepsNoneOfTheChange(t *testing.T) {
	w := asking(t, describes("Every order."))
	k := inThread(t, w, "bob: orders needs a description")
	k.tag("alice", "Describe orders")
	alone := k.change("DALICE")
	w.exec(`UPDATE chat_destinations SET answers = FALSE`)
	assert.Equal(t, pressedLate, k.press("alice", alone.buttons["Approve"], alone), "its conversation is over")
	assert.Empty(t, w.api.writes())
	w.exec(`UPDATE assistant_actions SET status = 'done', decided_at = NOW()`)
	w.svc.catchUp(w.ctx)
	assert.NotContains(t, k.change("C1").text, "Every order")
	assert.Contains(t, k.change("C1").text, "Done.")
	assert.Contains(t, k.change("DALICE").text, "Every order")
}

func TestAChangeWhoseChannelIsSharedLaterIsNotApprovedInChat(t *testing.T) {
	w := asking(t, describes("Every order."))
	k := inThread(t, w, "bob: orders needs a description")
	k.tag("alice", "Describe orders")
	alone := k.change("DALICE")
	require.Contains(t, alone.buttons, "Approve")
	k.conn.Send(sharedEvent("x1", `{"type":"app_mention","channel":"C1","user":"UBOB","team":"T1","ts":"1700000200.1","text":"<@UBOT> hello"}`))
	require.Eventually(t, func() bool {
		bob := k.screen("DBOB")
		return len(bob) == 1 && strings.Contains(bob[0].text, "People outside your company")
	}, 10*time.Second, 10*time.Millisecond)

	assert.Equal(t, pressedLate, k.press("alice", alone.buttons["Approve"], alone))
	assert.Empty(t, w.api.writes())
	assert.Equal(t, assistant.ActionPending, w.text(`SELECT status FROM assistant_actions`), "it can still be approved in Marmot")
	w.exec(`UPDATE assistant_actions SET status = 'done', decided_at = NOW()`)
	w.svc.catchUp(w.ctx)
	assert.NotContains(t, k.change("C1").text, "Every order")
	assert.Contains(t, k.change("C1").text, "Done.")
	assert.Contains(t, k.change("DALICE").text, "Every order")
}

func TestAnApprovalHoldsForWhatWasShown(t *testing.T) {
	w := asking(t, describes("Every order."))
	w.answersIn("C1", "alice")
	w.say(w.mention("alice", "C1", "T1", "Describe orders"))
	w.exec(`UPDATE assistant_actions SET body = '{"description":"Something else."}'`)
	assert.Empty(t, w.pressed("alice", "Approve").Reply)
	assert.Empty(t, w.api.writes())
	assert.Contains(t, w.sent(), "This is not what the message showed.")
}

// The server stopped between spending the button and showing what came of it.
func TestAPressThatCameToNothingLeavesNoDeadButton(t *testing.T) {
	for name, tc := range map[string]struct {
		end      string
		approves bool
		says     string
	}{
		"still waits": {`SELECT 1`, true, "Approve it to go ahead"},
		"ran out":     {`UPDATE assistant_actions SET expires_at = NOW() - INTERVAL '1 second'`, false, "in time"},
		"was made":    {`UPDATE assistant_actions SET status = 'done', decided_at = NOW()`, false, "Done."},
	} {
		t.Run(name, func(t *testing.T) {
			w := asking(t, describes("Every order."), says("Done that."))
			k := inThread(t, w, "bob: orders needs a description")
			k.tag("alice", "Describe orders")
			w.exec(`UPDATE chat_buttons SET used_at = NOW() - INTERVAL '10 minutes'`)
			w.exec(tc.end)
			w.svc.catchUp(w.ctx)
			alone, inChannel := k.change("DALICE"), k.change("C1")
			assert.Contains(t, alone.text, tc.says)
			assert.Equal(t, tc.approves, alone.buttons["Approve"] != "")
			assert.Equal(t, tc.approves, inChannel.buttons["Cancel"] != "")
			edits := len(k.fake.Requests("/chat.update"))
			w.svc.catchUp(w.ctx)
			assert.Len(t, k.fake.Requests("/chat.update"), edits, "it is made again once")
			if tc.approves {
				assert.Empty(t, k.press("alice", alone.buttons["Approve"], alone))
				assert.Len(t, w.api.writes(), 1)
			}
		})
	}
}
