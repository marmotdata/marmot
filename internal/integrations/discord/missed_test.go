package discord

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

// ago is the id of a message sent that long ago.
func ago(d time.Duration) string { return strconv.FormatInt(idAt(time.Now().Add(-d)), 10) }

// holds has the fake keep messages in a channel and answer as Discord does: the oldest after the one asked for, newest first, and without the server they are in.
func (w *world) holds(channel string, messages ...map[string]any) {
	w.api.Handle("/channels/"+channel+"/messages", func(r chattest.Request) chattest.Reply {
		q, err := url.ParseQuery(r.Query)
		assert.NoError(w.t, err)
		limit, err := strconv.Atoi(q.Get("limit"))
		assert.NoError(w.t, err)
		out := []map[string]any{}
		for _, m := range messages {
			if number(m["id"].(string)) > number(q.Get("after")) && len(out) < limit {
				out = append(out, m)
			}
		}
		slices.Reverse(out)
		return chattest.Reply{Body: out}
	})
}

func written(id, content string) map[string]any {
	return map[string]any{"id": id, "type": 0, "author": map[string]any{"id": "42", "username": "jane"}, "content": content}
}

func mentioning(id, content string) map[string]any {
	m := written(id, "<@500> "+content)
	m["mentions"] = []map[string]any{{"id": "500"}}
	return m
}

// begins brings a new session up in one server, whose channel 111, channel 112 and thread 444 last had a message where told.
func (w *world) begins(conn *chattest.Conn, ops, quiet, thread string) {
	w.event(conn, "READY", `{"session_id":"s","resume_gateway_url":"wss://resume.test","user":{"id":"500"},"application":{"id":"600"},"guilds":[{"id":"900","unavailable":true}]}`)
	w.event(conn, "GUILD_CREATE", fmt.Sprintf(`{"id":"900","channels":[{"id":"111","name":"ops","type":0,"last_message_id":%q},{"id":"112","name":"quiet","type":0,"last_message_id":%q},{"id":"113","name":"empty","type":0,"last_message_id":null}],
		"threads":[{"id":"444","type":11,"parent_id":"111","last_message_id":%q}],"roles":[{"id":"501","tags":{"bot_id":"500"}}]}`, ops, quiet, thread))
}

// settled waits for the queue to come to a message sent after everything else, and returns what was taken in before it.
func (w *world) settled(conn *chattest.Conn) []chat.Inbound {
	w.t.Helper()
	w.event(conn, "MESSAGE_CREATE", `{"id":"`+ago(0)+`","channel_id":"999","type":0,"author":{"id":"42"},"content":"settled"}`)
	var got []chat.Inbound
	require.NoError(w.t, chattest.Eventually(func() bool {
		got = w.h.Messages()
		return len(got) > 0 && got[len(got)-1].Text == "settled"
	}))
	return got[:len(got)-1]
}

func texts(in []chat.Inbound) []string {
	out := []string{}
	for _, m := range in {
		out = append(out, m.Text)
	}
	return out
}

func TestWhatWasAskedDuringARestartIsTakenIn(t *testing.T) {
	w := newWorld(t)
	last, dm, op, th := ago(5*time.Minute), ago(4*time.Minute), ago(3*time.Minute), ago(2*time.Minute)
	w.cur = chattest.NewCursor(number(last))
	w.h.Direct = []string{"333"}
	w.holds("333", written(ago(6*time.Minute), "had before"), written(last, "had last"), written(dm, "direct"))
	fromBot := mentioning(ago(170*time.Second), "a bot's")
	fromBot["author"] = map[string]any{"id": "44", "bot": true}
	w.holds("111", mentioning(op, "in a channel"), written(ago(175*time.Second), ""), fromBot, mentioning(ago(150*time.Second), "then again"))
	w.holds("444", mentioning(th, "in a thread"))
	w.listen()
	conn, _ := w.accept()
	w.begins(conn, ago(150*time.Second), last, th)

	got := w.settled(conn)
	require.Equal(t, []string{"direct", "in a channel", "then again", "in a thread"}, texts(got), "in the order they were sent")
	assert.Equal(t, chat.Inbound{EventID: dm, MessageID: dm, Direct: true, Text: "direct",
		Actor: chat.Actor{Provider: chat.ProviderDiscord, UserID: "42", Name: "jane"}, Target: chat.Target{ChannelID: "333"}}, got[0])
	assert.Equal(t, chat.Inbound{EventID: op, MessageID: op, Text: "in a channel",
		Actor: chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: server, UserID: "42", Name: "jane"}, Target: chat.Target{ChannelID: "111", ReplyTo: op}}, got[1], "never taken for a direct message")
	assert.Equal(t, chat.Target{ChannelID: "111", ThreadID: "444", ReplyTo: "444:" + th}, got[3].Target)
	assert.Empty(t, w.api.Requests("/channels/112/messages"), "nothing new was written there")
	assert.Empty(t, w.api.Requests("/channels/113/messages"))
	for _, r := range w.api.Requests("/messages") {
		assert.Equal(t, http.MethodGet, r.Method)
	}
}

