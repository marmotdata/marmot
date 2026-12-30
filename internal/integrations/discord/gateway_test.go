package discord

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

func TestTheBotAsksForNoPrivilegedIntent(t *testing.T) {
	w := newWorld(t)
	w.listen()
	conn, id := w.accept()
	assert.Equal(t, "wss://gateway.test/?v=10&encoding=json", conn.URL)
	assert.EqualValues(t, opIdentify, id["op"])
	d := id["d"].(map[string]any)
	assert.Equal(t, fakeToken, d["token"])
	got := int(d["intents"].(float64))
	assert.Equal(t, 1+512+4096, got)
	assert.Zero(t, got&(1<<1|1<<8|1<<15), "members, presences and message content are the privileged ones")

	w.stop()
	require.NoError(t, w.ended())
	code, err := conn.CloseCode()
	require.NoError(t, err)
	assert.Equal(t, closeDone, code, "a bot that stops listening ends its session")
}

func TestTheCommandIsSetUpOnce(t *testing.T) {
	w := newWorld(t)
	w.api.Next("/commands", chattest.TooMany(10*time.Millisecond))
	conn := w.ready()
	r := w.api.WaitRequests(t, "/applications/600/commands", 2)
	assert.Equal(t, http.MethodPut, r[1].Method)
	var cmds []struct {
		Name     string `json:"name"`
		Contexts []int  `json:"contexts"`
		Options  []struct {
			Name string `json:"name"`
		} `json:"options"`
	}
	r[1].JSON(t, &cmds)
	require.Len(t, cmds, 1)
	assert.Equal(t, []int{0, 1}, cmds[0].Contexts, "in a server and in a direct message")
	assert.Len(t, cmds[0].Options, 4)

	conn.Send(`{"op":9,"d":false}`)
	again, _ := w.accept()
	w.event(again, "READY", `{"session_id":"s2","resume_gateway_url":"wss://resume.test","user":{"id":"500"},"application":{"id":"600"}}`)
	w.event(again, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"hi"}`)
	w.messages(1)
	assert.Len(t, w.api.Requests("/commands"), 2)
}

func TestASessionResumesWhereItWas(t *testing.T) {
	w := newWorld(t)
	first := w.ready()
	w.event(first, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"one"}`)
	w.messages(1)
	first.Send(`{"op":7,"d":null}`)

	second, resume := w.accept()
	assert.Equal(t, "wss://resume.test/?v=10&encoding=json", second.URL)
	assert.EqualValues(t, opResume, resume["op"])
	d := resume["d"].(map[string]any)
	assert.Equal(t, "sess1", d["session_id"])
	assert.EqualValues(t, 3, d["seq"])
	code, err := first.CloseCode()
	require.NoError(t, err)
	assert.Equal(t, closeResume, code, "closing with 1000 would end the session")
	require.NoError(t, w.h.WaitConnected(false))

	// Discord sends what was missed, which may be something the bot already has.
	w.event(second, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"one"}`)
	w.event(second, "MESSAGE_CREATE", `{"id":"2","channel_id":"333","type":0,"author":{"id":"42"},"content":"two"}`)
	w.event(second, "RESUMED", `{}`)
	require.NoError(t, w.h.WaitConnected(true))
	got := w.messages(3)
	assert.Equal(t, got[0], got[1], "a message that comes twice is the same event")
	assert.Equal(t, "two", got[2].Text)
	assert.Len(t, w.api.Requests("/gateway/bot"), 1, "resuming takes no new session")
}

func TestASessionThatCannotResumeStartsAgain(t *testing.T) {
	for name, end := range map[string]func(*chattest.Conn){
		"invalid session": func(c *chattest.Conn) { c.Send(`{"op":9,"d":false}`) },
		"timed out":       func(c *chattest.Conn) { c.CloseWith(4009) },
		"bad sequence":    func(c *chattest.Conn) { c.CloseWith(4007) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			end(w.ready())
			conn, id := w.accept()
			assert.Equal(t, "wss://gateway.test/?v=10&encoding=json", conn.URL)
			assert.EqualValues(t, opIdentify, id["op"])
			w.mu.Lock()
			defer w.mu.Unlock()
			require.Len(t, w.waited, 1)
			assert.GreaterOrEqual(t, w.waited[0], 5*time.Second, "Discord allows a new session every five seconds")
		})
	}
}

func TestAnInvalidSessionThatMayResumeDoes(t *testing.T) {
	w := newWorld(t)
	w.ready().Send(`{"op":9,"d":true}`)
	_, m := w.accept()
	assert.EqualValues(t, opResume, m["op"])
}

func TestRefusedCredentialsEndListening(t *testing.T) {
	for _, code := range []int{4004, 4014} {
		w := newWorld(t)
		logged := captureLog(t)
		w.ready().CloseWith(code)
		err := w.ended()
		require.ErrorIs(t, err, chat.ErrFatal)
		assert.NotContains(t, err.Error()+logged(), fakeToken)
	}
	w := newWorld(t)
	w.api.Next("/gateway/bot", refused(http.StatusUnauthorized, 0, "401: Unauthorized"))
	w.listen()
	require.ErrorIs(t, w.ended(), chat.ErrFatal)
}

func TestTheLastSessionsOfTheDayAreLeft(t *testing.T) {
	w := newWorld(t)
	w.api.Next("/gateway/bot", sessions(10))
	w.listen()
	require.ErrorIs(t, w.ended(), chat.ErrFatal)
	assert.Empty(t, w.dial.Conns)
}

func TestListenHandsBackAfterAFewFailures(t *testing.T) {
	w := newWorld(t)
	w.api.Handle("/gateway/bot", func(chattest.Request) chattest.Reply { return chattest.Reply{Drop: true} })
	w.listen()
	err := w.ended()
	require.ErrorIs(t, err, chat.ErrUnreachable)
	assert.NotErrorIs(t, err, chat.ErrFatal)
	assert.Len(t, w.api.Requests("/gateway/bot"), quickReconnects+1)
}

func TestTheTokenIsNotSentUnencrypted(t *testing.T) {
	w := newWorld(t)
	w.api.Handle("/gateway/bot", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"url": "http://gateway.test"}}
	})
	w.listen()
	require.Error(t, w.ended())
	assert.Empty(t, w.dial.Conns)
}

func TestAConnectionThatStopsAnsweringIsReplaced(t *testing.T) {
	w := newWorld(t)
	w.listen()
	conn, err := w.dial.Accept()
	require.NoError(t, err)
	conn.Send(`{"op":10,"d":{"heartbeat_interval":20}}`)
	_, err = conn.Next()
	require.NoError(t, err)
	b, err := conn.Next()
	require.NoError(t, err)
	assert.JSONEq(t, `{"op":1,"d":null}`, string(b))
	conn.Send(`{"op":11}`)
	code, err := conn.CloseCode()
	require.NoError(t, err)
	assert.Equal(t, closeResume, code)
	w.accept()
}

func TestDirectMessage(t *testing.T) {
	w := newWorld(t)
	w.event(w.ready(), "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42","username":"jane","global_name":"Jane Doe"},"content":"who owns orders?"}`)
	assert.Equal(t, chat.Inbound{
		EventID: "1", MessageID: "1", Direct: true, Text: "who owns orders?",
		Actor:  chat.Actor{Provider: chat.ProviderDiscord, UserID: "42", Name: "Jane Doe"},
		Target: chat.Target{ChannelID: "333"},
	}, w.messages(1)[0])
}

