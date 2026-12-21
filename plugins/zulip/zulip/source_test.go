package zulip

import (
	"context"
	"encoding/json"
	"fmt"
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
	testEmail  = "marmot-bot@acme.zulipchat.com"
	testKey    = "zulip-test-key-never-logged-0000"
	origin     = "task_run:3f2a7c1e-0000-4000-8000-000000000001"
	botID      = int64(50)
	adaID      = int64(8)
	salesID    = int64(12)
	leaderID   = int64(14)
	launchID   = int64(16)
	generalID  = int64(10)
	host       = "acme.zulipchat.com"
	trapEmail  = "ada.private@example.com"
	trapDMText = "E2E-TRAP-DM salary details"
)

// fakeZulip answers the REST API v1 endpoints the plugin calls, for an organization whose bot is subscribed to a few channels, with the messages posted in them.
type fakeZulip struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	subs     []map[string]any
	messages []map[string]any
	paths    []string
	forms    []url.Values
	deleted  []int64
	limited  int
	nextID   int64
	// forbidMessages fails any read of messages, to show discovery never makes one.
	forbidMessages bool
}

func newFake(t *testing.T) *fakeZulip {
	f := &fakeZulip{t: t, nextID: 1000}
	f.subs = []map[string]any{
		{"stream_id": salesID, "name": "sales", "description": "Daily\nnumbers", "date_created": 1700000100, "creator_id": adaID, "invite_only": false, "is_web_public": false, "is_archived": false, "subscribers": []int{8, 50}, "color": "#e79ab5"},
		{"stream_id": generalID, "name": "general chat", "description": strings.Repeat("d", 700), "date_created": 1700000000, "creator_id": nil, "invite_only": false, "is_web_public": true, "is_archived": false},
		{"stream_id": leaderID, "name": "leadership", "description": "Board prep", "date_created": 1700000200, "creator_id": adaID, "invite_only": true, "is_web_public": false, "is_archived": false},
		{"stream_id": launchID, "name": "old launch", "description": "", "date_created": 1700000250, "creator_id": nil, "invite_only": false, "is_web_public": false, "is_archived": true},
	}
	// A direct message to the bot, which nothing may read through a channel narrow.
	f.messages = append(f.messages, map[string]any{"id": int64(900), "type": "private", "sender_id": adaID, "sender_full_name": "Ada Lovelace", "sender_email": trapEmail, "content": trapDMText, "timestamp": int64(1733300000), "flags": []string{"mentioned"}, "display_recipient": []any{}})
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// addMessage records a channel message as if someone sent it in Zulip.
func (f *fakeZulip) addMessage(id, channel, sender int64, content string, at int64, flags ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if flags == nil {
		flags = []string{}
	}
	name := map[int64]string{botID: "Marmot", adaID: "Ada Lovelace"}[sender]
	f.messages = append(f.messages, map[string]any{"id": id, "type": "stream", "stream_id": channel, "sender_id": sender, "sender_full_name": name, "sender_email": trapEmail, "subject": "numbers", "content": content, "timestamp": at, "flags": flags, "display_recipient": f.channelName(channel)})
}

func (f *fakeZulip) channelName(id int64) string {
	for _, s := range f.subs {
		if s["stream_id"] == id {
			return s["name"].(string)
		}
	}
	return ""
}

func (f *fakeZulip) message(id int64) map[string]any {
	for _, m := range f.messages {
		if m["id"] == id {
			return m
		}
	}
	return nil
}

func (f *fakeZulip) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/api/v1")
	f.paths = append(f.paths, r.Method+" "+p)
	reply := func(code int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if code < 300 {
			v["result"], v["msg"] = "success", ""
		} else {
			v["result"] = "error"
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	if u, k, ok := r.BasicAuth(); !ok || u != testEmail || k != testKey {
		reply(http.StatusUnauthorized, map[string]any{"msg": "Invalid API key", "code": "INVALID_API_KEY"})
		return
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "1")
		reply(http.StatusTooManyRequests, map[string]any{"msg": "API usage exceeded rate limit", "code": "RATE_LIMIT_HIT", "retry-after": 1})
		return
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case r.Method == "GET" && p == "/server_settings":
		reply(200, map[string]any{"realm_name": "Acme \nCorp", "realm_url": "https://" + host + "/", "realm_uri": "https://" + host, "zulip_feature_level": 400})
	case r.Method == "GET" && p == "/users/me":
		reply(200, map[string]any{"user_id": botID, "full_name": "Marmot", "email": testEmail, "is_bot": true})
	case r.Method == "GET" && p == "/users/me/subscriptions":
		assert.Equal(f.t, "false", r.URL.Query().Get("include_subscribers"))
		reply(200, map[string]any{"subscriptions": f.subs})
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "users":
		if parts[1] == strconv.FormatInt(adaID, 10) {
			reply(200, map[string]any{"user": map[string]any{"user_id": adaID, "full_name": "Ada Lovelace", "email": trapEmail, "delivery_email": trapEmail, "timezone": "Europe/London"}})
			return
		}
		reply(400, map[string]any{"msg": "No such user", "code": "BAD_REQUEST"})
	case r.Method == "GET" && p == "/messages":
		assert.False(f.t, f.forbidMessages, "discovery never reads a message")
		q := r.URL.Query()
		assert.Equal(f.t, "false", q.Get("apply_markdown"))
		var narrow []map[string]any
		require.NoError(f.t, json.Unmarshal([]byte(q.Get("narrow")), &narrow))
		require.Len(f.t, narrow, 1)
		require.Equal(f.t, "channel", narrow[0]["operator"])
		channel := int64(narrow[0]["operand"].(float64))
		var in []map[string]any
		for _, m := range f.messages {
			if m["type"] == "stream" && m["stream_id"] == channel {
				in = append(in, m)
			}
		}
		var out []map[string]any
		if q.Get("anchor") == "newest" {
			if len(in) > 0 {
				out = in[len(in)-1:]
			}
		} else {
			anchor, _ := strconv.ParseInt(q.Get("anchor"), 10, 64)
			assert.Equal(f.t, "false", q.Get("include_anchor"))
			for _, m := range in {
				if m["id"].(int64) > anchor {
					out = append(out, m)
				}
			}
		}
		if out == nil {
			out = []map[string]any{}
		}
		reply(200, map[string]any{"messages": out, "found_newest": true, "found_anchor": false})
	case r.Method == "POST" && p == "/messages":
		require.NoError(f.t, r.ParseForm())
		assert.Len(f.t, r.Header.Get("Idempotency-Key"), 36)
		f.forms = append(f.forms, r.PostForm)
		f.nextID++
		to, _ := strconv.ParseInt(r.PostForm.Get("to"), 10, 64)
		f.messages = append(f.messages, map[string]any{"id": f.nextID, "type": "stream", "stream_id": to, "sender_id": botID, "sender_full_name": "Marmot", "subject": r.PostForm.Get("topic"), "content": r.PostForm.Get("content"), "timestamp": int64(1733300000), "flags": []string{}, "display_recipient": f.channelName(to)})
		reply(200, map[string]any{"id": f.nextID})
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "messages":
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		if m := f.message(id); m != nil {
			reply(200, map[string]any{"message": m, "raw_content": m["content"]})
			return
		}
		reply(400, map[string]any{"msg": "Invalid message(s)", "code": "BAD_REQUEST"})
	case r.Method == "DELETE" && len(parts) == 2 && parts[0] == "messages":
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		for i, m := range f.messages {
			if m["id"] == id {
				f.messages = append(f.messages[:i], f.messages[i+1:]...)
				f.deleted = append(f.deleted, id)
				reply(200, map[string]any{})
				return
			}
		}
		reply(400, map[string]any{"msg": "Invalid message(s)", "code": "BAD_REQUEST"})
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, p)
		reply(404, map[string]any{"msg": "Not found"})
	}
}

