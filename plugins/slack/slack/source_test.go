package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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
		reply(map[string]any{"url": "https://acme.slack.com/", "team": "Acme", "team_id": "T0ACME0001", "bot_id": "B0MARMOT01"})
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

func jsonNum(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (f *fakeSlack) source() *Source { return &Source{api: f.srv.URL, noWait: true} }

func config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"token": testToken}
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
