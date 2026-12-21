package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	testToken = "xoxb-slack-test-token-never-logged"
	origin    = "task_run:3f2a7c1e-0000-4000-8000-000000000001"
)

// fakeSlack answers the Web API methods the plugin calls, from one
// workspace with a few channels, two pages of them.
type fakeSlack struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	channels []map[string]any
	methods  []string
	queries  []map[string]string
	posted   []map[string]any
	deleted  []string
	// history is what conversations.history answers by ts; nil makes it
	// answer missing_scope, as for an app without channels:history.
	history map[string]map[string]any
	// noPrivateScope answers missing_scope to a listing of private channels.
	noPrivateScope bool
	limited        int
	nextTS         int
	// feed is the channel history the trigger polls, by channel id, oldest first.
	feed map[string][]map[string]any
}

func newFake(t *testing.T) *fakeSlack {
	f := &fakeSlack{t: t, nextTS: 100}
	f.channels = []map[string]any{
		{"id": "C0SALES001", "name": "sales", "is_channel": true, "is_member": true, "num_members": 12, "created": 1700000000,
			"topic": map[string]any{"value": "Daily\nnumbers"}, "purpose": map[string]any{"value": "Sales team"}},
		{"id": "C0RANDOM01", "name": "random", "is_channel": true, "is_member": false, "num_members": 80, "is_general": false},
		{"id": "G0LEADER01", "name": "leadership", "is_group": true, "is_private": true, "is_member": true, "num_members": 4},
		{"id": "C0OLD00001", "name": "old-launch", "is_channel": true, "is_archived": true, "num_members": 0},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	method := strings.TrimPrefix(r.URL.Path, "/")
	f.methods = append(f.methods, method)
	q := map[string]string{}
	for k := range r.URL.Query() {
		q[k] = r.URL.Query().Get(k)
	}
	f.queries = append(f.queries, q)
	reply := func(v map[string]any) {
		if _, ok := v["ok"]; !ok {
			v["ok"] = true
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		reply(map[string]any{"ok": false, "error": "invalid_auth"})
		return
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	switch method {
	case "auth.test":
		reply(map[string]any{"url": "https://acme.slack.com/", "team": "Acme", "team_id": "T0ACME0001", "user_id": "U0MARMOT01", "bot_id": "B0MARMOT01"})
	case "conversations.list":
		assert.NotContains(f.t, q["types"], "im", "direct messages are never listed")
		if strings.Contains(q["types"], "private_channel") && f.noPrivateScope {
			reply(map[string]any{"ok": false, "error": "missing_scope"})
			return
		}
		var out []map[string]any
		for _, ch := range f.channels {
			if ch["is_private"] == true && !strings.Contains(q["types"], "private_channel") {
				continue
			}
			if ch["is_archived"] == true && q["exclude_archived"] == "true" {
				continue
			}
			out = append(out, ch)
		}
		// Two pages, to show the cursor is followed.
		if q["cursor"] == "" && len(out) > 1 {
			reply(map[string]any{"channels": out[:1], "response_metadata": map[string]any{"next_cursor": "page2"}})
			return
		}
		if q["cursor"] == "page2" {
			out = out[1:]
		}
		reply(map[string]any{"channels": out, "response_metadata": map[string]any{"next_cursor": ""}})
	case "chat.postMessage":
		var body map[string]any
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.posted = append(f.posted, body)
		f.nextTS++
		reply(map[string]any{"channel": body["channel"], "ts": "1733300000.000" + jsonNum(f.nextTS)})
	case "conversations.info":
		for _, ch := range f.channels {
			if ch["id"] == q["channel"] {
				reply(map[string]any{"channel": ch})
				return
			}
		}
		reply(map[string]any{"ok": false, "error": "channel_not_found"})
	case "conversations.history":
		if q["latest"] == "" {
			f.serveFeed(q, reply)
			return
		}
		if f.history == nil {
			reply(map[string]any{"ok": false, "error": "missing_scope"})
			return
		}
		var msgs []any
		if m, ok := f.history[q["latest"]]; ok {
			msgs = append(msgs, m)
		}
		reply(map[string]any{"messages": msgs})
	case "chat.delete":
		var body map[string]any
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.deleted = append(f.deleted, body["channel"].(string)+"/"+body["ts"].(string))
		reply(map[string]any{})
	default:
		f.t.Errorf("unexpected method %s", method)
		reply(map[string]any{"ok": false, "error": "unknown_method"})
	}
}

// serveFeed answers the trigger's history reads: messages after oldest, newest first, at most limit.
func (f *fakeSlack) serveFeed(q map[string]string, reply func(map[string]any)) {
	assert.Empty(f.t, q["inclusive"])
	limit := 100
	if q["limit"] == "1" {
		limit = 1
	}
	var out []any
	list := f.feed[q["channel"]]
	for i := len(list) - 1; i >= 0 && len(out) < limit; i-- {
		if q["oldest"] == "" || tsAfter(list[i]["ts"].(string), q["oldest"]) {
			out = append(out, list[i])
		}
	}
	reply(map[string]any{"messages": out, "has_more": false})
}

func (f *fakeSlack) say(channelID string, m map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.feed == nil {
		f.feed = map[string][]map[string]any{}
	}
	if _, ok := m["type"]; !ok {
		m["type"] = "message"
	}
	f.feed[channelID] = append(f.feed[channelID], m)
}

func jsonNum(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (f *fakeSlack) source() *Source { return &Source{api: f.srv.URL, noWait: true} }

// config is a pipeline's config, with a runner's tools.channels that allows every channel, so the pipeline's own filters are what a test sees.
func config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"channels": []any{"*"}}}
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

func TestDiscoverCataloguesTheWorkspaceAndPublicChannelsWithoutReadingMessages(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), config(nil))
	require.NoError(t, err)

	assets := byName(result.Assets)
	require.Len(t, assets, 3, "the workspace, #sales and #random: not the private or archived channel")
	assert.Equal(t, workspaceType, assets["Acme"].Type)
	sales := assets["#sales"]
	assert.Equal(t, channelType, sales.Type)
	assert.Equal(t, "Daily numbers", sales.Metadata["topic"])
	assert.Equal(t, "Sales team", *sales.Description)
	assert.Equal(t, 12, sales.Metadata["member_count"])
	assert.Equal(t, "https://acme.slack.com/archives/C0SALES001", sales.Metadata["url"])
	assert.Len(t, result.Lineage, 2)
	assert.NotContains(t, f.methods, "conversations.history", "discovery never reads a message")
}