func (f *fakeZulip) source() *Source { return &Source{noWait: true} }

func config(f *fakeZulip, extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "email": testEmail, "api_key": testKey}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func byName(assets []pluginsdk.Asset) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range assets {
		out[a.Type+":"+*a.Name] = a
	}
	return out
}

func TestDiscoverCataloguesTheOrganizationAndPublicChannelsWithoutReadingMessages(t *testing.T) {
	f := newFake(t)
	f.forbidMessages = true
	res, err := f.source().Discover(context.Background(), config(f, nil))
	require.NoError(t, err)

	got := byName(res.Assets)
	require.Len(t, got, 3, "the organization, sales and general chat; private and archived left out")
	org := got["Organization:Acme Corp"]
	assert.Equal(t, "mrn://asset/organization/zulip/"+host, *org.MRN)
	assert.Equal(t, map[string]any{"name": "Acme Corp", "host": host, "url": "https://" + host}, org.Metadata)

	sales := got["Channel:sales"]
	assert.Equal(t, `mrn://asset/channel/zulip/"`+host+`".12`, *sales.MRN)
	assert.Equal(t, "Daily numbers", *sales.Description)
	assert.Equal(t, map[string]any{
		"channel_id": salesID, "name": "sales", "organization": "Acme Corp", "private": false, "web_public": false, "archived": false,
		"description": "Daily numbers", "created_by": "Ada Lovelace", "created_at": "2023-11-14T22:15:00Z", "url": "https://" + host + "/#narrow/channel/12-sales",
	}, sales.Metadata)

	general := got["Channel:general chat"]
	assert.Equal(t, true, general.Metadata["web_public"])
	assert.Len(t, general.Metadata["description"], maxDescriptionBytes)
	assert.Equal(t, "https://"+host+"/#narrow/channel/10-general-chat", general.Metadata["url"])
	_, hasCreator := general.Metadata["created_by"]
	assert.False(t, hasCreator, "a channel without a creator has none")

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, testEmail, "subscribers", "Europe/London", "#e79ab5"} {
		assert.NotContains(t, string(raw), trap)
	}

	assert.Len(t, res.Lineage, 2)
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
		assert.Equal(t, *org.MRN, e.Source)
	}
	for _, p := range f.paths {
		assert.NotContains(t, p, "/messages", "discovery never reads or writes a message")
	}
}

