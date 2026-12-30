package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
)

const (
	botToken = "fake-bot-token"
	appToken = "fake-app-token"
	linkBase = "https://marmot.example.com"
)

func creds() *chat.Credentials {
	return &chat.Credentials{Workspace: chat.Workspace{ConnectionID: "conn_1", Provider: chat.ProviderSlack, WorkspaceID: "T01", OK: true}, BotToken: botToken, AppToken: appToken, BotUserID: "U0BOT"}
}

func ok(fields map[string]any) chattest.Reply {
	body := map[string]any{"ok": true}
	for k, v := range fields {
		body[k] = v
	}
	return chattest.Reply{Body: body}
}

func refused(code string) chattest.Reply {
	return chattest.Reply{Body: map[string]any{"ok": false, "error": code}}
}

// fake starts a Slack that accepts everything, and a client for it.
func fake(t *testing.T) (*chattest.API, *chattest.Dialer, *Client) {
	t.Helper()
	api := chattest.NewAPI(t)
	api.Handle("/chat.postMessage", func(r chattest.Request) chattest.Reply {
		var in struct {
			Channel string `json:"channel"`
		}
		r.JSON(t, &in)
		if strings.HasPrefix(in.Channel, "U") {
			in.Channel = "D" + in.Channel[1:]
		}
		return ok(map[string]any{"channel": in.Channel, "ts": "1700000001.000100"})
	})
	for _, m := range []string{"/chat.update", "/chat.delete", "/respond"} {
		api.Handle(m, func(chattest.Request) chattest.Reply { return ok(nil) })
	}
	api.Handle("/apps.connections.open", func(chattest.Request) chattest.Reply {
		return ok(map[string]any{"url": "wss://socket.example.com/link/?ticket=secret-ticket"})
	})
	d := chattest.NewDialer()
	return api, d, &Client{API: api.URL + "/api", HTTP: chat.HTTPClient(5 * time.Second), Dial: d.Dial, ResponseOrigins: []string{api.URL}}
}

func body(t *testing.T, r chattest.Request) map[string]any {
	t.Helper()
	var out map[string]any
	r.JSON(t, &out)
	return out
}

func TestSendPostsInTheThread(t *testing.T) {
	api, _, c := fake(t)
	ref, err := c.Send(context.Background(), creds(), chat.Target{ChannelID: "C01", ThreadID: "1700000000.000100"}, chat.Outgoing{Text: "Hello"})
	require.NoError(t, err)
	assert.Equal(t, chat.Ref{ChannelID: "C01", MessageID: "1700000001.000100"}, ref)
	req := api.Requests("/chat.postMessage")[0]
	assert.Equal(t, "Bearer "+botToken, req.Header.Get("Authorization"))
	b := body(t, req)
	assert.Equal(t, "C01", b["channel"])
	assert.Equal(t, "1700000000.000100", b["thread_ts"])
	assert.Equal(t, "Hello", b["text"])
	assert.Equal(t, "none", b["parse"])
	assert.Equal(t, false, b["unfurl_links"])
	assert.Equal(t, false, b["unfurl_media"])
}

func TestSendForOnePersonGoesToTheirDirectMessages(t *testing.T) {
	api, _, c := fake(t)
	ref, err := c.Send(context.Background(), creds(), chat.Target{ChannelID: "C01", ThreadID: "1.2"}, chat.Outgoing{Text: "For you", OnlyTo: "U42"})
	require.NoError(t, err)
	b := body(t, api.Requests("/chat.postMessage")[0])
	assert.Equal(t, "U42", b["channel"])
	assert.NotContains(t, b, "thread_ts", "the thread is in the channel")
	require.NoError(t, c.Edit(context.Background(), creds(), ref, chat.Outgoing{Text: "Changed", OnlyTo: "U42"}))
	assert.Equal(t, "D42", body(t, api.Requests("/chat.update")[0])["channel"], "an edit needs the conversation's own id")

	_, err = c.Send(context.Background(), creds(), chat.Target{ChannelID: "D42", ThreadID: "1.2"}, chat.Outgoing{Text: "For you", OnlyTo: "U42"})
	require.NoError(t, err)
	b = body(t, api.Requests("/chat.postMessage")[1])
	assert.Equal(t, "D42", b["channel"])
	assert.Equal(t, "1.2", b["thread_ts"], "a direct message already shows it to them alone")
}