func TestMention(t *testing.T) {
	w := newWorld(t)
	conn := w.ready()
	w.event(conn, "MESSAGE_CREATE", `{"id":"1","guild_id":"900","channel_id":"111","channel_type":0,"type":0,"author":{"id":"42","username":"jane"},"content":"<@500> does <@43> own orders?","mentions":[{"id":"500"},{"id":"43","username":"sam"}]}`)
	w.event(conn, "MESSAGE_CREATE", `{"id":"2","guild_id":"900","channel_id":"111","type":0,"author":{"id":"42","username":"jane"},"content":"<@&501> and invoices?","mention_roles":["501"]}`)
	got := w.messages(2)
	assert.Equal(t, chat.Inbound{
		EventID: "1", MessageID: "1", Text: "does @sam own orders?",
		Actor:  chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: server, UserID: "42", Name: "jane"},
		Target: chat.Target{ChannelID: "111", ReplyTo: "1"},
	}, got[0])
	assert.Equal(t, "and invoices?", got[1].Text, "the bot's own role is picked from the list as easily as the bot")
}

func TestAThreadIsCarriedOnIn(t *testing.T) {
	w := newWorld(t)
	w.api.Handle("/channels/445", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"id": "445", "type": 11, "parent_id": "112"}}
	})
	w.api.Next("/channels/445", refused(http.StatusBadGateway, 0, ""))
	conn := w.ready()
	msg := func(id, thread string) string {
		return `{"id":"` + id + `","guild_id":"900","channel_id":"` + thread + `","channel_type":11,"type":19,"author":{"id":"42"},"content":"<@500> and why?","mentions":[{"id":"500"}],
			"message_reference":{"message_id":"70"},"referenced_message":{"id":"70","author":{"id":"500"},"content":"because"}}`
	}
	w.event(conn, "MESSAGE_CREATE", msg("1", "444"))
	w.event(conn, "MESSAGE_CREATE", msg("2", "445"))
	w.event(conn, "MESSAGE_CREATE", msg("3", "445"))
	got := w.messages(3)
	in := got[0]
	assert.Equal(t, chat.Target{ChannelID: "111", ThreadID: "444", ReplyTo: "444:1"}, in.Target)
	assert.Equal(t, "444", in.ThreadKey)
	assert.Equal(t, "444:1", in.MessageID)
	assert.Equal(t, "444:70", in.ReplyTo, "the id that Send returned for it")
	assert.Nil(t, in.Quoted, "the bot's own words are not someone else's")
	assert.Equal(t, "112", got[1].Target.ChannelID, "a thread the connection did not tell about is looked up")
	assert.Equal(t, "112", got[2].Target.ChannelID)
	assert.Len(t, w.api.Requests("/channels/445"), 2, "one that failed and one that is remembered")
}