func TestAnOldQuestionIsLeft(t *testing.T) {
	w := newWorld(t)
	w.cur = chattest.NewCursor(number(ago(48 * time.Hour)))
	w.h.Direct = []string{"333"}
	recent := ago(missedFor - time.Minute)
	w.holds("333", written(ago(missedFor+time.Minute), "long ago"), written(recent, "just now"))
	w.listen()
	conn, _ := w.accept()
	w.begins(conn, ago(time.Hour), ago(time.Hour), ago(time.Hour))
	assert.Equal(t, []string{"just now"}, texts(w.settled(conn)))
	assert.Empty(t, w.api.Requests("/channels/111/messages"))
}

func TestABotNeverListenedToStartsFromNow(t *testing.T) {
	w := newWorld(t)
	w.h.Direct = []string{"333"}
	w.listen()
	conn, _ := w.accept()
	before := number(ago(time.Second))
	w.begins(conn, ago(time.Minute), ago(time.Minute), ago(time.Minute))
	assert.Empty(t, w.settled(conn))
	assert.Empty(t, w.api.Requests("/messages"))
	assert.Greater(t, w.cur.Saves()[0], before, "so that a question during the next restart is not lost")
}

func TestASessionThatCannotResumeCatchesUp(t *testing.T) {
	w := newWorld(t)
	w.h.Direct = []string{"333"}
	w.holds("333")
	w.listen()
	first, _ := w.accept()
	w.begins(first, "", "", "")
	require.Empty(t, w.settled(first))
	taken := w.cur.Saves()[len(w.cur.Saves())-1]
	next := strconv.FormatInt(taken+1, 10)
	w.holds("333", written(strconv.FormatInt(taken, 10), "had"), written(next, "in between"))
	first.Send(`{"op":9,"d":false}`)
	second, _ := w.accept()
	w.begins(second, "", "", "")
	require.NoError(t, chattest.Eventually(func() bool { return len(w.h.Messages()) == 2 }))
	assert.Equal(t, "in between", w.h.Messages()[1].Text)
	require.NoError(t, chattest.Eventually(func() bool { s := w.cur.Saves(); return s[len(s)-1] == taken+1 }))
}

func TestAResumedSessionReadsNothingAgain(t *testing.T) {
	w := newWorld(t)
	w.h.Direct = []string{"333"}
	w.holds("333")
	conn := w.ready()
	w.settled(conn)
	read := len(w.api.Requests("/messages"))
	conn.Send(`{"op":7,"d":null}`)
	again, _ := w.accept()
	w.event(again, "RESUMED", `{}`)
	require.NoError(t, chattest.Eventually(func() bool { s := w.h.ConnectedStates(); return len(s) == 3 && s[2] }))
	w.settled(again)
	assert.Len(t, w.api.Requests("/messages"), read, "Discord sends what was missed")
}

func TestAServerThatComesBackLateIsReadNoFurtherBack(t *testing.T) {
	w := newWorld(t)
	l := &listener{c: w.c, creds: creds(), h: w.h, cur: w.cur, botID: botID, since: number(ago(2 * time.Hour))}
	old, recent := ago(time.Hour), ago(time.Minute)
	w.holds("111", mentioning(old, "an hour ago"), mentioning(recent, "just now"))
	l.catchUp(t.Context(), server, botRole, []place{{id: "111", last: recent}, {id: "112", last: old}})
	assert.Equal(t, []string{"just now"}, texts(w.h.Messages()))
	assert.Empty(t, w.api.Requests("/channels/112/messages"))
}

func TestAServerJoinedLaterIsNotRead(t *testing.T) {
	w := newWorld(t)
	w.cur = chattest.NewCursor(number(ago(5 * time.Minute)))
	conn := w.ready()
	w.event(conn, "GUILD_CREATE", `{"id":"901","channels":[{"id":"114","type":0,"last_message_id":"`+ago(time.Minute)+`"}]}`)
	assert.Empty(t, w.settled(conn))
	assert.Empty(t, w.api.Requests("/channels/114/messages"))
}