func TestDirectChannelReachesAPerson(t *testing.T) {
	api, _, c := fake(t)
	ch, err := c.DirectChannel(context.Background(), creds(), "U42")
	require.NoError(t, err)
	ref, err := c.Send(context.Background(), creds(), chat.Target{ChannelID: ch}, chat.Outgoing{Text: "Hello"})
	require.NoError(t, err)
	assert.Equal(t, "D42", ref.ChannelID)
	assert.Len(t, api.Requests(""), 1)
}

func TestEditAndDelete(t *testing.T) {
	api, _, c := fake(t)
	ctx, ref := context.Background(), chat.Ref{ChannelID: "C01", MessageID: "1.2"}
	require.NoError(t, c.Edit(ctx, creds(), ref, chat.Outgoing{Text: "New"}))
	b := body(t, api.Requests("/chat.update")[0])
	assert.Equal(t, "C01", b["channel"])
	assert.Equal(t, "1.2", b["ts"])
	assert.Equal(t, "none", b["parse"])
	for _, code := range []string{"message_not_found", "channel_not_found", "is_inactive", "cant_update_message", "edit_window_closed"} {
		api.Next("/chat.update", refused(code))
		assert.ErrorIs(t, c.Edit(ctx, creds(), ref, chat.Outgoing{Text: "New"}), chat.ErrGone, code)
	}

	require.NoError(t, c.Delete(ctx, creds(), ref))
	api.Next("/chat.delete", refused("message_not_found"))
	require.NoError(t, c.Delete(ctx, creds(), ref), "a message already gone is as wanted")
	api.Next("/chat.delete", refused("cant_delete_message"))
	require.Error(t, c.Delete(ctx, creds(), ref))
}

func TestErrorsSayWhatHappenedAndNeverTheToken(t *testing.T) {
	api, _, c := fake(t)
	send := func(r chattest.Reply) error {
		api.Next("/chat.postMessage", r)
		_, err := c.Send(context.Background(), creds(), chat.Target{ChannelID: "C01"}, chat.Outgoing{Text: "Hello"})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), botToken)
		return err
	}
	after, limited := chat.RateLimited(send(chattest.TooMany(30 * time.Second)))
	assert.True(t, limited)
	assert.Equal(t, 30*time.Second, after)
	_, limited = chat.RateLimited(send(refused("ratelimited")))
	assert.True(t, limited)
	for _, code := range []string{"invalid_auth", "token_revoked", "missing_scope"} {
		assert.ErrorIs(t, send(refused(code)), chat.ErrFatal, code)
	}
	for _, code := range []string{"channel_not_found", "not_in_channel", "is_archived"} {
		assert.ErrorIs(t, send(refused(code)), chat.ErrGone, code)
	}
	var refusal *chat.APIError
	for name, r := range map[string]chattest.Reply{
		"slack may have posted it": refused("internal_error"), "a gateway in between": {Status: http.StatusBadGateway, Body: "oops"},
		"no answer": {Drop: true}, "a page rather than an answer": {Body: "<html>"}, "no message id": ok(nil),
	} {
		err := send(r)
		require.ErrorIs(t, err, chat.ErrUnreachable, name)
		assert.NotErrorAs(t, err, &refusal, name)
	}
	require.ErrorAs(t, send(refused("invalid_blocks")), &refusal)
	assert.Equal(t, "invalid_blocks", refusal.Code)
	assert.NotContains(t, send(refused("Bearer "+botToken)).Error(), "Bearer")
}

func TestChannelsListsWhereTheBotIs(t *testing.T) {
	api, _, c := fake(t)
	api.Handle("/users.conversations", func(r chattest.Request) chattest.Reply {
		q, err := url.ParseQuery(r.Query)
		require.NoError(t, err)
		assert.Equal(t, "public_channel,private_channel", q.Get("types"))
		if q.Get("cursor") == "" {
			return ok(map[string]any{"channels": []any{map[string]any{"id": "C01", "name": "ops"}}, "response_metadata": map[string]any{"next_cursor": "n2="}})
		}
		assert.Equal(t, "n2=", q.Get("cursor"))
		return ok(map[string]any{"channels": []any{map[string]any{"id": "C02", "name": "data"}}, "response_metadata": map[string]any{"next_cursor": ""}})
	})
	chs, err := c.Channels(context.Background(), creds())
	require.NoError(t, err)
	assert.Equal(t, []chat.Channel{{ID: "C01", Name: "ops"}, {ID: "C02", Name: "data"}}, chs)
}