func TestDiscoverIncludesPrivateAndArchivedOnlyWhenAskedAndFiltersChannels(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), config(f, map[string]any{"include_private": true, "skip_archived": false, "exclude_channels": []any{"GENERAL*"}}))
	require.NoError(t, err)
	got := byName(res.Assets)
	assert.Len(t, got, 4)
	assert.Equal(t, true, got["Channel:leadership"].Metadata["private"])
	assert.Equal(t, true, got["Channel:old launch"].Metadata["archived"])

	res, err = f.source().Discover(context.Background(), config(f, map[string]any{"include_channels": []any{"#sal?s"}}))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 2)
}

func TestDiscoverFailsWhenACreatorCannotBeRead(t *testing.T) {
	f := newFake(t)
	f.subs[0]["creator_id"] = 99
	_, err := f.source().Discover(context.Background(), config(f, nil))
	assert.ErrorContains(t, err, "No such user")
}

func TestDiscoverIsIdempotentAndRetriesARateLimitedCall(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	a, err := f.source().Discover(context.Background(), config(f, nil))
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), config(f, nil))
	require.NoError(t, err)
	require.Len(t, b.Assets, len(a.Assets))
	for i := range a.Assets {
		assert.Equal(t, *a.Assets[i].MRN, *b.Assets[i].MRN)
		assert.Equal(t, a.Assets[i].Metadata, b.Assets[i].Metadata)
	}
}

func TestRetryWaitFollowsRetryAfter(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"2.5"}}}
	assert.Equal(t, 2500*time.Millisecond, retryWait(resp, nil))
	body := 3.0
	assert.Equal(t, 3*time.Second, retryWait(&http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}, &body))
	resp.Header.Set("Retry-After", "600")
	assert.Zero(t, retryWait(resp, nil), "a long wait is reported, not slept through")
	assert.Zero(t, retryWait(&http.Response{StatusCode: 500, Header: http.Header{}}, nil))
}

func TestDiscoverFailsOnABadKey(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "email": testEmail, "api_key": "wrong"})
	assert.ErrorContains(t, err, "401")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestValidateChecksTheConfig(t *testing.T) {
	s := &Source{}
	for _, bad := range []pluginsdk.RawConfig{
		{"url": "acme.zulipchat.com", "email": testEmail, "api_key": "x"},
		{"url": "https://acme.zulipchat.com", "email": testEmail},
		{"url": "https://acme.zulipchat.com", "email": "not-an-email", "api_key": "x"},
		{"url": "https://acme.zulipchat.com", "email": testEmail, "api_key": "x", "tools": map[string]any{"channels": []any{"#"}}},
	} {
		_, err := s.Validate(bad)
		assert.Error(t, err, "%v", bad)
	}
	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "https://acme.zulipchat.com/api/v1/", "email": testEmail, "api_key": "x", "tools": map[string]any{"channels": []any{"#sales", "#alerts-*"}}})
	require.NoError(t, err)
	assert.Equal(t, "https://acme.zulipchat.com", cfg.URL)
	assert.True(t, cfg.SkipArchived)
	assert.False(t, cfg.IncludePrivate)
	assert.True(t, cfg.allowed("Alerts-EU/West"))
	assert.False(t, cfg.allowed("salesforce"))
}

func TestTheManifestsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:a@example.com", Origin: origin}
}

var allowSales = map[string]any{"tools": map[string]any{"channels": []any{"#sales", "#leadership", "#old launch", "#general chat"}}}

// run plans a tool and executes it against the plan.
func run(t *testing.T, s *Source, cfg pluginsdk.RawConfig, req pluginsdk.ToolRequest) *pluginsdk.ToolResult {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	return res
}

func TestSendMessagePostsOnlyToAllowedChannels(t *testing.T) {
	f := newFake(t)
	s := f.source()
	_, err := s.PlanTool(context.Background(), config(f, nil), request(toolSendMessage, map[string]any{"channel": "#sales", "text": "hello"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "nothing is allowed without tools.channels: %v", err)

	cfg := config(f, allowSales)
	for ref, want := range map[string]codes.Code{
		"#old launch": codes.PermissionDenied, // archived
		"#leadership": codes.PermissionDenied, // private, and the pipeline leaves private channels out
		"#nowhere":    codes.NotFound,
	} {
		_, err := s.PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": ref, "text": "x"}))
		assert.Equal(t, want, status.Code(err), "%s: %v", ref, err)
	}
	_, err = s.PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": "#sales", "text": "x", "topic": strings.Repeat("t", 61)}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	plan, err := s.PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": "#General Chat", "text": "x"}))
	require.NoError(t, err)
	assert.Contains(t, plan.Warnings[0], "web-public")
	assert.Empty(t, f.forms, "nothing was posted")
}

func TestSendMessageMentionsNobodyAndItsDeleteCanBeUndone(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	text := "/poll Figures are in, @**all** @_**Ada Lovelace** @*support* @**topic**"
	res := run(t, s, cfg, request(toolSendMessage, map[string]any{"channel": "#sales", "topic": "Daily @**all**", "text": text}))
	assert.Equal(t, "#sales", res.Target)
	require.Len(t, f.forms, 1)
	form := f.forms[0]
	assert.Equal(t, "stream", form.Get("type"))
	assert.Equal(t, "12", form.Get("to"))
	assert.Equal(t, "Daily @\u2060**all**", form.Get("topic"))
	content := form.Get("content")
	assert.True(t, strings.HasPrefix(content, "\u2060/poll"), "a slash command is broken: %q", content)
	assert.Contains(t, content, "@\u2060**all** @\u2060_**Ada Lovelace** @\u2060*support* @\u2060**topic**")
	assert.NotRegexp(t, `@_?\*`, content, "no mention survives")
	assert.True(t, strings.HasSuffix(content, "\n\n*Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)*"), content)

	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteMessage, res.Undo.Tool)
	del := run(t, s, cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []int64{1001}, f.deleted)
	require.NotNil(t, del.Undo)
	assert.Equal(t, map[string]any{"channel": "#sales", "text": text, "topic": "Daily @**all**"}, del.Undo.Params)

	_, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, codes.NotFound, status.Code(err), "a deleted message cannot be deleted again")
}

func TestPostReportRendersATableAndCannotBeRepostedFromItsText(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	res := run(t, s, cfg, request(toolPostReport, map[string]any{
		"channel": "#sales", "title": "Sales, 4 December", "body": "Up on last week, @**everyone**", "fields": "Orders: 1,204\nRevenue | net: £50k", "url": "https://marmot.example.com/runs/1",
	}))
	content := f.forms[0].Get("content")
	assert.Equal(t, "Marmot", f.forms[0].Get("topic"))
	assert.Equal(t, "**[Sales, 4 December](https://marmot.example.com/runs/1)**\n\nUp on last week, @\u2060**everyone**\n\n| Name | Value |\n| --- | --- |\n| Orders | 1,204 |\n| Revenue \\| net | £50k |\n\n*Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)*", content)

	plan, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings, "a report cannot be posted again from its text")
	del := run(t, s, cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Nil(t, del.Undo)

	_, err = s.PlanTool(context.Background(), cfg, request(toolPostReport, map[string]any{"channel": "#sales", "title": "x", "body": "y", "fields": "no colon"}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestPrivateChannelsTheRunnerAllowsGetAWarning(t *testing.T) {
	f := newFake(t)
	cfg := config(f, map[string]any{"include_private": true, "tools": map[string]any{"channels": []any{"#leader*"}}})
	plan, err := f.source().PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": "#leadership", "text": "x"}))
	require.NoError(t, err)
	assert.Contains(t, plan.Warnings[0], "private")
}

func TestExecuteRefusesWhenTheChannelChangedAfterThePlan(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "x"})
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	f.mu.Lock()
	f.subs[0]["stream_id"] = int64(99)
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.forms)
}