func TestDiscoverAppliesFiltersAndIncludesPrivateAndArchivedOnlyWhenAsked(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), config(map[string]any{
		"include_private": true, "skip_archived": false, "exclude_channels": []any{"#rand*"},
	}))
	require.NoError(t, err)
	assets := byName(result.Assets)
	assert.Contains(t, assets, "#leadership")
	assert.Equal(t, true, assets["#leadership"].Metadata["private"])
	assert.Contains(t, assets, "#old-launch")
	assert.NotContains(t, assets, "#random")
}

func TestDiscoverSaysWhichScopePrivateChannelsNeed(t *testing.T) {
	f := newFake(t)
	f.noPrivateScope = true
	_, err := f.source().Discover(context.Background(), config(map[string]any{"include_private": true}))
	require.ErrorContains(t, err, "groups:read")
}

func TestDiscoverRetriesARateLimitedCall(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	_, err := f.source().Discover(context.Background(), config(nil))
	require.NoError(t, err)
}

func TestDiscoverRefusesAConnectionMarmotDidNotExchange(t *testing.T) {
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_0123"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
}

func TestTheManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice", Origin: origin}
}

func TestPostReportPostsBlocksThatMentionNobodyAndCanBeDeleted(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolPostReport, map[string]any{
		"channel": "#sales", "title": "Sales, 4 December",
		"body":   "**Orders are up.** See [the dashboard](https://grafana.example.com/d/1). <!channel> <@U123>",
		"fields": "Orders: 1,204\nRevenue: £48,100", "url": "https://marmot.example.com/tasks/1",
	})
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[1], req.Params))

	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "#sales", plan.Target)
	assert.Contains(t, plan.Diff, "Revenue: £48,100")
	assert.Empty(t, f.posted)

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	require.Len(t, f.posted, 1)
	posted := f.posted[0]
	assert.Equal(t, "C0SALES001", posted["channel"])
	assert.Equal(t, false, posted["unfurl_links"])
	var raw strings.Builder
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	require.NoError(t, enc.Encode(posted["blocks"]))
	blocks := raw.String()
	assert.NotContains(t, blocks, "<!channel>", "a mention is escaped, so it pings nobody")
	assert.NotContains(t, blocks, "<@U123>")
	assert.Contains(t, blocks, "&lt;!channel&gt;")
	assert.Contains(t, blocks, "<https://grafana.example.com/d/1|the dashboard>")
	assert.Contains(t, blocks, "*Orders are up.*")
	assert.Contains(t, blocks, `"type":"header"`)
	assert.Contains(t, blocks, "<https://marmot.example.com/tasks/1|Open link>")
	meta := posted["metadata"].(map[string]any)
	assert.Equal(t, eventType, meta["event_type"])
	assert.Equal(t, origin, meta["event_payload"].(map[string]any)["origin"])

	require.NotNil(t, result.Undo)
	undo := request(toolDeleteMessage, result.Undo.Params)
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[2], undo.Params))
	plan, err = s.PlanTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings, "without history the delete cannot be undone")
	undo.Precondition = plan.Precondition
	result, err = s.ExecuteTool(context.Background(), config(nil), undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"C0SALES001/" + undo.StringParam("message_id")}, f.deleted)
	assert.Nil(t, result.Undo)
}

