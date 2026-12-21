package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	testToken = "discord-test-bot-token-never-logged"
	guildID   = "100000000000000001"
	origin    = "task_run:3f2a7c1e-0000-4000-8000-000000000001"
	botID     = "400000000000000001"
)

// fakeDiscord answers the REST calls the plugin makes, from one server with
// a few channels. It records every request so tests can tell what was read.
type fakeDiscord struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	channels []map[string]any
	paths    []string
	posted   []map[string]any
	deleted  []string
	// messages are what GET on a message answers; absent is 403, as for a
	// bot without Read Message History.
	messages map[string]map[string]any
	// limited answers the next n requests 429.
	limited int
	nextID  int
	// everyone is the @everyone role's permissions, Discord's default set (which includes VIEW_CHANNEL) unless a test changes it.
	everyone string
	// feed is the channel history the trigger polls, by channel id, oldest first.
	feed map[string][]map[string]any
	// queries are the history reads' queries, in order.
	queries []string
}

func newFake(t *testing.T) *fakeDiscord {
	f := &fakeDiscord{t: t, messages: map[string]map[string]any{}, nextID: 900000000000000000, everyone: "1071698660929"}
	f.channels = []map[string]any{
		{"id": "200000000000000001", "type": 4, "name": "Business", "position": 0},
		{"id": "200000000000000002", "type": 0, "name": "sales", "topic": "Sales\nfigures", "position": 1, "parent_id": "200000000000000001"},
		{"id": "200000000000000003", "type": 0, "name": "leadership", "position": 2, "permission_overwrites": []any{
			map[string]any{"id": guildID, "type": 0, "allow": "0", "deny": "1024"},
		}},
		{"id": "200000000000000004", "type": 2, "name": "voice", "position": 3},
		{"id": "200000000000000005", "type": 15, "name": "ideas", "position": 4},
		{"id": "200000000000000006", "type": 0, "name": "off-topic", "position": 5},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDiscord) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bot "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"401: Unauthorized","code":0}`)
		return
	}
	if f.limited > 0 {
		f.limited--
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"You are being rate limited.","retry_after":0.01}`)
		return
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "guilds":
		assert.Equal(f.t, "true", r.URL.Query().Get("with_counts"))
		reply(map[string]any{"id": guildID, "name": "Acme", "description": "Acme's server", "approximate_member_count": 42, "preferred_locale": "en-GB",
			"roles": []any{map[string]any{"id": guildID, "name": "@everyone", "permissions": f.everyone}, map[string]any{"id": "100000000000000099", "name": "staff", "permissions": "1024"}}})
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "guilds" && parts[2] == "channels":
		reply(f.channels)
	case r.Method == "POST" && len(parts) == 3 && parts[2] == "messages":
		var body map[string]any
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		body["_channel"] = parts[1]
		f.posted = append(f.posted, body)
		f.nextID++
		reply(map[string]any{"id": jsonID(f.nextID), "channel_id": parts[1]})
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "channels":
		for _, ch := range f.channels {
			if ch["id"] == parts[1] {
				out := map[string]any{"guild_id": guildID}
				for k, v := range ch {
					out[k] = v
				}
				reply(out)
				return
			}
		}
		if parts[1] == "300000000000000001" {
			reply(map[string]any{"id": parts[1], "type": 1})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "users" && parts[1] == "@me":
		reply(map[string]any{"id": botID, "username": "marmot", "bot": true})
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "channels" && parts[2] == "messages":
		f.serveFeed(parts[1], r.URL.Query(), reply)
	case r.Method == "GET" && len(parts) == 4 && parts[2] == "messages":
		if m, ok := f.messages[parts[3]]; ok {
			reply(m)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"Missing Access","code":50001}`)
	case r.Method == "DELETE" && len(parts) == 4 && parts[2] == "messages":
		f.deleted = append(f.deleted, parts[1]+"/"+parts[3])
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveFeed answers the trigger's history reads: messages after the after id, newest first, at most limit.
func (f *fakeDiscord) serveFeed(channelID string, q url.Values, reply func(any)) {
	f.queries = append(f.queries, q.Encode())
	limit, _ := strconv.Atoi(q.Get("limit"))
	after, _ := strconv.ParseUint(q.Get("after"), 10, 64)
	out := []any{}
	list := f.feed[channelID]
	for i := len(list) - 1; i >= 0 && len(out) < limit; i-- {
		id, _ := strconv.ParseUint(list[i]["id"].(string), 10, 64)
		if id > after {
			out = append(out, list[i])
		}
	}
	reply(out)
}