func TestDeleteRefusesAnotherMessageOrAWrongReceipt(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	f.addMessage(500, salesID, adaID, "mine", 1733300000)
	ch := strconv.FormatInt(salesID, 10)

	_, err := s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": ch, "message_id": "500", "receipt": strings.Repeat("0", 32)}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// Even with the key's receipt, a message the bot did not write is refused.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": ch, "message_id": "500", "receipt": receipt(testKey, receiptPlain, ch, "500")}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// A receipt for another channel does not fit the message.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": "10", "message_id": "500", "receipt": receipt(testKey, receiptPlain, "10", "500")}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// A direct message is never touched.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": ch, "message_id": "900", "receipt": receipt(testKey, receiptPlain, ch, "900")}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.deleted)
}

func TestReceiptsDependOnTheKeyAndKind(t *testing.T) {
	assert.NotEqual(t, receipt("a", receiptPlain, "c", "p"), receipt("b", receiptPlain, "c", "p"))
	assert.NotEqual(t, receipt("a", receiptPlain, "c", "p"), receipt("a", receiptRich, "c", "p"))
	assert.NotEqual(t, receipt("a", receiptPlain, "c", "p"), receipt("a", receiptPlain, "c", "q"))
	assert.Len(t, receipt("a", receiptPlain, "c", "p"), receiptHexLen)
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
			require.NoError(t, err)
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
	now := time.Unix(1733300000, 0)
	s := &Source{noWait: true, now: func() time.Time { return now }, tick: 10 * time.Millisecond}
	f.addMessage(100, salesID, adaID, "@**Marmot** from before the watch", now.Unix()-1, "mentioned")
	events, err := watch(t, s, config(f, nil), map[string]any{"channels": []string{"#sales"}, "keywords": []string{"Outage"}}, 2, func() {
		f.addMessage(101, salesID, botID, "outage by the bot itself", now.Unix()+1)
		f.addMessage(102, salesID, adaID, "nothing to see, @_**Marmot**", now.Unix()+2)
		f.addMessage(103, salesID, adaID, "hey @**Marmot**, the numbers?", now.Unix()+3, "mentioned")
		f.addMessage(104, generalID, adaID, "outage in another channel", now.Unix()+3)
		f.addMessage(105, salesID, adaID, "Is there an OUTAGE?", now.Unix()+4)
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, conditionMention, events[0].Facts["condition"])
	assert.Equal(t, "Ada Lovelace", events[0].Facts["author"])
	assert.Equal(t, "numbers", events[0].Facts["topic"])
	assert.Equal(t, "hey @**Marmot**, the numbers?", events[0].Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: "sales", Name: "103"}, events[0].Target)
	assert.Equal(t, conditionKeyword, events[1].Facts["condition"])
	assert.Equal(t, "outage", events[1].Facts["keyword"])
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		assert.NotContains(t, string(raw), trapEmail)
		assert.NotContains(t, string(raw), trapDMText)
	}
	for _, p := range f.paths {
		assert.NotContains(t, p, "/users/8", "authors come from the message, with no user lookup")
	}
}

func TestMessagePostedRefusesAChannelThePipelineDoesNotCatalogue(t *testing.T) {
	f := newFake(t)
	_, err := watch(t, f.source(), config(f, nil), map[string]any{"channels": []string{"#leadership"}}, 1, nil)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = watch(t, f.source(), config(f, nil), map[string]any{"channels": []string{"#sales"}, "mentions": false}, 1, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestNoMentionsBreaksEveryMention(t *testing.T) {
	for _, in := range []string{"@**all**", "@**everyone**", "@**channel**", "@**stream**", "@**topic**", "@_**Ada**", "@*group*", "@_*group*"} {
		out := noMentions(in)
		assert.NotRegexp(t, `@_?\*`, out, in)
		assert.Equal(t, in, restoreMentions(out))
	}
	assert.Equal(t, fmt.Sprintf("a@%sb.c", wordJoiner), noMentions("a@b.c"))
}