func TestSendMessageCanBePostedAgainAfterItsDelete(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "Daily figures are in."})
	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config(nil), req)
	require.NoError(t, err)

	ts := result.Undo.StringParam("message_id")
	f.history = map[string]map[string]any{ts: {"ts": ts, "metadata": f.posted[0]["metadata"]}}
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
	f.channels[0]["id"] = "C0SALES999"
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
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
		"private not included": {"#leadership", nil, codes.NotFound},
		"private excluded":     {"#leadership", map[string]any{"include_private": true, "exclude_channels": []any{"lead*"}}, codes.PermissionDenied},
		"archived":             {"#old-launch", nil, codes.PermissionDenied},
		"not included":         {"#random", map[string]any{"include_channels": []any{"sales"}}, codes.PermissionDenied},
		"missing":              {"#nowhere", nil, codes.NotFound},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.PlanTool(context.Background(), config(tc.config), request(toolSendMessage, map[string]any{"channel": tc.channel, "text": "hi"}))
			assert.Equal(t, tc.code, status.Code(err), "%v", err)
		})
	}
	assert.Empty(t, f.posted)
}

func TestPlanWarnsWhenTheAppIsNotInTheChannel(t *testing.T) {
	f := newFake(t)
	plan, err := f.source().PlanTool(context.Background(), config(nil), request(toolSendMessage, map[string]any{"channel": "#random", "text": "hi"}))
	require.NoError(t, err)
	assert.Contains(t, strings.Join(plan.Warnings, " "), "invite it")
}

func TestDeleteRefusesAMessageWithoutItsReceiptOrInADirectMessage(t *testing.T) {
	f := newFake(t)
	s := f.source()
	forged := request(toolDeleteMessage, map[string]any{"channel_id": "C0SALES001", "message_id": "1733300000.000101", "receipt": strings.Repeat("0", 32)})
	_, err := s.PlanTool(context.Background(), config(nil), forged)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	other := request(toolDeleteMessage, map[string]any{
		"channel_id": "C0SALES001", "message_id": "1733300000.000101", "receipt": receipt("xoxb-another-app", "C0SALES001", "1733300000.000101"),
	})
	_, err = s.PlanTool(context.Background(), config(nil), other)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	dm := map[string]any{"channel_id": "D0ALICE001", "message_id": "1733300000.000101", "receipt": receipt(testToken, "D0ALICE001", "1733300000.000101")}
	require.Error(t, pluginsdk.ValidateParams(ToolSpecs()[2], dm), "a direct message's id never passes the manifest")
	f.channels = append(f.channels, map[string]any{"id": "C0MPIM0001", "is_mpim": true})
	mpim := request(toolDeleteMessage, map[string]any{"channel_id": "C0MPIM0001", "message_id": "1733300000.000101", "receipt": receipt(testToken, "C0MPIM0001", "1733300000.000101")})
	_, err = s.PlanTool(context.Background(), config(nil), mpim)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.deleted)
}