func TestAChannelThatCannotBeReadHoldsNothingUp(t *testing.T) {
	w := newWorld(t)
	w.cur = chattest.NewCursor(number(ago(5 * time.Minute)))
	at := ago(time.Minute)
	w.api.Handle("/channels/111/messages", func(chattest.Request) chattest.Reply {
		return refused(http.StatusForbidden, codeMissingAccess, "Missing Access")
	})
	w.api.Next("/channels/444/messages", chattest.TooMany(10*time.Millisecond), refused(http.StatusBadGateway, 0, ""), chattest.Reply{Drop: true})
	w.holds("444", mentioning(at, "in a thread"))
	w.listen()
	conn, _ := w.accept()
	w.begins(conn, at, "", at)
	assert.Equal(t, []string{"in a thread"}, texts(w.settled(conn)))
}

func TestASessionThatEndsBeforeAServerWasReadLosesNothingThere(t *testing.T) {
	w := newWorld(t)
	w.cur = chattest.NewCursor(number(ago(5 * time.Minute)))
	w.h.Direct = []string{"333"}
	asked, direct := ago(3*time.Minute), ago(2*time.Minute)
	w.holds("333", written(direct, "direct"))
	w.holds("111", mentioning(asked, "in the server"))
	w.listen()
	first, _ := w.accept()
	w.event(first, "READY", `{"session_id":"s","resume_gateway_url":"wss://resume.test","user":{"id":"500"},"application":{"id":"600"},"guilds":[{"id":"900","unavailable":true}]}`)
	require.Equal(t, []string{"direct"}, texts(w.messages(1)))
	first.Send(`{"op":9,"d":false}`)

	second, _ := w.accept()
	w.begins(second, asked, "", "")
	assert.Contains(t, texts(w.settled(second)), "in the server")
	require.NoError(t, chattest.Eventually(func() bool { s := w.cur.Saves(); return len(s) > 0 && s[len(s)-1] > number(direct) }))
	assert.GreaterOrEqual(t, w.cur.Saves()[0], number(direct), "nothing is kept while the server is still to be read")
}

func TestWhatWasReadBeforeAFailureIsTakenIn(t *testing.T) {
	w := newWorld(t)
	first := number(ago(5 * time.Minute))
	w.cur = chattest.NewCursor(first)
	all := []map[string]any{mentioning(strconv.FormatInt(first+1, 10), "read")}
	for i := range int64(missedPage) {
		all = append(all, written(strconv.FormatInt(first+2+i, 10), ""))
	}
	w.api.Handle("/channels/111/messages", func(r chattest.Request) chattest.Reply {
		if len(w.api.Requests("/channels/111/messages")) > 1 {
			return refused(http.StatusBadGateway, 0, "")
		}
		page := slices.Clone(all[:missedPage])
		slices.Reverse(page)
		return chattest.Reply{Body: page}
	})
	w.listen()
	conn, _ := w.accept()
	w.begins(conn, ago(time.Minute), "", "")
	assert.Equal(t, []string{"read"}, texts(w.settled(conn)))
	assert.Len(t, w.api.Requests("/channels/111/messages"), 1+missedTries)
}

func TestAChannelThatNeverAnswersKeepsNobodyWaiting(t *testing.T) {
	w := newWorld(t)
	w.c.missedWait = 50 * time.Millisecond
	w.cur = chattest.NewCursor(number(ago(5 * time.Minute)))
	w.h.Direct = []string{"333", "334"}
	never := make(chan struct{})
	defer close(never)
	w.api.Handle("/channels/333/messages", func(chattest.Request) chattest.Reply { return chattest.Reply{Hold: never} })
	w.holds("334", written(ago(time.Minute), "direct"))
	assert.Equal(t, []string{"direct"}, texts(w.settled(w.ready())))
}

func TestABusyChannelIsReadToItsEnd(t *testing.T) {
	w := newWorld(t)
	first := number(ago(5 * time.Minute))
	w.cur = chattest.NewCursor(first)
	var all []map[string]any
	for i := range int64(missedPage + 20) {
		all = append(all, written(strconv.FormatInt(first+1+i, 10), ""))
	}
	all = append(all, mentioning(ago(time.Minute), "at last"))
	w.holds("111", all...)
	w.listen()
	conn, _ := w.accept()
	w.begins(conn, ago(time.Minute), "", "")
	assert.Equal(t, []string{"at last"}, texts(w.settled(conn)))
	assert.Len(t, w.api.Requests("/channels/111/messages"), 2)
}