func (f *fakeDiscord) say(channelID string, m map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.feed == nil {
		f.feed = map[string][]map[string]any{}
	}
	m["channel_id"] = channelID
	if _, ok := m["type"]; !ok {
		m["type"] = 0
	}
	f.feed[channelID] = append(f.feed[channelID], m)
}

func jsonID(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (f *fakeDiscord) source() *Source { return &Source{api: f.srv.URL} }

// config is a pipeline's config, with a runner's tools.channels that allows every channel, so the pipeline's own filters are what a test sees.
func config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"token": testToken, "guild_id": guildID, "tools": map[string]any{"channels": []any{"*"}}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func byName(assets []pluginsdk.Asset) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range assets {
		out[*a.Name] = a
	}
	return out
}

func TestDiscoverCataloguesTheServerAndPublicChannelsWithoutReadingMessages(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), config(nil))
	require.NoError(t, err)

	assets := byName(result.Assets)
	require.Len(t, assets, 4, "the server, #sales, #ideas and #off-topic: not the voice channel, the category or the private channel")
	server := assets["Acme"]
	assert.Equal(t, serverType, server.Type)
	assert.Equal(t, 42, server.Metadata["member_count"])
	sales := assets["#sales"]
	assert.Equal(t, channelType, sales.Type)
	assert.Equal(t, "Sales figures", sales.Metadata["topic"], "a topic is kept on one line")
	assert.Equal(t, "Business", sales.Metadata["category"])
	assert.Equal(t, false, sales.Metadata["private"])
	assert.Equal(t, "forum", assets["#ideas"].Metadata["channel_type"])
	assert.Len(t, result.Lineage, 3)
	for _, p := range f.paths {
		assert.NotContains(t, p, "/messages", "discovery never reads a message")
	}
}

func TestDiscoverAppliesChannelFiltersAndPrivateChannelsOnlyWhenAsked(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), config(map[string]any{
		"include_private": true, "include_channels": []any{"#sales", "lead*", "off-*"}, "exclude_channels": []any{"off-topic"},
	}))
	require.NoError(t, err)
	assets := byName(result.Assets)
	assert.Contains(t, assets, "#sales")
	assert.Contains(t, assets, "#leadership")
	assert.Equal(t, true, assets["#leadership"].Metadata["private"])
	assert.NotContains(t, assets, "#off-topic")
	assert.NotContains(t, assets, "#ideas")
}

// TestDiscoverReadsTheEveryoneRolesPermissions follows Discord's permission order for a member with only @everyone: the role's own permissions, then the channel's @everyone overwrite deny, then its allow (https://docs.discord.com/developers/topics/permissions). On a server whose @everyone cannot view channels, only a channel whose overwrite allows it is public.
func TestDiscoverReadsTheEveryoneRolesPermissions(t *testing.T) {
	f := newFake(t)
	f.everyone = "0"
	f.channels = append(f.channels, map[string]any{"id": "200000000000000007", "type": 0, "name": "announcements", "position": 6, "permission_overwrites": []any{
		map[string]any{"id": guildID, "type": 0, "allow": "1024", "deny": "0"},
		map[string]any{"id": "100000000000000099", "type": 0, "allow": "0", "deny": "1024"},
	}})
	result, err := f.source().Discover(context.Background(), config(nil))
	require.NoError(t, err)
	assets := byName(result.Assets)
	assert.Len(t, assets, 2, "the server and #announcements: every other channel is hidden from @everyone")
	assert.Contains(t, assets, "#announcements")
	assert.Equal(t, false, assets["#announcements"].Metadata["private"])

	result, err = f.source().Discover(context.Background(), config(map[string]any{"include_private": true}))
	require.NoError(t, err)
	assets = byName(result.Assets)
	assert.Equal(t, true, assets["#sales"].Metadata["private"])
	assert.Equal(t, true, assets["#leadership"].Metadata["private"])

	_, err = f.source().PlanTool(context.Background(), config(nil), request(toolSendMessage, map[string]any{"channel": "#sales", "text": "hi"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a channel hidden from @everyone is out of scope for the tools too: %v", err)

	f.everyone = "8"
	result, err = f.source().Discover(context.Background(), config(nil))
	require.NoError(t, err)
	assert.Contains(t, byName(result.Assets), "#leadership", "@everyone with Administrator sees every channel whatever its overwrites")
}

func TestDiscoverRetriesARateLimitedRequest(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	_, err := f.source().Discover(context.Background(), config(nil))
	require.NoError(t, err)
}

func TestDiscoverRefusesAConnectionMarmotDidNotExchange(t *testing.T) {
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_0123"})
	require.ErrorIs(t, err, errConnectionNotExchanged)

	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
	require.ErrorContains(t, err, "guild_id")
}

func TestValidateRefusesABadServerIDAndPattern(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"guild_id": "acme"})
	require.Error(t, err)
	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"include_channels": []any{"[sales"}})
	require.Error(t, err)
}

func TestTheManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice", Origin: origin}
}

func codeOf(err error) codes.Code { return status.Code(err) }

func TestPostReportPostsAnEmbedThatPingsNobodyAndCanBeDeleted(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolPostReport, map[string]any{
		"channel": "#Sales", "title": "Sales, 4 December", "body": "Orders are up. @everyone",
		"fields": "Orders: 1,204\n\nRevenue: £48,100\n", "url": "https://marmot.example.com/tasks/1",
	})
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[1], req.Params))

	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "#sales", plan.Target)
	assert.Contains(t, plan.Diff, "Orders: 1,204")
	assert.Empty(t, f.posted, "planning posts nothing")

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	require.Len(t, f.posted, 1)
	posted := f.posted[0]
	assert.Equal(t, "200000000000000002", posted["_channel"])
	assert.Equal(t, map[string]any{"parse": []any{}}, posted["allowed_mentions"])
	embed := posted["embeds"].([]any)[0].(map[string]any)
	assert.Equal(t, "Sales, 4 December", embed["title"])
	assert.Equal(t, "Orders are up. @"+wordJoiner+"everyone", embed["description"], "the mention is broken in the text as well")
	assert.Equal(t, "https://marmot.example.com/tasks/1", embed["url"])
	assert.Len(t, embed["fields"], 2)
	assert.Contains(t, embed["footer"].(map[string]any)["text"], "3f2a7c1e-0000-4000-8000-000000000001")

	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteMessage, result.Undo.Tool)
	undo := request(toolDeleteMessage, result.Undo.Params)
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[2], undo.Params))
	plan, err = s.PlanTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings, "an unreadable message cannot be posted again")
	undo.Precondition = plan.Precondition
	result, err = s.ExecuteTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"200000000000000002/" + undo.StringParam("message_id")}, f.deleted)
	assert.Nil(t, result.Undo)
}

func TestSendMessageStampsTheRunAndItsDeleteCanPostItAgain(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "Daily figures are in."})
	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	content := f.posted[0]["content"].(string)
	assert.True(t, strings.HasPrefix(content, "Daily figures are in.\n-# Sent by a Marmot task (run "))

	msgID := result.Undo.StringParam("message_id")
	f.messages[msgID] = map[string]any{"id": msgID, "content": content}
	undo := request(toolDeleteMessage, result.Undo.Params)
	plan, err = s.PlanTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	result, err = s.ExecuteTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	require.NotNil(t, result.Undo)
	assert.Equal(t, map[string]any{"channel": "#sales", "text": "Daily figures are in."}, result.Undo.Params)
}

func TestExecuteRefusesWhenTheChannelChangedAfterThePlan(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "hi"})
	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	f.channels[1]["id"] = "200000000000000099"
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.posted)
}

func TestToolsPostOnlyToChannelsThePipelineKeeps(t *testing.T) {
	f := newFake(t)
	s := f.source()
	for name, tc := range map[string]struct {
		channel string
		config  map[string]any
		code    codes.Code
	}{
		"private":         {"#leadership", nil, codes.PermissionDenied},
		"excluded":        {"#off-topic", map[string]any{"exclude_channels": []any{"off-*"}}, codes.PermissionDenied},
		"not included":    {"#off-topic", map[string]any{"include_channels": []any{"sales"}}, codes.PermissionDenied},
		"forum":           {"#ideas", nil, codes.NotFound},
		"missing":         {"#nowhere", nil, codes.NotFound},
		"voice not posts": {"#voice", nil, codes.NotFound},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.PlanTool(context.Background(), config(tc.config), request(toolSendMessage, map[string]any{"channel": tc.channel, "text": "hi"}))
			assert.Equal(t, tc.code, codeOf(err), "%v", err)
		})
	}
	assert.Empty(t, f.posted)
}