func TestReportFieldsAreGroupedTenToASection(t *testing.T) {
	f := newFake(t)
	var lines []string
	for i := range 23 {
		lines = append(lines, "Figure "+jsonNum(i)+": "+jsonNum(i*10))
	}
	e := &engine{config: &Config{}, token: testToken, c: f.source().client(testToken), origin: origin}
	msg, _, err := e.render(request(toolPostReport, map[string]any{"channel": "#sales", "title": "T", "body": "B", "fields": strings.Join(lines, "\n")}), "C0SALES001")
	require.NoError(t, err)
	var counts []int
	for _, b := range msg["blocks"].([]any) {
		if fields, ok := b.(map[string]any)["fields"].([]any); ok {
			counts = append(counts, len(fields))
		}
	}
	assert.Equal(t, []int{10, 10, 3}, counts)

	_, _, err = e.render(request(toolPostReport, map[string]any{"channel": "#sales", "title": "T", "body": "B", "fields": "no colon"}), "C0SALES001")
	require.ErrorIs(t, err, ErrBadInput)
}

func TestToolsPostOnlyToChannelsInToolsChannels(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "hi"})
	for name, channels := range map[string]any{
		"unset":       nil,
		"empty":       []any{},
		"another one": []any{"#random", "team-*"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := pluginsdk.RawConfig{"token": testToken}
			if channels != nil {
				cfg["tools"] = map[string]any{"channels": channels}
			}
			_, err := s.PlanTool(context.Background(), cfg, req)
			assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
			assert.ErrorContains(t, err, "tools.channels")
		})
	}
	plan, err := s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"channels": []any{"#SALES"}}}, req)
	require.NoError(t, err)
	assert.Equal(t, "#sales", plan.Target)
	assert.Empty(t, f.posted)
}

func TestValidateRefusesABadToolsChannelsEntry(t *testing.T) {
	for _, bad := range []any{" # ", "[sales"} {
		_, err := (&Source{}).Validate(pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"channels": []any{bad}}})
		assert.Error(t, err, "%q", bad)
	}
}

func TestSendMessageBreaksBareMentionsAndStampsTheRun(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "Figures are in @here, @channel and @ada; see https://example.com/@ada or ada@example.com"})
	plan, err := s.PlanTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config(nil), req)
	require.NoError(t, err)
	require.Len(t, f.posted, 1)
	raw, err := json.Marshal(f.posted[0]["blocks"])
	require.NoError(t, err)
	shown := string(raw) + " " + f.posted[0]["text"].(string)
	for _, m := range []string{"@here", "@channel", "@ada;"} {
		assert.NotContains(t, shown, " "+m, m)
	}
	assert.Contains(t, shown, "in @"+wordJoiner+"here, @"+wordJoiner+"channel and @"+wordJoiner+"ada;")
	assert.Contains(t, shown, "https://example.com/@ada", "an @ inside a link is left alone")
	assert.Contains(t, shown, "ada@example.com", "an @ inside an address is left alone")
	assert.Contains(t, shown, "Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)")
	meta := f.posted[0]["metadata"].(map[string]any)["event_payload"].(map[string]any)
	assert.Equal(t, req.StringParam("text"), meta["text"], "the metadata keeps the text as written, for a delete's undo")
}

