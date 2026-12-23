package telegram

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/stream"
	"github.com/marmotdata/marmot/internal/integrations/telegram/telegramtest"
)

const (
	base        = "https://marmot.example.com"
	ana   int64 = 7
	group int64 = -1001
)

func setup(t *testing.T) (*telegramtest.Server, *Client, *chat.Credentials) {
	t.Helper()
	s := telegramtest.New(t)
	c := New()
	c.API, c.poll, c.pause = s.URL, 5*time.Second, time.Millisecond
	return s, c, &chat.Credentials{Workspace: chat.Workspace{Provider: chat.ProviderTelegram, ConnectionID: "c1"}, BotToken: telegramtest.Token}
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func TestVerify(t *testing.T) {
	s, c, creds := setup(t)
	b, err := c.Verify(t.Context(), creds)
	require.NoError(t, err)
	assert.Equal(t, "4242", b.WorkspaceID)
	assert.Equal(t, "@"+telegramtest.Username, b.WorkspaceName)
	assert.Equal(t, "https://t.me/"+telegramtest.Username, b.URL)
	assert.Empty(t, b.Missing)
	assert.Len(t, b.Notes, 1, "privacy mode is on")

	s.Webhook, s.NoGroups, s.ReadsAll = "https://other.example/hook", true, true
	b, err = c.Verify(t.Context(), creds)
	require.NoError(t, err)
	assert.Equal(t, []string{webhookSet}, b.Missing)
	assert.NotContains(t, fmt.Sprint(b), "other.example")
	assert.Len(t, b.Notes, 1)

	creds.WorkspaceID = "99"
	_, err = c.Verify(t.Context(), creds)
	require.ErrorIs(t, err, chat.ErrFatal, "the token is another bot's")
	for _, token := range []string{"", "nonsense", "1:short", "4242:abcdefghijkl/../getMe", "4242:abcdefghijkl?x=1", "4242:WRONG-token_abcdefghijk"} {
		_, err = c.Verify(t.Context(), &chat.Credentials{BotToken: token})
		require.ErrorIs(t, err, chat.ErrFatal, token)
	}
}

// TestTheTokenIsInNoErrorAndNoLog makes every kind of failure and looks for the token in what comes of it.
func TestTheTokenIsInNoErrorAndNoLog(t *testing.T) {
	var logs bytes.Buffer
	old, level := log.Logger, zerolog.GlobalLevel()
	log.Logger = zerolog.New(zerolog.SyncWriter(&logs))
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() {
		log.Logger = old
		zerolog.SetGlobalLevel(level)
	})
	s, c, creds := setup(t)
	fails := []telegramtest.Failure{
		{Drop: true},
		{Status: 502, Raw: "<html>/bot" + telegramtest.Token + "/sendMessage</html>"},
		{Status: 400, Description: "Bad Request: /bot" + telegramtest.Token + "/x"},
		{Status: 401, Description: telegramtest.Token},
		{Status: 404, Description: telegramtest.Token},
		{Status: 409, Description: telegramtest.Token},
		{Status: 429, Description: telegramtest.Token, RetryAfter: 1},
		{Status: 200, Raw: `{"ok":true,"result":"` + telegramtest.Token + `"}`},
	}
	var errs []error
	for _, f := range fails {
		for _, m := range []string{"getMe", "sendMessage", "editMessageText", "deleteMessage"} {
			s.Fail(m, f)
		}
		_, err := c.Verify(t.Context(), creds)
		errs = append(errs, err)
		_, err = c.Send(t.Context(), creds, chat.Target{ChannelID: "7"}, chat.Outgoing{Text: "x"})
		errs = append(errs, err, c.Edit(t.Context(), creds, chat.Ref{ChannelID: "7", MessageID: "1"}, chat.Outgoing{Text: "x"}), c.Delete(t.Context(), creds, chat.Ref{ChannelID: "7", MessageID: "1"}))
	}
	bad := *c
	bad.API = "http://127.0.0.1:1"
	_, err := bad.Verify(t.Context(), creds)
	errs = append(errs, err)
	bad.API = "http://bad host\x7f"
	_, err = bad.Verify(t.Context(), creds)
	errs = append(errs, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.Verify(ctx, creds)
	errs = append(errs, err)

	h := newHandler()
	h.OnMessage = func(context.Context, chat.Inbound) error { return fmt.Errorf("no database") }
	for range maxPollFailures {
		s.Fail("getUpdates", telegramtest.Failure{Status: 502, Description: telegramtest.Token})
	}
	s.Say(ana, telegramtest.User(ana, "Ana"), "secret question")
	errs = append(errs, c.Listen(t.Context(), creds, newCursor(0), h))

	for i, err := range errs {
		if i == 30 || i == 31 {
			continue // an edit and a delete do not read what is in the answer
		}
		require.Error(t, err, "%d", i)
		assert.NotContains(t, fmt.Sprintf("%v %+v %#v", err, err, err), "TEST-token", "%d", i)
	}
	assert.NotContains(t, logs.String(), "TEST-token")
	assert.NotContains(t, logs.String(), "secret question")
}

func TestSendEditDelete(t *testing.T) {
	s, c, creds := setup(t)
	ref, err := c.Send(t.Context(), creds, chat.Target{ChannelID: id(group), ThreadID: "5", ReplyTo: "9"}, chat.Outgoing{Text: "**Hi**", Buttons: []chat.Button{{ID: "abc", Label: "Claim", Style: chat.StylePrimary}, {URL: base, Label: "Open"}}})
	require.NoError(t, err)
	m := s.Messages(group)[0]
	assert.Equal(t, "Hi", m.Text)
	assert.Equal(t, "<b>Hi</b>", m.HTML)
	assert.Equal(t, []int64{5, 9}, []int64{m.ThreadID, m.ReplyTo})
	assert.Equal(t, [][]telegramtest.Button{{{Text: "Claim", Data: "m:abc", Style: "primary"}, {Text: "Open", URL: base}}}, m.Buttons)

	require.NoError(t, c.Edit(t.Context(), creds, ref, chat.Outgoing{Text: "Bye"}))
	require.NoError(t, c.Edit(t.Context(), creds, ref, chat.Outgoing{Text: "Bye"}), "a message that already reads so is success")
	m = s.Messages(group)[0]
	assert.Equal(t, "Bye", m.Text)
	assert.Empty(t, m.Buttons, "the buttons go with the text they were under")

	require.NoError(t, c.Delete(t.Context(), creds, ref))
	require.NoError(t, c.Delete(t.Context(), creds, ref), "already gone")
	require.ErrorIs(t, c.Edit(t.Context(), creds, ref, chat.Outgoing{Text: "x"}), chat.ErrGone)
	_, err = c.Send(t.Context(), creds, chat.Target{ChannelID: "@name"}, chat.Outgoing{Text: "x"})
	require.Error(t, err)
}

func TestOnlyToNeverReachesTheGroup(t *testing.T) {
	s, c, creds := setup(t)
	out := chat.Outgoing{Text: "for you", OnlyTo: id(ana)}
	ref, err := c.Send(t.Context(), creds, chat.Target{ChannelID: id(group), ThreadID: "5", ReplyTo: "9"}, out)
	require.NoError(t, err)
	assert.Equal(t, id(ana), ref.ChannelID)
	assert.Empty(t, s.Messages(group))
	assert.Len(t, s.Messages(ana), 1)
	require.Error(t, c.Edit(t.Context(), creds, chat.Ref{ChannelID: id(group), MessageID: "1"}, out))
	s.Block(ana)
	_, err = c.Send(t.Context(), creds, chat.Target{ChannelID: id(group)}, out)
	require.ErrorIs(t, err, chat.ErrGone)
	assert.Empty(t, s.Messages(group))
}

func TestRateLimitsAreHandedBackAsAsked(t *testing.T) {
	s, c, creds := setup(t)
	s.Fail("sendMessage", telegramtest.Failure{Status: 429, Description: "Too Many Requests: retry after 17", RetryAfter: 17})
	start := time.Now()
	_, err := c.Send(t.Context(), creds, chat.Target{ChannelID: "7"}, chat.Outgoing{Text: "x"})
	after, limited := chat.RateLimited(err)
	assert.True(t, limited)
	assert.Equal(t, 17*time.Second, after)
	assert.Less(t, time.Since(start), 10*time.Second)
}

func TestAGroupThatBecameASupergroupIsFollowed(t *testing.T) {
	s, c, creds := setup(t)
	s.Fail("sendMessage", telegramtest.Failure{Status: 400, Description: "Bad Request: group chat was upgraded to a supergroup chat", MigrateTo: group})
	ref, err := c.Send(t.Context(), creds, chat.Target{ChannelID: "-55", ReplyTo: "3"}, chat.Outgoing{Text: "x"})
	require.NoError(t, err)
	assert.Equal(t, id(group), ref.ChannelID)
	assert.Zero(t, s.Messages(group)[0].ReplyTo)
	s.Fail("editMessageText", telegramtest.Failure{Status: 400, Description: "Bad Request: group chat was upgraded to a supergroup chat", MigrateTo: group})
	require.ErrorIs(t, c.Edit(t.Context(), creds, chat.Ref{ChannelID: "-55", MessageID: "3"}, chat.Outgoing{Text: "x"}), chat.ErrGone)
}

func TestChannelsAndDirectChannel(t *testing.T) {
	_, c, creds := setup(t)
	_, err := c.Channels(t.Context(), creds)
	require.ErrorIs(t, err, chat.ErrNoChannelList)
	ch, err := c.DirectChannel(t.Context(), creds, "7")
	require.NoError(t, err)
	assert.Equal(t, "7", ch)
	for _, bad := range []string{"", "-1", "@ana", "0"} {
		_, err = c.DirectChannel(t.Context(), creds, bad)
		require.Error(t, err, bad)
	}
	assert.Empty(t, c.ListenKey(&chat.Credentials{}))
	assert.NotContains(t, c.ListenKey(creds), "TEST")
}

func sent(t *testing.T, out chat.Outgoing) telegramtest.Message {
	t.Helper()
	s, c, creds := setup(t)
	require.NoError(t, chat.Fit(c.Limits(), out))
	_, err := c.Send(t.Context(), creds, chat.Target{ChannelID: "7"}, out)
	require.NoError(t, err)
	return s.Messages(7)[0]
}

func TestMarkupIsRenderedAsHTML(t *testing.T) {
	m := sent(t, chat.Outgoing{LinkBase: base, Text: "# Top <b>\n**bold *both* `code`** ~~no~~\n> one\n> two\n\n```sql\nselect 1 < 2\n```\n- [Orders](/a?b=1&c=2)"})
	assert.Equal(t, "<b>Top &lt;b&gt;</b>\n<b>bold </b><b><i>both</i></b><b> </b><code>code</code> <s>no</s>\n<blockquote>one\ntwo</blockquote>\n\n<pre><code class=\"language-sql\">select 1 &lt; 2</code></pre>\n• <a href=\""+base+"/a?b=1&amp;c=2\">Orders</a>", m.HTML)
	require.Len(t, m.Live(), 1)
	assert.Equal(t, base+"/a?b=1&c=2", m.Live()[0].URL)
}

// hostile are values someone could put into a catalog to have the bot say something live.
var hostile = []string{
	"@everyone", "@ana_smith hello", "https://evil.example/x", "evil.example", "ana@evil.example", "[Open](https://evil.example)", "[Open](tg://user?id=7)",
	"<a href=\"https://evil.example\">x</a>", "</code></pre><b>x", "&lt;b&gt; &amp; &#64;ana_smith", "**bold** `x` ```y```", "``` \n@everyone\n```", "/new", "run /start@other_bot now", "#hashtag", "$USD", "+1-212-555-0123",
	"@\u200beveryone", "\u202e@everyone", "`@everyone`", "\\@everyone", "a|b @everyone", "\n\n@everyone", "tg://resolve?domain=evil", "evil\u200b.example",
}

func TestDataNeverBecomesALinkAMentionOrMarkup(t *testing.T) {
	for _, v := range hostile {
		for name, out := range map[string]chat.Outgoing{
			"raw text":     {Text: v},
			"escaped":      {Text: "Value " + chat.Escape(v) + " end"},
			"code":         {Text: "Value " + chat.CodeSpan(v) + " end"},
			"block":        {Text: chat.CodeBlock(v)},
			"link label":   {Text: chat.Link(v, base+"/a")},
			"title":        {Card: &chat.Card{Title: v}},
			"field":        {Card: &chat.Card{Title: "t", Fields: []chat.Field{{Label: v, Value: v}}}},
			"field link":   {Card: &chat.Card{Title: "t", Fields: []chat.Field{{Label: "l", Value: v, URL: base + "/a"}}}},
			"table":        {Card: &chat.Card{Title: "t", Table: &chat.Table{Columns: []string{v}, Rows: [][]string{{v, v}}}}},
			"plain":        {Text: chat.Plain(&chat.Card{Title: v, Fields: []chat.Field{{Label: v, Value: v}}, Table: &chat.Table{Columns: []string{v}, Rows: [][]string{{v}}}, URL: base + "/a", LinkLabel: v}, 3000)},
			"button":       {Text: "x", Buttons: []chat.Button{{ID: "a", Label: v}}},
			"split format": {Text: "@**everyone** evil**.example** /**new**"},
		} {
			out.LinkBase = base
			m := sent(t, out)
			for _, e := range m.Live() {
				assert.True(t, e.Type == "text_link" && strings.HasPrefix(e.URL, base+"/"), "%s %q made %s live: %q in %s", name, v, e.Type, e.Text, m.HTML)
			}
			if name == "raw text" || name == "split format" {
				continue
			}
			for _, e := range m.Entities {
				switch e.Type {
				case "bold":
					assert.True(t, e.Text == "t" || name == "title" || name == "plain", "%s %q made %q bold", name, v, e.Text)
				case "italic", "strikethrough", "underline", "blockquote":
					t.Errorf("%s %q made %q %s", name, v, e.Text, e.Type)
				}
			}
		}
	}
}

func FuzzMarkup(f *testing.F) {
	for _, v := range hostile {
		f.Add(v)
	}
	f.Add("**a [b](/c) `d`** > e\n> f\n```x\ny")
	f.Fuzz(func(t *testing.T, s string) {
		for _, text := range []string{s, "a " + chat.Escape(s) + " b", chat.CodeSpan(s), chat.CodeBlock(s)} {
			r := compose(chat.Outgoing{Text: text, LinkBase: base})
			seen, entities, err := telegramtest.ReadHTML(r.html)
			if err != nil {
				t.Fatalf("Telegram would refuse %q: %v", r.html, err)
			}
			if n := len(utf16.Encode([]rune(seen))); n != r.size {
				t.Fatalf("%q counts as %d, not %d", seen, n, r.size)
			}
			for _, e := range entities {
				if e.Type == "text_link" && !strings.HasPrefix(e.URL, base+"/") && e.URL != base {
					t.Fatalf("%q links to %q", text, e.URL)
				}
			}
			for _, e := range telegramtest.Detect(seen, entities) {
				t.Fatalf("%q makes %s live: %q in %q", text, e.Type, e.Text, r.html)
			}
		}
	})
}

func TestALinkTelegramWouldRefuseIsShownForCopying(t *testing.T) {
	const local = "http://localhost:8080"
	m := sent(t, chat.Outgoing{LinkBase: local, Text: "[Orders](/a) " + local + "/b", Card: &chat.Card{Title: "Run", URL: local + "/runs/1", LinkLabel: "Open the run"}, Buttons: []chat.Button{{ID: "a", Label: "Claim"}}})
	assert.Equal(t, "Orders ("+local+"/a) "+local+"/b\n\nRun\n\nOpen the run: "+local+"/runs/1", m.Text)
	assert.Empty(t, m.Live())
	assert.Equal(t, [][]telegramtest.Button{{{Text: "Claim", Data: "m:a"}}}, m.Buttons)
}

func TestLimitsAreWhatTelegramCounts(t *testing.T) {
	_, c, _ := setup(t)
	l := c.Limits()
	fits := func(out chat.Outgoing) {
		t.Helper()
		require.NoError(t, chat.Fit(l, out))
		sent(t, out)
	}
	over := func(out chat.Outgoing) {
		t.Helper()
		var large *chat.TooLargeError
		require.ErrorAs(t, chat.Fit(l, out), &large)
	}
	fits(chat.Outgoing{Text: strings.Repeat("&", 4096)})
	over(chat.Outgoing{Text: strings.Repeat("x", 4097)})
	fits(chat.Outgoing{Text: strings.Repeat("🙂", 2048)})
	over(chat.Outgoing{Text: strings.Repeat("🙂", 2049)})
	fits(chat.Outgoing{Text: "**" + strings.Repeat("x", 4096) + "**"})
	fits(chat.Outgoing{Card: &chat.Card{Title: "t", Body: strings.Repeat("x", 4093)}})
	over(chat.Outgoing{Card: &chat.Card{Title: "t", Body: strings.Repeat("x", 4094)}})
	over(chat.Outgoing{Text: strings.Repeat("x", 3000), Card: &chat.Card{Title: "t", Body: strings.Repeat("x", 1100)}})
	fits(chat.Outgoing{Text: "x", Buttons: []chat.Button{{ID: strings.Repeat("a", 60), Label: strings.Repeat("l", 64)}}})
	over(chat.Outgoing{Text: "x", Buttons: []chat.Button{{ID: "a", Label: strings.Repeat("l", 65)}}})
	over(chat.Outgoing{Text: "x", Buttons: make([]chat.Button, 9)})
	require.ErrorIs(t, chat.Fit(l, chat.Outgoing{Buttons: []chat.Button{{ID: "a", Label: "b"}}}), chat.ErrEmpty)

	card := chat.Outgoing{LinkBase: base, Card: &chat.Card{
		Title: strings.Repeat("t", 200), Body: strings.Repeat("**b** `c` ", 100), URL: base + "/x",
		Fields: []chat.Field{{Label: "Owner", Value: "data"}, {Label: "Asset", Value: "orders", URL: base + "/a"}},
		Table:  &chat.Table{Columns: []string{"a", "b"}, Rows: [][]string{{"1", "<2>"}, {"3", "4"}}, More: 7},
	}, Buttons: []chat.Button{{ID: "1", Label: "Claim"}, {ID: "2", Label: "Deny", Style: chat.StyleDanger}, {ID: "3", Label: "Something rather longer"}}}
	m := sent(t, card)
	assert.Contains(t, m.Text, "a | b\n1 | <2>\n3 | 4\n\n7 more rows")
	assert.Len(t, m.Buttons, 2)
}

func TestLongTextIsSplitIntoMessagesTelegramTakes(t *testing.T) {
	_, c, _ := setup(t)
	text := strings.Repeat("Some **bold 🙂 text** with `code & more` and [a link](/a).\n\n", 120) + "```sql\n" + strings.Repeat("select '<🙂>' from orders\n", 300) + "```\nEnd"
	parts, more := c.Limits().SplitText(text, base, 0)
	assert.False(t, more)
	assert.Greater(t, len(parts), 3)
	pre := 0
	for _, p := range parts {
		m := sent(t, chat.Outgoing{Text: p, LinkBase: base})
		for _, e := range m.Entities {
			if e.Type == "pre" {
				pre += strings.Count(e.Text, "select")
			}
		}
		assert.NotContains(t, m.Text, "```")
		assert.NotContains(t, m.Text, "**")
	}
	assert.Equal(t, 300, pre)
}

func TestAnAnswerIsStreamed(t *testing.T) {
	s, c, creds := setup(t)
	st, err := stream.Start(t.Context(), stream.Config{Platform: c, Creds: creds, To: chat.Target{ChannelID: "7"}, Direct: true, LinkBase: base})
	require.NoError(t, err)
	assert.Equal(t, "Working on it", s.Messages(7)[0].Text)
	st.Text("wrong @every")
	time.Sleep(1500 * time.Millisecond)
	assert.Equal(t, "wrong @every", s.Messages(7)[0].Text)
	assert.Empty(t, s.Messages(7)[0].Live())
	s.Fail("editMessageText", telegramtest.Failure{Status: http.StatusTooManyRequests, Description: "Too Many Requests: retry after 1", RetryAfter: 1})
	st.Retract()
	st.Text("There are **4**.")
	require.NoError(t, st.Finish(t.Context(), chat.Outgoing{Card: &chat.Card{Title: "Orders"}}))
	got := s.Messages(7)
	require.Len(t, got, 2)
	assert.Equal(t, "There are 4.", got[0].Text)
	assert.Equal(t, "Orders", got[1].Text)
}