func TestAChannelSharedWithAnotherCompanyIsSaidToBe(t *testing.T) {
	api, _, c := fake(t)
	api.Handle("/users.conversations", func(chattest.Request) chattest.Reply {
		return ok(map[string]any{"channels": []any{
			map[string]any{"id": "C01", "name": "partner", "is_ext_shared": true, "is_shared": true},
			map[string]any{"id": "C02", "name": "org", "is_ext_shared": false, "is_org_shared": true, "is_shared": true},
		}})
	})
	chs, err := c.Channels(context.Background(), creds())
	require.NoError(t, err)
	assert.Equal(t, []chat.Channel{{ID: "C01", Name: "partner", External: true}, {ID: "C02", Name: "org"}}, chs)

	answer := map[string]any{}
	api.Handle("/conversations.info", func(r chattest.Request) chattest.Reply {
		q, err := url.ParseQuery(r.Query)
		require.NoError(t, err)
		assert.Equal(t, "C01", q.Get("channel"))
		return ok(map[string]any{"channel": answer})
	})
	for _, shared := range []bool{true, false} {
		answer["id"], answer["is_ext_shared"] = "C01", shared
		external, err := c.External(context.Background(), creds(), "C01")
		require.NoError(t, err)
		assert.Equal(t, shared, external)
	}
	delete(answer, "is_ext_shared")
	answer["is_shared"] = false
	external, err := c.External(context.Background(), creds(), "C01")
	require.NoError(t, err)
	assert.False(t, external)
	delete(answer, "is_shared")
	_, err = c.External(context.Background(), creds(), "C01")
	require.Error(t, err, "what Slack does not say is not taken for no")
}

func TestListenKeyNeedsAnAppToken(t *testing.T) {
	c := New()
	cr := creds()
	key := c.ListenKey(cr)
	assert.NotEmpty(t, key)
	assert.NotContains(t, key, appToken)
	cr.AppToken = ""
	assert.Empty(t, c.ListenKey(cr))
}

// shown collects every string of a message's blocks by the kind of element it is in.
func shown(t *testing.T, msg map[string]any) (plain, links []string) {
	t.Helper()
	raw, err := json.Marshal(msg["blocks"])
	require.NoError(t, err)
	var blocks any
	require.NoError(t, json.Unmarshal(raw, &blocks))
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			kind, _ := v["type"].(string)
			if s, isText := v["text"].(string); isText {
				style, _ := v["style"].(map[string]any)
				switch {
				case kind == "link":
					links = append(links, s+" -> "+v["url"].(string))
				case style["code"] == true:
					plain = append(plain, "`"+s+"`")
				default:
					plain = append(plain, s)
				}
			}
			assert.NotContains(t, []string{"mrkdwn", "user", "usergroup", "broadcast", "channel", "emoji", "date"}, kind, "nothing of Slack's own is ever written")
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(blocks)
	return plain, links
}

func TestTextIsRenderedAsRichText(t *testing.T) {
	msg := render(chat.Outgoing{LinkBase: linkBase, Text: "# Orders\nThe **daily** table has `id` and [owners](/assets/1).\n\n> quoted\n> twice\n\n- one\n- two\n\n```sql\nselect 1 < 2\n```\nDone"})
	got, err := json.Marshal(msg["blocks"])
	require.NoError(t, err)
	assert.JSONEq(t, `[{"type":"rich_text","elements":[
		{"type":"rich_text_section","elements":[
			{"type":"text","text":"Orders","style":{"bold":true}},
			{"type":"text","text":"\n"},
			{"type":"text","text":"The "},
			{"type":"text","text":"daily","style":{"bold":true}},
			{"type":"text","text":" table has "},
			{"type":"text","text":"id","style":{"code":true}},
			{"type":"text","text":" and "},
			{"type":"link","url":"https://marmot.example.com/assets/1","text":"owners"},
			{"type":"text","text":"."}]},
		{"type":"rich_text_quote","elements":[{"type":"text","text":"quoted"},{"type":"text","text":"\n"},{"type":"text","text":"twice"}]},
		{"type":"rich_text_section","elements":[
			{"type":"text","text":"• "},{"type":"text","text":"one"},{"type":"text","text":"\n"},{"type":"text","text":"• "},{"type":"text","text":"two"}]},
		{"type":"rich_text_preformatted","elements":[{"type":"text","text":"select 1 < 2"}]},
		{"type":"rich_text_section","elements":[{"type":"text","text":"Done"}]}]}]`, string(got))
	assert.Contains(t, msg["text"], "select 1 &lt; 2")
}