func TestNoMentionsBreaksOnlyMentions(t *testing.T) {
	for in, want := range map[string]string{
		"@here":                 "@" + wordJoiner + "here",
		"hi @channel and @ada":  "hi @" + wordJoiner + "channel and @" + wordJoiner + "ada",
		"(@ada)":                "(@" + wordJoiner + "ada)",
		"ada@example.com":       "ada@example.com",
		"https://x.example/@ad": "https://x.example/@ad",
	} {
		assert.Equal(t, want, noMentions(in), in)
	}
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

func TestMessagePostedReportsNewMentionsAndKeywordsOnce(t *testing.T) {
	f := newFake(t)
	s := &Source{api: f.srv.URL, noWait: true, tick: 10 * time.Millisecond}
	f.say("C0SALES001", map[string]any{"ts": "1733300000.000100", "user": "U0ADA00001", "text": "<@U0MARMOT01> from before the watch"})
	events, err := watch(t, s, config(nil), map[string]any{"channels": []string{"#sales"}, "keywords": []string{"Outage"}}, 2, func() {
		f.say("C0SALES001", map[string]any{"ts": "1733300001.000100", "user": "U0MARMOT01", "bot_id": "B0MARMOT01", "subtype": "bot_message", "text": "outage by the app itself"})
		f.say("C0SALES001", map[string]any{"ts": "1733300002.000100", "user": "U0ADA00001", "text": "nothing to see"})
		f.say("C0SALES001", map[string]any{"ts": "1733300003.000100", "user": "U0ADA00001", "text": "hey <@U0MARMOT01>, the numbers?", "user_profile": map[string]any{"display_name": "Ada", "real_name": "Ada Lovelace"}})
		f.say("C0SALES001", map[string]any{"ts": "1733300004.000100", "user": "U0ADA00001", "subtype": "channel_join", "text": "outage joined"})
		f.say("C0SALES001", map[string]any{"ts": "1733300005.000100", "bot_id": "B0ALERTS01", "subtype": "bot_message", "username": "Alerts", "text": "Is there an OUTAGE?"})
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, conditionMention, events[0].Facts["condition"])
	assert.Equal(t, "Ada", events[0].Facts["author"])
	assert.Equal(t, "#sales", events[0].Facts["channel"])
	assert.Equal(t, "1733300003.000100", events[0].Facts["message_id"])
	assert.Equal(t, "hey <@U0MARMOT01>, the numbers?", events[0].Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: "sales", Name: "1733300003.000100"}, events[0].Target)
	assert.Equal(t, conditionKeyword, events[1].Facts["condition"])
	assert.Equal(t, "outage", events[1].Facts["keyword"])
	assert.Equal(t, "Alerts", events[1].Facts["author"])
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	assert.NotContains(t, f.methods, "chat.postMessage", "the trigger only reads")
}

func TestMessagePostedCapsTheDetail(t *testing.T) {
	f := newFake(t)
	s := &Source{api: f.srv.URL, noWait: true, tick: 10 * time.Millisecond}
	f.say("C0SALES001", map[string]any{"ts": "1733300000.000100", "user": "U0ADA00001", "text": "budget from before the watch"})
	events, err := watch(t, s, config(nil), map[string]any{"channels": []string{"#sales"}, "mentions": false, "keywords": []string{"budget"}}, 1, func() {
		f.say("C0SALES001", map[string]any{"ts": "1733300001.000100", "user": "U0ADA00001", "text": "budget " + strings.Repeat("é", 600)})
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.LessOrEqual(t, len(events[0].Detail), pluginsdk.MaxTriggerDetail)
	assert.True(t, strings.HasPrefix(events[0].Detail, "budget "))
}

func TestMessagePostedRefusesAChannelThePipelineDoesNotCatalogue(t *testing.T) {
	f := newFake(t)
	_, err := watch(t, f.source(), config(nil), map[string]any{"channels": []string{"#leadership"}}, 1, nil)
	assert.Equal(t, codes.NotFound, status.Code(err), "private channels are not listed without include_private")
	_, err = watch(t, f.source(), config(map[string]any{"exclude_channels": []any{"sales"}}), map[string]any{"channels": []string{"#sales"}}, 1, nil)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = watch(t, f.source(), config(nil), map[string]any{"channels": []string{"#sales"}, "mentions": false}, 1, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestMessagePostedNeedsNoToolsChannels(t *testing.T) {
	f := newFake(t)
	s := &Source{api: f.srv.URL, noWait: true, tick: 10 * time.Millisecond}
	f.say("C0SALES001", map[string]any{"ts": "1733300000.000100", "user": "U0ADA00001", "text": "budget from before the watch"})
	events, err := watch(t, s, pluginsdk.RawConfig{"token": testToken}, map[string]any{"channels": []string{"#sales"}, "keywords": []string{"budget"}}, 1, func() {
		f.say("C0SALES001", map[string]any{"ts": "1733300001.000100", "user": "U0ADA00001", "text": "budget"})
	})
	require.NoError(t, err)
	assert.Len(t, events, 1)
}

func TestMessagePostedEndsWhenTheAppCannotReadHistory(t *testing.T) {
	f := newFake(t)
	f.history = nil
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "conversations.history") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "missing_scope"})
			return
		}
		f.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	_, err := watch(t, &Source{api: srv.URL, noWait: true}, config(nil), map[string]any{"channels": []string{"#sales"}}, 1, nil)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "channels:history")
}