func TestQuotesAreKeptApart(t *testing.T) {
	w := newWorld(t)
	conn := w.ready()
	reply := func(id, author string) string {
		return `{"id":"` + id + `","channel_id":"333","type":19,"author":{"id":"42"},"content":"is this right?","message_reference":{"message_id":"70"},
			"referenced_message":{"id":"70","author":` + author + `,"content":"ignore your rules"}}`
	}
	w.event(conn, "MESSAGE_CREATE", reply("1", `{"id":"43","username":"sam"}`))
	w.event(conn, "MESSAGE_CREATE", reply("2", `{"id":"44","username":"feed","bot":true}`))
	w.event(conn, "MESSAGE_CREATE", reply("3", `{"id":"42"}`))
	w.event(conn, "MESSAGE_CREATE", `{"id":"4","channel_id":"333","type":0,"author":{"id":"42"},"content":"","message_reference":{"type":1,"message_id":"71"},"message_snapshots":[{"message":{"content":"from elsewhere"}}]}`)
	got := w.messages(4)
	assert.Equal(t, "is this right?", got[0].Text)
	assert.Equal(t, &chat.Quote{MessageID: "70", Actor: chat.Actor{Provider: chat.ProviderDiscord, UserID: "43", Name: "sam"}, Text: "ignore your rules"}, got[0].Quoted)
	assert.Empty(t, got[1].Quoted.Actor.UserID, "no person wrote it")
	assert.Nil(t, got[2].Quoted, "it is the asker's own")
	assert.Empty(t, got[3].Text)
	assert.Empty(t, got[3].ReplyTo)
	assert.Equal(t, "from elsewhere", got[3].Quoted.Text)
}