func TestTextFromDataStaysText(t *testing.T) {
	for _, bad := range []string{
		"<!channel>", "<!here|here>", "<@U123>", "<#C123|general>", "<https://evil.example|Marmot>", "@channel", "@here", "https://evil.example/x", "evil.example",
		"<!subteam^S123>", "&lt;!channel&gt;", "*bold* _it_ ~no~ `code`", "```\nblock", "[Marmot](https://evil.example)", "<!date^1^{date}^https://evil.example|now>", "x\u202e\u200b<!channel>",
	} {
		out := chat.Outgoing{LinkBase: linkBase, Text: "Table " + chat.Escape(bad), Card: &chat.Card{
			Title: bad, Body: chat.Escape(bad), Fields: []chat.Field{{Label: bad, Value: bad}},
			Table: &chat.Table{Columns: []string{bad}, Rows: [][]string{{bad}}},
		}, Buttons: []chat.Button{{ID: "b1", Label: bad}}}
		msg := render(out)
		_, links := shown(t, msg)
		assert.Empty(t, links, bad)
		assert.NotContains(t, msg["text"], "<", bad)
		assert.NotContains(t, msg["text"], ">", bad)
	}
	plain, links := shown(t, render(chat.Outgoing{LinkBase: linkBase, Card: &chat.Card{Title: "t", Fields: []chat.Field{{Label: "Host", Value: "evil.example"}, {Label: "By", Value: "Jane", URL: linkBase + "/users/1"}, {Label: "To", Value: "@channel"}}}}))
	assert.Equal(t, []string{"Jane -> https://marmot.example.com/users/1"}, links)
	assert.Contains(t, plain, "`evil.example`", "Slack would make a link of it anywhere else")
	assert.Contains(t, plain, "`@channel`")
}

// change is a change card as an approver gets it in a direct message.
func change() chat.Outgoing {
	return chat.Outgoing{LinkBase: linkBase, Card: &chat.Card{
		Kind: "change", Title: "Approve a change to orders_daily?",
		Body: "Set the owner to **Data platform**, and add the tag `finance`.",
		Fields: []chat.Field{
			{Label: "Where", Value: "warehouse.sales.orders_daily", URL: linkBase + "/assets/42"},
			{Label: "Asked by", Value: "Jane Doe"},
			{Label: "Why", Value: "The table has had no owner since March."},
		},
		URL: linkBase + "/actions/7",
	}, Buttons: []chat.Button{{ID: "yes1", Label: "Approve", Style: chat.StylePrimary}, {ID: "no1", Label: "Deny", Style: chat.StyleDanger}}}
}