func TestDeleteRefusesAMessageWithoutItsReceiptOrOutsideTheServer(t *testing.T) {
	f := newFake(t)
	s := f.source()
	forged := request(toolDeleteMessage, map[string]any{
		"channel_id": "200000000000000002", "message_id": "900000000000000123", "receipt": strings.Repeat("0", 32),
	})
	_, err := s.PlanTool(context.Background(), config(nil), forged)
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	dm := request(toolDeleteMessage, map[string]any{
		"channel_id": "300000000000000001", "message_id": "900000000000000123",
		"receipt": receipt(testToken, "300000000000000001", "900000000000000123"),
	})
	_, err = s.PlanTool(context.Background(), config(nil), dm)
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	// A receipt made with another bot's token proves nothing here.
	other := request(toolDeleteMessage, map[string]any{
		"channel_id": "200000000000000002", "message_id": "900000000000000123",
		"receipt": receipt("another-bot-token", "200000000000000002", "900000000000000123"),
	})
	_, err = s.PlanTool(context.Background(), config(nil), other)
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Empty(t, f.deleted)
}

func TestReportFieldsMustBeNameValueLines(t *testing.T) {
	f := newFake(t)
	_, err := f.source().PlanTool(context.Background(), config(nil), request(toolPostReport, map[string]any{
		"channel": "#sales", "title": "T", "body": "B", "fields": "Orders 12",
	}))
	assert.Equal(t, codes.InvalidArgument, codeOf(err))

	_, err = parseFields(strings.Repeat("A: 1\n", maxFields+1))
	require.ErrorIs(t, err, ErrBadInput)
}

func TestToolsPostOnlyToChannelsInToolsChannels(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "hi"})
	for name, channels := range map[string]any{
		"unset":       nil,
		"empty":       []any{},
		"another one": []any{"#off-topic", "team-*"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := pluginsdk.RawConfig{"token": testToken, "guild_id": guildID}
			if channels != nil {
				cfg["tools"] = map[string]any{"channels": channels}
			}
			_, err := s.PlanTool(context.Background(), cfg, req)
			assert.Equal(t, codes.PermissionDenied, codeOf(err), "%v", err)
			assert.ErrorContains(t, err, "tools.channels")
		})
	}
	plan, err := s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testToken, "guild_id": guildID, "tools": map[string]any{"channels": []any{"#SALES"}}}, req)
	require.NoError(t, err)
	assert.Equal(t, "#sales", plan.Target)
	assert.Empty(t, f.posted)
}

func TestValidateRefusesABadToolsChannelsEntry(t *testing.T) {
	for _, bad := range []any{" # ", "[sales"} {
		_, err := (&Source{}).Validate(pluginsdk.RawConfig{"token": testToken, "guild_id": guildID, "tools": map[string]any{"channels": []any{bad}}})
		assert.Error(t, err, "%q", bad)
	}
}

func TestSendMessageBreaksMentionsInTheTextAndItsUndoRestoresThem(t *testing.T) {
	f := newFake(t)
	s := f.source()
	text := "Figures are in @everyone, @here and <@123456789012345678>; see https://example.com/@ada"
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": text})
	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	content := f.posted[0]["content"].(string)
	assert.Equal(t, "Figures are in @"+wordJoiner+"everyone, @"+wordJoiner+"here and <@"+wordJoiner+"123456789012345678>; see https://example.com/@ada\n-# Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)", content)
	assert.Equal(t, map[string]any{"parse": []any{}}, f.posted[0]["allowed_mentions"])

	msgID := result.Undo.StringParam("message_id")
	f.messages[msgID] = map[string]any{"id": msgID, "content": content}
	undo := request(toolDeleteMessage, result.Undo.Params)
	plan, err = s.PlanTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	result, err = s.ExecuteTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	require.NotNil(t, result.Undo)
	assert.Equal(t, text, result.Undo.Params["text"])
}

func TestTheTriggerManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

// watch runs message_posted until it has emitted n events or ctx ends.
func watch(t *testing.T, s *Source, cfg pluginsdk.RawConfig, params map[string]any, n int, during func()) ([]pluginsdk.TriggerEvent, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	var got []pluginsdk.TriggerEvent
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(ctx, cfg, triggerMessagePosted, params, func(ev pluginsdk.TriggerEvent) error {
			ev.Trigger = triggerMessagePosted
			checked, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
			assert.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			got = append(got, checked)
			if len(got) == n {
				cancel()
			}
			return nil
		})
	}()
	if during != nil {
		time.Sleep(50 * time.Millisecond)
		during()
	}
	err := <-done
	mu.Lock()
	defer mu.Unlock()
	return got, err
}