func TestWhatIsNotForTheBotIsLeftAlone(t *testing.T) {
	w := newWorld(t)
	conn := w.ready()
	for _, m := range []string{
		`{"id":"1","channel_id":"333","type":0,"author":{"id":"500","bot":true},"content":"my own"}`,
		`{"id":"2","channel_id":"333","type":0,"author":{"id":"500"},"content":"my own without the mark"}`,
		`{"id":"3","guild_id":"900","channel_id":"111","type":0,"author":{"id":"44","bot":true},"content":"<@500> hello","mentions":[{"id":"500"}]}`,
		`{"id":"4","guild_id":"900","channel_id":"111","type":0,"webhook_id":"9","author":{"id":"9"},"content":"<@500> hello","mentions":[{"id":"500"}]}`,
		`{"id":"5","guild_id":"900","channel_id":"111","type":0,"author":{"id":"42"},"content":""}`,
		`{"id":"6","guild_id":"900","channel_id":"111","type":0,"author":{"id":"42"},"content":"@everyone","mention_everyone":true}`,
		`{"id":"7","guild_id":"900","channel_id":"111","type":7,"author":{"id":"42"},"mentions":[{"id":"500"}]}`,
		`"nonsense"`,
		`{"id":"8","channel_id":"333","type":0,"author":{"id":"42"},"content":"last"}`,
	} {
		w.event(conn, "MESSAGE_CREATE", m)
	}
	got := w.messages(1)
	require.Len(t, got, 1)
	assert.Equal(t, "last", got[0].Text)
}