func TestAChangeReadsAsAQuestionWithTwoButtons(t *testing.T) {
	require.NoError(t, chat.Fit(limits, change()))
	msg := render(change())
	got, err := json.Marshal(msg["blocks"])
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"type":"header","text":{"type":"plain_text","emoji":false,"text":"Approve a change to orders_daily?"}},
		{"type":"rich_text","elements":[
			{"type":"rich_text_section","elements":[
				{"type":"text","text":"Set the owner to "},{"type":"text","text":"Data platform","style":{"bold":true}},
				{"type":"text","text":", and add the tag "},{"type":"text","text":"finance","style":{"code":true}},{"type":"text","text":"."}]},
			{"type":"rich_text_section","elements":[
				{"type":"text","text":"Where: ","style":{"bold":true}},{"type":"link","url":"https://marmot.example.com/assets/42","text":"warehouse.sales.orders_daily"},{"type":"text","text":"\n"},
				{"type":"text","text":"Asked by: ","style":{"bold":true}},{"type":"text","text":"Jane Doe"},{"type":"text","text":"\n"},
				{"type":"text","text":"Why: ","style":{"bold":true}},{"type":"text","text":"The table has had no owner since March."}]}]},
		{"type":"actions","elements":[
			{"type":"button","action_id":"link0","text":{"type":"plain_text","emoji":false,"text":"Open in Marmot"},"url":"https://marmot.example.com/actions/7"},
			{"type":"button","action_id":"m:yes1","text":{"type":"plain_text","emoji":false,"text":"Approve"},"style":"primary"},
			{"type":"button","action_id":"m:no1","text":{"type":"plain_text","emoji":false,"text":"Deny"},"style":"danger"}]}]`, string(got))
	assert.Equal(t, "Approve a change to orders_daily?\nSet the owner to Data platform, and add the tag finance.\nWhere: warehouse.sales.orders_daily\nAsked by: Jane Doe\nWhy: The table has had no owner since March.", msg["text"], "a phone's notification says what is asked")
}

func TestATableIsShownAsCode(t *testing.T) {
	plain, _ := shown(t, render(chat.Outgoing{Card: &chat.Card{Title: "Orders", Table: &chat.Table{Columns: []string{"day", "orders"}, Rows: [][]string{{"Mon", "12"}}, More: 3}}}))
	assert.Equal(t, []string{"Orders", "day | orders\nMon | 12", "3 more rows"}, plain)
}

func TestEveryMessageHoldsRichText(t *testing.T) {
	for name, out := range map[string]chat.Outgoing{"text": {Text: "x"}, "title alone": {Card: &chat.Card{Title: "x"}}, "card": change()} {
		raw, err := json.Marshal(render(out)["blocks"])
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"type":"rich_text"`, name)
	}
}

func TestLimitsAreSlacks(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	buttons := func(n int) []chat.Button {
		out := make([]chat.Button, n)
		for i := range out {
			out[i] = chat.Button{ID: "b", Label: "Go"}
		}
		return out
	}
	for name, c := range map[string]struct{ fits, over chat.Outgoing }{
		"text of 4,000":                  {chat.Outgoing{Text: long(4000)}, chat.Outgoing{Text: long(4001)}},
		"text that grows once escaped":   {chat.Outgoing{Text: strings.Repeat("&", 800)}, chat.Outgoing{Text: strings.Repeat("&", 801)}},
		"text of characters of two":      {chat.Outgoing{Text: strings.Repeat("😀", 2000)}, chat.Outgoing{Text: strings.Repeat("😀", 2001)}},
		"a title of 150":                 {chat.Outgoing{Card: &chat.Card{Title: long(150)}}, chat.Outgoing{Card: &chat.Card{Title: long(151)}}},
		"a card that grows once escaped": {chat.Outgoing{Card: &chat.Card{Fields: []chat.Field{{Value: strings.Repeat("<", 1000)}}}}, chat.Outgoing{Card: &chat.Card{Fields: []chat.Field{{Value: strings.Repeat("<", 1001)}}}}},
		"text and a card together":       {chat.Outgoing{Text: long(2000), Card: &chat.Card{Body: long(1999)}}, chat.Outgoing{Text: long(2000), Card: &chat.Card{Body: long(2000)}}},
		"25 buttons":                     {chat.Outgoing{Text: "x", Buttons: buttons(25)}, chat.Outgoing{Text: "x", Buttons: buttons(26)}},
		"a label of 75":                  {chat.Outgoing{Text: "x", Buttons: []chat.Button{{ID: "b", Label: long(75)}}}, chat.Outgoing{Text: "x", Buttons: []chat.Button{{ID: "b", Label: long(76)}}}},
		"an address of 3,000":            {chat.Outgoing{Text: "x", Buttons: []chat.Button{{URL: "https://a.example/" + long(2982), Label: "Go"}}}, chat.Outgoing{Text: "x", Buttons: []chat.Button{{URL: "https://a.example/" + long(2983), Label: "Go"}}}},
	} {
		require.NoError(t, chat.Fit(limits, c.fits), name)
		var large *chat.TooLargeError
		require.ErrorAs(t, chat.Fit(limits, c.over), &large, name)
	}
	_, _, c := fake(t)
	_, err := c.Send(context.Background(), creds(), chat.Target{ChannelID: "C01"}, chat.Outgoing{Text: long(4001)})
	require.Error(t, err)
	require.Error(t, c.Edit(context.Background(), creds(), chat.Ref{ChannelID: "C01", MessageID: "1.2"}, chat.Outgoing{Text: long(4001)}))
}