const salesID = "200000000000000002"

func TestMessagePostedReportsNewMentionsAndKeywordsOnce(t *testing.T) {
	f := newFake(t)
	s := &Source{api: f.srv.URL, tick: 10 * time.Millisecond}
	ada := map[string]any{"id": "500000000000000001", "username": "ada", "global_name": "Ada Lovelace"}
	f.say(salesID, map[string]any{"id": "900000000000000100", "author": ada, "content": "<@" + botID + "> from before the watch", "mentions": []any{map[string]any{"id": botID}}})
	events, err := watch(t, s, config(nil), map[string]any{"channels": []string{"#sales"}, "keywords": []string{"Outage"}}, 2, func() {
		f.say(salesID, map[string]any{"id": "900000000000000101", "author": map[string]any{"id": botID}, "content": "outage by the bot itself"})
		f.say(salesID, map[string]any{"id": "900000000000000102", "author": ada, "content": "nothing to see"})
		f.say(salesID, map[string]any{"id": "900000000000000103", "author": ada, "content": "hey <@" + botID + ">, the numbers?", "mentions": []any{map[string]any{"id": botID}}})
		f.say(salesID, map[string]any{"id": "900000000000000104", "type": 7, "author": ada, "content": "outage joined"})
		f.say(salesID, map[string]any{"id": "900000000000000105", "type": 19, "author": map[string]any{"id": "500000000000000002", "username": "grace"}, "content": "Is there an OUTAGE?"})
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, conditionMention, events[0].Facts["condition"])
	assert.Equal(t, "Ada Lovelace", events[0].Facts["author"])
	assert.Equal(t, "#sales", events[0].Facts["channel"])
	assert.Equal(t, "hey <@"+botID+">, the numbers?", events[0].Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: "sales", Name: "900000000000000103"}, events[0].Target)
	assert.Equal(t, conditionKeyword, events[1].Facts["condition"])
	assert.Equal(t, "outage", events[1].Facts["keyword"])
	assert.Equal(t, "grace", events[1].Facts["author"])
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	require.NotEmpty(t, f.queries)
	assert.Equal(t, "limit=1", f.queries[0], "the watch starts from the newest message")
	assert.Contains(t, f.queries[1], "after=900000000000000100")
	for _, p := range f.paths {
		assert.False(t, strings.HasPrefix(p, "POST") || strings.HasPrefix(p, "DELETE"), "the trigger only reads: %s", p)
	}
}

func TestMessagePostedCapsTheDetailAndNeedsNoToolsChannels(t *testing.T) {
	f := newFake(t)
	s := &Source{api: f.srv.URL, tick: 10 * time.Millisecond}
	ada := map[string]any{"id": "500000000000000001", "username": "ada"}
	f.say(salesID, map[string]any{"id": "900000000000000100", "author": ada, "content": "budget from before"})
	events, err := watch(t, s, pluginsdk.RawConfig{"token": testToken, "guild_id": guildID}, map[string]any{"channels": []string{"#sales"}, "mentions": false, "keywords": []string{"budget"}}, 1, func() {
		f.say(salesID, map[string]any{"id": "900000000000000101", "author": ada, "content": "budget " + strings.Repeat("é", 600)})
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.LessOrEqual(t, len(events[0].Detail), pluginsdk.MaxTriggerDetail)
	assert.True(t, strings.HasPrefix(events[0].Detail, "budget "))
}

func TestMessagePostedRefusesAChannelThePipelineDoesNotCatalogue(t *testing.T) {
	f := newFake(t)
	_, err := watch(t, f.source(), config(nil), map[string]any{"channels": []string{"#leadership"}}, 1, nil)
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a private channel without include_private")
	_, err = watch(t, f.source(), config(nil), map[string]any{"channels": []string{"#ideas"}}, 1, nil)
	assert.Equal(t, codes.NotFound, codeOf(err), "a forum holds no messages to watch")
	_, err = watch(t, f.source(), config(nil), map[string]any{"channels": []string{"#sales"}, "mentions": false}, 1, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}

func TestSnowflakesRoundTripTheirTime(t *testing.T) {
	at := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	assert.Equal(t, at, snowflakeTime(snowflakeFor(at)))
	assert.Zero(t, snowflakeFor(time.Unix(0, 0)))
}