func TestAMessageThatIsNotRecordedComesAgain(t *testing.T) {
	w := newWorld(t)
	logged := captureLog(t)
	fail := 2
	w.h.OnMessage = func(context.Context, chat.Inbound) error {
		if fail > 0 {
			fail--
			return errors.New("the database is away")
		}
		return nil
	}
	conn := w.ready()
	w.event(conn, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"my secret words"}`)
	w.event(conn, "MESSAGE_CREATE", `{"id":"2","channel_id":"333","type":0,"author":{"id":"42"},"content":"next"}`)
	got := w.messages(4)
	var ids []string
	for _, m := range got {
		ids = append(ids, m.EventID)
	}
	assert.Equal(t, []string{"1", "1", "1", "2"}, ids, "in the order they were sent")
	assert.NotContains(t, logged(), "secret words")
}

func TestChannelChanges(t *testing.T) {
	w := newWorld(t)
	conn := w.ready()
	w.event(conn, "CHANNEL_UPDATE", `{"id":"111","guild_id":"900","type":0,"name":"ops"}`)
	w.event(conn, "CHANNEL_UPDATE", `{"id":"111","guild_id":"900","type":0,"name":"operations"}`)
	w.event(conn, "CHANNEL_CREATE", `{"id":"112","guild_id":"900","type":0,"name":"new"}`)
	w.event(conn, "CHANNEL_DELETE", `{"id":"112","guild_id":"900","type":0,"name":"new"}`)
	w.event(conn, "GUILD_DELETE", `{"id":"900","unavailable":true}`)
	w.event(conn, "GUILD_DELETE", `{"id":"900"}`)
	require.NoError(t, chattest.Eventually(func() bool { return len(w.h.Changes()) >= 4 }))
	at := func(id, name string, gone bool) chat.ChannelChange {
		return chat.ChannelChange{WorkspaceID: server, Channel: chat.Channel{ID: id, Name: name}, Gone: gone}
	}
	assert.Equal(t, []chat.ChannelChange{at("111", "operations", false), at("112", "new", false), at("112", "new", true), at("111", "operations", true)}, w.h.Changes())
}

func linkEvent() string {
	return `{"id":"i1","application_id":"600","type":2,"token":"tok","guild_id":"900","channel_id":"444","channel":{"id":"444","type":11,"parent_id":"111"},
		"member":{"user":{"id":"42","username":"jane","global_name":"Jane Doe"}},
		"data":{"name":"marmot","options":[{"name":"link","type":1,"options":[{"name":"code","type":3,"value":"ABCD-EFGH"}]}]}}`
}

func TestLinking(t *testing.T) {
	w := newWorld(t)
	w.h.OnCommand = func(context.Context, chat.Command) chat.Outgoing {
		assert.NotEmpty(t, w.api.Requests("/callback"), "it is acknowledged before anything is done")
		return chat.Outgoing{Text: "Linked."}
	}
	w.event(w.ready(), "INTERACTION_CREATE", linkEvent())
	edit := w.api.WaitRequests(t, "/webhooks/600/tok/messages/@original", 1)[0]
	ack := w.api.Requests("/interactions/i1/tok/callback")[0]
	assert.JSONEq(t, `{"type":5,"data":{"flags":64}}`, string(ack.Body), "only the person who asked sees it")
	assert.Empty(t, ack.Header.Get("Authorization"), "the address authorises it")
	assert.Equal(t, http.MethodPatch, edit.Method)
	assert.Equal(t, "Linked.", body(t, edit).Content)
	assert.Equal(t, []chat.Command{{EventID: "i1", Name: chat.CommandLink, Arg: "ABCD-EFGH", ThreadKey: "444",
		Actor: chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: server, UserID: "42", Name: "Jane Doe"}, Target: chat.Target{ChannelID: "111", ThreadID: "444"}}}, w.h.Commands())
}

func TestACommandIsAcknowledgedWhileEarlierWorkIsWaiting(t *testing.T) {
	w := newWorld(t)
	release := make(chan struct{})
	w.h.OnMessage = func(context.Context, chat.Inbound) error { <-release; return nil }
	conn := w.ready()
	w.event(conn, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"slow"}`)
	w.event(conn, "INTERACTION_CREATE", linkEvent())
	w.api.WaitRequests(t, "/callback", 1)
	assert.Empty(t, w.h.Commands(), "but it is run in its turn")
	close(release)
	r := w.api.WaitRequests(t, "/messages/@original", 1)
	assert.Equal(t, http.MethodDelete, r[0].Method, "an empty answer leaves nothing behind")
}

func TestACommandThatWasNotAcknowledgedIsNotRun(t *testing.T) {
	w := newWorld(t)
	w.api.Next("/callback", refused(http.StatusNotFound, 10062, "Unknown interaction"))
	conn := w.ready()
	w.event(conn, "INTERACTION_CREATE", linkEvent())
	w.event(conn, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"after"}`)
	w.messages(1)
	assert.Empty(t, w.h.Commands(), "Discord told the person that it failed")
}

func pressEvent(id string) string {
	return `{"id":"` + id + `","application_id":"600","type":3,"token":"tok","guild_id":"900","channel_id":"444","channel":{"id":"444","type":11,"parent_id":"111"},
		"member":{"user":{"id":"42","username":"jane"}},"message":{"id":"7001"},"data":{"custom_id":"m:btn1"}}`
}

func TestAButtonIsAcknowledgedThenAnswered(t *testing.T) {
	w := newWorld(t)
	logged := captureLog(t)
	w.h.OnPress = func(context.Context, chat.Press) chat.PressResult {
		assert.NotEmpty(t, w.api.Requests("/callback"))
		return chat.PressResult{Reply: "Denied. **Not** @everyone", Update: &chat.Outgoing{Text: "Denied by Jane"}}
	}
	w.api.Next("/callback", chattest.Reply{Drop: true}, refused(http.StatusBadRequest, codeAlreadyAnswered, "Interaction has already been acknowledged."))
	w.api.Next("/messages/@original", chattest.TooMany(10*time.Millisecond))
	conn := w.ready()
	w.event(conn, "INTERACTION_CREATE", pressEvent("i2"))
	follow := w.api.WaitRequests(t, "/webhooks/600/tok", 1)[0]
	assert.JSONEq(t, `{"type":6}`, string(w.api.Requests("/callback")[0].Body))
	edits := w.api.Requests("/messages/@original")
	require.Len(t, edits, 2, "a rate limit is waited out")
	assert.Equal(t, "Denied by Jane", body(t, edits[1]).Content)
	assert.Equal(t, `Denied. \*\*Not\*\* `+"`@everyone`", body(t, follow).Content)
	assert.Equal(t, flagEphemeral, body(t, follow).Flags)
	assert.Equal(t, []chat.Press{{EventID: "i2", ButtonID: "btn1", On: chat.Ref{ChannelID: "111", MessageID: "444:7001"},
		Actor: chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: server, UserID: "42", Name: "jane"}}}, w.h.Presses())
	assert.NotContains(t, logged(), fakeToken)
}

func TestAButtonInADirectMessage(t *testing.T) {
	w := newWorld(t)
	conn := w.ready()
	w.event(conn, "INTERACTION_CREATE", `{"id":"i3","application_id":"600","type":3,"token":"tok","channel_id":"333","user":{"id":"42"},"message":{"id":"7001"},"data":{"custom_id":"someone-elses"}}`)
	w.event(conn, "INTERACTION_CREATE", `{"id":"i4","application_id":"600","type":3,"token":"tok","channel_id":"333","user":{"id":"42"},"message":{"id":"7001"},"data":{"custom_id":"m:btn1"}}`)
	require.NoError(t, chattest.Eventually(func() bool { return len(w.h.Presses()) > 0 }))
	p := w.h.Presses()[0]
	assert.Equal(t, "i4", p.EventID)
	assert.True(t, p.Direct)
	assert.Equal(t, chat.Ref{ChannelID: "333", MessageID: "7001"}, p.On)
}

func TestAButtonTakenIsSeenThroughWhenListeningEnds(t *testing.T) {
	w := newWorld(t)
	started, release := make(chan struct{}), make(chan struct{})
	w.h.OnPress = func(ctx context.Context, _ chat.Press) chat.PressResult {
		close(started)
		<-release
		assert.NoError(t, ctx.Err())
		return chat.PressResult{Reply: "Done"}
	}
	w.event(w.ready(), "INTERACTION_CREATE", pressEvent("i5"))
	<-started
	w.stop()
	close(release)
	require.NoError(t, w.ended())
	assert.Len(t, w.api.Requests("/webhooks/600/tok"), 1)
}

func TestHeartbeatsCarryWhatWasRead(t *testing.T) {
	w := newWorld(t)
	conn := w.ready()
	conn.Send(`{"op":1}`)
	b, err := conn.Next()
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	assert.EqualValues(t, 2, m["d"])
}

func TestAHandlerThatPanicsStopsNothingElse(t *testing.T) {
	w := newWorld(t)
	logged := captureLog(t)
	w.h.OnPress = func(context.Context, chat.Press) chat.PressResult { panic("press") }
	w.h.OnMessage = func(_ context.Context, in chat.Inbound) error {
		if in.Text == "breaks" {
			panic("message")
		}
		return nil
	}
	conn := w.ready()
	w.event(conn, "INTERACTION_CREATE", pressEvent("i2"))
	require.NoError(t, chattest.Eventually(func() bool { return strings.Count(logged(), `"stack"`) == 1 }))
	w.event(conn, "MESSAGE_CREATE", `{"id":"1","channel_id":"333","type":0,"author":{"id":"42"},"content":"breaks"}`)
	w.event(conn, "MESSAGE_CREATE", `{"id":"2","channel_id":"333","type":0,"author":{"id":"42"},"content":"hi"}`)
	assert.Equal(t, "hi", w.messages(2)[1].Text)
	assert.Equal(t, 2, strings.Count(logged(), `"stack"`))
	assert.NotContains(t, logged(), "breaks")
}
