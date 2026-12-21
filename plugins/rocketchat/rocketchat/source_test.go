package rocketchat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	testUser   = "BotUser0000000001"
	testToken  = "rocketchat-test-token-never-logged"
	origin     = "task_run:3f2a7c1e-0000-4000-8000-000000000001"
	adaID      = "AdaUser0000000001"
	dataTeam   = "6b290a069a86c24099aaeaf0"
	boardTeam  = "6b290a069a86c24099aaeaf1"
	dataRoom   = "RoomData000000001"
	boardRoom  = "RoomBoard00000001"
	salesID    = "RoomSales00000001"
	pipesID    = "RoomPipes00000001"
	launchID   = "RoomLaunch0000001"
	leaderID   = "RoomLeader0000001"
	randomID   = "RoomRandom0000001"
	boardPubID = "RoomBoardPub00001"
	discussID  = "RoomDiscuss000001"
	dmID       = "RoomDirect0000001"
	host       = "chat.acme.test"
	trapEmail  = "ada.private@example.com"
	trapDMText = "E2E-TRAP-DM salary details"
)

// fakeRocketChat answers the REST API endpoints the plugin calls, for a workspace whose bot is in two teams and a few channels, with the messages posted in them. It answers at most two items a page whatever count asks for, so every listing pages.
type fakeRocketChat struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	teams    []map[string]any
	channels []map[string]any
	groups   []map[string]any
	messages []map[string]any
	paths    []string
	posts    []map[string]any
	deleted  []string
	limited  int
	nextID   int
	now      time.Time
	// forbidMessages fails any read of messages, to show discovery never makes one.
	forbidMessages bool
}

func creator(id, name string) map[string]any {
	return map[string]any{"_id": id, "username": strings.ToLower(strings.Fields(name)[0]), "name": name}
}

func newFake(t *testing.T) *fakeRocketChat {
	f := &fakeRocketChat{t: t, nextID: 1000, now: time.Date(2024, 12, 4, 9, 0, 0, 0, time.UTC)}
	ada := creator(adaID, "Ada Lovelace")
	f.teams = []map[string]any{
		{"_id": dataTeam, "name": "data", "type": 0, "createdAt": "2024-11-30T20:53:20.123Z", "createdBy": map[string]any{"_id": adaID, "username": "ada"}, "roomId": dataRoom, "numberOfUsers": 7},
		{"_id": boardTeam, "name": "board", "type": 1, "createdAt": "2024-11-30T21:00:00.000Z", "createdBy": map[string]any{"_id": adaID, "username": "ada"}, "roomId": boardRoom, "numberOfUsers": 3},
	}
	f.channels = []map[string]any{
		{"_id": dataRoom, "name": "data", "fname": "Data", "t": "c", "topic": "Data team", "description": "All things\ndata", "teamId": dataTeam, "teamMain": true, "ts": "2024-11-30T20:53:20.100Z", "u": ada, "usersCount": 7, "msgs": 12},
		{"_id": salesID, "name": "sales", "fname": "sales", "t": "c", "topic": "Dashboards: https://bi.example.com", "description": "Daily\nnumbers", "ro": false, "ts": "2023-11-14T22:15:00.000Z", "u": ada, "usersCount": 9, "lastMessage": map[string]any{"msg": "secret last message"}},
		{"_id": pipesID, "name": "pipelines", "t": "c", "teamId": dataTeam, "ro": true, "ts": "2024-12-01T10:00:00.000Z", "u": creator("BotUser0000000001", "Marmot Bot")},
		{"_id": launchID, "name": "old-launch", "t": "c", "archived": true, "ts": "2024-01-01T00:00:00.000Z"},
		{"_id": randomID, "name": "random", "t": "c", "description": strings.Repeat("d", 700), "ts": "2024-02-01T00:00:00.000Z"},
		{"_id": boardPubID, "name": "board-news", "t": "c", "teamId": boardTeam, "ts": "2024-02-01T00:00:00.000Z"},
		{"_id": discussID, "name": "sales-discussion", "t": "c", "prid": salesID, "ts": "2024-02-01T00:00:00.000Z"},
	}
	f.groups = []map[string]any{
		{"_id": boardRoom, "name": "board", "t": "p", "teamId": boardTeam, "teamMain": true, "description": "Board prep", "ts": "2024-11-30T21:00:00.000Z", "u": ada},
		{"_id": leaderID, "name": "leadership", "t": "p", "description": "Leadership team", "ts": "2024-03-01T00:00:00.000Z", "u": ada},
	}
	// A direct message to the bot, which nothing may read through a channel's history.
	f.messages = append(f.messages, map[string]any{"_id": "MsgDirect00000001", "rid": dmID, "msg": trapDMText, "ts": "2024-12-04T08:00:00.000Z", "u": map[string]any{"_id": adaID, "username": "ada", "name": "Ada Lovelace"}, "mentions": []any{map[string]any{"_id": testUser}}})
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// addMessage records a channel message as if someone sent it in Rocket.Chat.
func (f *fakeRocketChat) addMessage(id, room, sender, text string, at time.Time, mentions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := map[string]string{testUser: "Marmot Bot", adaID: "Ada Lovelace"}[sender]
	var ms []any
	for _, m := range mentions {
		ms = append(ms, map[string]any{"_id": m, "username": m})
	}
	f.messages = append(f.messages, map[string]any{"_id": id, "rid": room, "msg": text, "ts": at.UTC().Format("2006-01-02T15:04:05.000Z"), "u": map[string]any{"_id": sender, "username": strings.ToLower(strings.Fields(name)[0]), "name": name}, "mentions": ms, "emails": []any{trapEmail}})
}

func (f *fakeRocketChat) room(id string) map[string]any {
	for _, r := range append(slices.Clone(f.channels), f.groups...) {
		if r["_id"] == id {
			return r
		}
	}
	if id == dmID {
		return map[string]any{"_id": dmID, "t": "d", "usernames": []any{"ada", "marmot.bot"}}
	}
	return nil
}

func (f *fakeRocketChat) message(id string) map[string]any {
	for _, m := range f.messages {
		if m["_id"] == id {
			return m
		}
	}
	return nil
}

// page answers one page of a list, at most two items whatever count asks for.
func page(r *http.Request, key string, items []map[string]any) map[string]any {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	end := min(offset+2, len(items))
	if offset > len(items) {
		offset = end
	}
	return map[string]any{key: items[offset:end], "offset": offset, "count": end - offset, "total": len(items)}
}

func (f *fakeRocketChat) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/api")
	f.paths = append(f.paths, r.Method+" "+p)
	reply := func(code int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		v["success"] = code < 300
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("X-User-Id") != testUser || r.Header.Get("X-Auth-Token") != testToken {
		reply(http.StatusUnauthorized, map[string]any{"error": "You must be logged in to do this."})
		return
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Second).UnixMilli(), 10))
		reply(http.StatusTooManyRequests, map[string]any{"error": "Error, too many requests. Please slow down. [error-too-many-requests]", "errorType": "error-too-many-requests"})
		return
	}
	q := r.URL.Query()
	switch {
	case r.Method == "GET" && p == "/info":
		reply(200, map[string]any{"version": "9.1", "workspaceUrl": host})
	case r.Method == "GET" && p == "/v1/me":
		reply(200, map[string]any{"_id": testUser, "username": "marmot.bot", "name": "Marmot Bot", "emails": []any{map[string]any{"address": "bot@" + host}}, "email": "bot@" + host})
	case r.Method == "GET" && p == "/v1/settings.public":
		assert.Equal(f.t, "Site_Name,Site_Url", q.Get("_id"))
		reply(200, map[string]any{"settings": []any{map[string]any{"_id": "Site_Name", "value": "Acme \nChat"}, map[string]any{"_id": "Site_Url", "value": "https://" + host + "/"}}})
	case r.Method == "GET" && p == "/v1/teams.list":
		reply(200, page(r, "teams", f.teams))
	case r.Method == "GET" && p == "/v1/channels.list.joined":
		reply(200, page(r, "channels", f.channels))
	case r.Method == "GET" && p == "/v1/groups.list":
		reply(200, page(r, "groups", f.groups))
	case r.Method == "GET" && (p == "/v1/channels.history" || p == "/v1/groups.history"):
		assert.False(f.t, f.forbidMessages, "discovery never reads a message")
		rm := f.room(q.Get("roomId"))
		require.NotNil(f.t, rm, "history of an unknown room")
		want := map[string]string{"c": "/v1/channels.history", "p": "/v1/groups.history"}[rm["t"].(string)]
		require.Equal(f.t, want, p, "the history endpoint fits the room type")
		var oldest time.Time
		if o := q.Get("oldest"); o != "" {
			var err error
			oldest, err = time.Parse(time.RFC3339Nano, o)
			require.NoError(f.t, err)
			assert.Equal(f.t, "true", q.Get("inclusive"))
		}
		var in []map[string]any
		for _, m := range f.messages {
			at, _ := time.Parse(time.RFC3339Nano, m["ts"].(string))
			if m["rid"] == rm["_id"] && !at.Before(oldest) {
				in = append(in, m)
			}
		}
		slices.Reverse(in)
		count, _ := strconv.Atoi(q.Get("count"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		out := []map[string]any{}
		if offset < len(in) {
			out = in[offset:min(offset+count, len(in))]
		}
		reply(200, map[string]any{"messages": out})
	case r.Method == "POST" && p == "/v1/chat.postMessage":
		var body map[string]any
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.posts = append(f.posts, body)
		f.nextID++
		id := fmt.Sprintf("Posted%011d", f.nextID)
		m := map[string]any{"_id": id, "rid": body["roomId"], "msg": body["text"], "attachments": body["attachments"], "ts": f.now.Format(time.RFC3339Nano), "u": map[string]any{"_id": testUser, "username": "marmot.bot", "name": "Marmot Bot"}}
		f.messages = append(f.messages, m)
		reply(200, map[string]any{"message": m, "channel": body["roomId"]})
	case r.Method == "GET" && p == "/v1/chat.getMessage":
		if m := f.message(q.Get("msgId")); m != nil {
			reply(200, map[string]any{"message": m})
			return
		}
		reply(400, map[string]any{})
	case r.Method == "GET" && p == "/v1/rooms.info":
		if rm := f.room(q.Get("roomId")); rm != nil {
			reply(200, map[string]any{"room": rm})
			return
		}
		reply(400, map[string]any{"error": "The required \"roomId\" or \"roomName\" param provided does not match any channel [error-room-not-found]"})
	case r.Method == "POST" && p == "/v1/chat.delete":
		var body map[string]string
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		for i, m := range f.messages {
			if m["_id"] == body["msgId"] && m["rid"] == body["roomId"] {
				f.messages = append(f.messages[:i], f.messages[i+1:]...)
				f.deleted = append(f.deleted, body["msgId"])
				reply(200, map[string]any{"_id": body["msgId"]})
				return
			}
		}
		reply(400, map[string]any{"error": "No message found with the id of \"" + body["msgId"] + "\"."})
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, p)
		reply(404, map[string]any{"error": "Not found"})
	}
}

func (f *fakeRocketChat) source() *Source { return &Source{noWait: true} }

func config(f *fakeRocketChat, extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "user_id": testUser, "token": testToken}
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

func edges(res *pluginsdk.DiscoveryResult) map[string]string {
	out := map[string]string{}
	for _, e := range res.Lineage {
		out[e.Target] = e.Source
	}
	return out
}

func TestDiscoverCataloguesTheWorkspaceTeamsAndPublicChannelsWithoutReadingMessages(t *testing.T) {
	f := newFake(t)
	f.forbidMessages = true
	res, err := f.source().Discover(context.Background(), config(f, nil))
	require.NoError(t, err)

	got := byName(res.Assets)
	require.Len(t, got, 5, "the workspace, the data team, sales, pipelines and random; private, archived, discussions and the private team left out")
	ws := got["Workspace:Acme Chat"]
	assert.Equal(t, "mrn://asset/workspace/rocket.chat/"+host, *ws.MRN)
	assert.Equal(t, map[string]any{"name": "Acme Chat", "host": host, "url": "https://" + host, "version": "9.1"}, ws.Metadata)

	team := got["Team:Data"]
	assert.Equal(t, `mrn://asset/team/rocket.chat/"`+host+`".`+strings.ToLower(dataTeam), *team.MRN)
	assert.Equal(t, "All things data", *team.Description)
	assert.Equal(t, map[string]any{
		"team_id": dataTeam, "name": "data", "private": false, "topic": "Data team", "description": "All things data",
		"created_by": "Ada Lovelace", "created_at": "2024-11-30T20:53:20Z", "url": "https://" + host + "/channel/data",
	}, team.Metadata)

	sales := got["Channel:sales"]
	assert.Equal(t, `mrn://asset/channel/rocket.chat/"`+host+`".`+strings.ToLower(salesID), *sales.MRN)
	assert.Equal(t, "Daily numbers", *sales.Description)
	assert.Equal(t, map[string]any{
		"channel_id": salesID, "name": "sales", "private": false, "read_only": false, "archived": false,
		"topic": "Dashboards: https://bi.example.com", "description": "Daily numbers", "created_by": "Ada Lovelace",
		"created_at": "2023-11-14T22:15:00Z", "url": "https://" + host + "/channel/sales",
	}, sales.Metadata)

	pipes := got["Channel:pipelines"]
	assert.Equal(t, "data", pipes.Metadata["team"])
	assert.Equal(t, true, pipes.Metadata["read_only"])
	assert.Len(t, got["Channel:random"].Metadata["description"], maxTextBytes)
	_, hasCreator := got["Channel:random"].Metadata["created_by"]
	assert.False(t, hasCreator, "a channel without a creator has none")

	e := edges(res)
	assert.Len(t, res.Lineage, 4)
	assert.Equal(t, *ws.MRN, e[*team.MRN])
	assert.Equal(t, *team.MRN, e[*pipes.MRN], "a team contains its channels")
	assert.Equal(t, *ws.MRN, e[*sales.MRN], "the workspace contains channels in no team")
	for _, l := range res.Lineage {
		assert.Equal(t, "CONTAINS", l.Type)
	}

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, "bot@" + host, "usersCount", "secret last message", "numberOfUsers", `"ada"`, "marmot.bot", trapDMText} {
		assert.NotContains(t, string(raw), trap)
	}
	for _, p := range f.paths {
		assert.NotContains(t, p, "history", "discovery never reads a message")
		assert.NotContains(t, p, "groups.list", "private groups are not listed unless asked for")
	}
}

func TestDiscoverIncludesPrivateAndArchivedOnlyWhenAskedAndFiltersChannels(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), config(f, map[string]any{"include_private": true, "skip_archived": false, "exclude_channels": []any{"RAND*"}}))
	require.NoError(t, err)
	got := byName(res.Assets)
	assert.Len(t, got, 8, "workspace, two teams, sales, pipelines, old-launch, board-news, leadership")
	assert.Equal(t, true, got["Channel:leadership"].Metadata["private"])
	assert.Equal(t, "https://"+host+"/group/leadership", got["Channel:leadership"].Metadata["url"])
	assert.Equal(t, true, got["Channel:old-launch"].Metadata["archived"])
	board := got["Team:board"]
	assert.Equal(t, true, board.Metadata["private"])
	assert.Equal(t, *board.MRN, edges(res)[*got["Channel:board-news"].MRN])
	_, mainAsChannel := got["Channel:board"]
	assert.False(t, mainAsChannel, "a team's main room is the team, not a channel")

	res, err = f.source().Discover(context.Background(), config(f, map[string]any{"include_channels": []any{"#sal?s"}}))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 3, "the workspace, the data team and sales")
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

func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	f := newFake(t)
	f.limited = maxRetries + 1
	_, err := f.source().Discover(context.Background(), config(f, nil))
	assert.ErrorContains(t, err, "429")
}

func TestRetryWaitFollowsTheRateLimitHeaders(t *testing.T) {
	now := time.Unix(1733300000, 0)
	c := &client{now: func() time.Time { return now }}
	limited := func(h http.Header) *http.Response {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: h}
	}
	assert.Equal(t, 2500*time.Millisecond, c.retryWait(limited(http.Header{"X-Ratelimit-Reset": {strconv.FormatInt(now.Add(2500*time.Millisecond).UnixMilli(), 10)}})))
	assert.Equal(t, 3*time.Second, c.retryWait(limited(http.Header{"X-Ratelimit-Reset": {strconv.FormatInt(now.Add(3*time.Second).Unix(), 10)}})))
	assert.Equal(t, 4*time.Second, c.retryWait(limited(http.Header{"X-Ratelimit-Reset": {"4"}})))
	assert.Equal(t, 1500*time.Millisecond, c.retryWait(limited(http.Header{"Retry-After": {"1.5"}, "X-Ratelimit-Reset": {"9"}})))
	assert.Equal(t, time.Second, c.retryWait(limited(http.Header{})))
	assert.Zero(t, c.retryWait(limited(http.Header{"Retry-After": {"600"}})), "a long wait is reported, not slept through")
	assert.Zero(t, c.retryWait(&http.Response{StatusCode: 500, Header: http.Header{}}))
}

func TestDiscoverFailsOnABadToken(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "user_id": testUser, "token": "wrong-token-value"})
	assert.ErrorContains(t, err, "401")
	assert.NotContains(t, err.Error(), "wrong-token-value")
}

func TestValidateChecksTheConfig(t *testing.T) {
	s := &Source{}
	for _, bad := range []pluginsdk.RawConfig{
		{"url": "chat.acme.test", "user_id": testUser, "token": "x"},
		{"url": "https://chat.acme.test", "user_id": testUser},
		{"url": "https://chat.acme.test", "token": "x"},
		{"url": "https://chat.acme.test", "user_id": "../x", "token": "x"},
		{"url": "https://chat.acme.test", "user_id": testUser, "token": "x", "tools": map[string]any{"channels": []any{"#"}}},
	} {
		_, err := s.Validate(bad)
		assert.Error(t, err, "%v", bad)
	}
	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "https://chat.acme.test/api/v1/", "user_id": testUser, "token": "x", "tools": map[string]any{"channels": []any{"#sales", "#alerts-*"}}})
	require.NoError(t, err)
	assert.Equal(t, "https://chat.acme.test", cfg.URL)
	assert.True(t, cfg.SkipArchived)
	assert.False(t, cfg.IncludePrivate)
	assert.True(t, cfg.allowed("Alerts-EU"))
	assert.False(t, cfg.allowed("salesforce"))
}

func TestTheManifestsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:a@example.com", Origin: origin}
}

var allowSales = map[string]any{"tools": map[string]any{"channels": []any{"#sales", "#leadership", "#old-launch", "#board-news", "#pipelines", "#sales-discussion"}}}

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
		"#old-launch":                  codes.PermissionDenied, // archived
		"#leadership":                  codes.PermissionDenied, // private, and the pipeline leaves private groups out
		"#board-news":                  codes.PermissionDenied, // in a private team the pipeline leaves out
		"#sales-discussion":            codes.PermissionDenied, // a discussion
		"#random":                      codes.PermissionDenied, // catalogued, but not in tools.channels
		"#nowhere":                     codes.NotFound,
		"#" + strings.ToUpper("sales"): codes.OK,
	} {
		_, err := s.PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": ref, "text": "x"}))
		assert.Equal(t, want, status.Code(err), "%s: %v", ref, err)
	}
	plan, err := s.PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": "#pipelines", "text": "x"}))
	require.NoError(t, err)
	assert.Contains(t, plan.Warnings[0], "read-only")
	assert.Empty(t, f.posts, "nothing was posted")
}

func TestSendMessageMentionsNobodyAndItsDeleteCanBeUndone(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	text := "/kick Figures are in, @all @here @ada"
	res := run(t, s, cfg, request(toolSendMessage, map[string]any{"channel": "#sales", "text": text}))
	assert.Equal(t, "#sales", res.Target)
	require.Len(t, f.posts, 1)
	post := f.posts[0]
	assert.Equal(t, salesID, post["roomId"])
	content := post["text"].(string)
	assert.True(t, strings.HasPrefix(content, "\u2060/kick"), "a slash command is broken: %q", content)
	assert.Contains(t, content, "@\u2060all @\u2060here @\u2060ada")
	assert.NotRegexp(t, `@[a-z]`, content, "no mention survives")
	assert.True(t, strings.HasSuffix(content, "\n\n_Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)_"), content)
	assert.NotContains(t, post, "attachments")

	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteMessage, res.Undo.Tool)
	assert.Equal(t, salesID, res.Undo.Params["channel_id"])
	del := run(t, s, cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []string{"Posted00000001001"}, f.deleted)
	require.NotNil(t, del.Undo)
	assert.Equal(t, map[string]any{"channel": "#sales", "text": text}, del.Undo.Params)

	_, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, codes.NotFound, status.Code(err), "a deleted message cannot be deleted again")
}

func TestATitledMessageCannotBeRepostedFromItsText(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	res := run(t, s, cfg, request(toolSendMessage, map[string]any{"channel": "#sales", "text": "body", "title": "Heads *up*", "url": "https://marmot.example.com/x"}))
	assert.True(t, strings.HasPrefix(f.posts[0]["text"].(string), "**Heads \\*up\\***\n\nbody\n\n[Open link](https://marmot.example.com/x)"))
	plan, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings)
	assert.Nil(t, run(t, s, cfg, request(res.Undo.Tool, res.Undo.Params)).Undo)
}

func TestPostReportSendsAnAttachmentAndCannotBeRepostedFromItsText(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	res := run(t, s, cfg, request(toolPostReport, map[string]any{
		"channel": "#sales", "title": "Sales, 4 December", "body": "Up on last week, @all", "fields": "Orders: 1,204\nRevenue: £50k", "url": "https://marmot.example.com/runs/1",
	}))
	post := f.posts[0]
	assert.Equal(t, "_Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)_", post["text"])
	assert.Equal(t, []any{map[string]any{
		"title": "Sales, 4 December", "title_link": "https://marmot.example.com/runs/1", "text": "Up on last week, @\u2060all",
		"fields": []any{
			map[string]any{"title": "Orders", "value": "1,204", "short": true},
			map[string]any{"title": "Revenue", "value": "£50k", "short": true},
		},
	}}, post["attachments"])

	plan, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings, "a report cannot be posted again from its text")
	del := run(t, s, cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Nil(t, del.Undo)

	_, err = s.PlanTool(context.Background(), cfg, request(toolPostReport, map[string]any{"channel": "#sales", "title": "x", "body": "y", "fields": "no colon"}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestPrivateGroupsTheRunnerAllowsGetAWarning(t *testing.T) {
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
	f.channels[1]["_id"] = "RoomSalesRenewed1"
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.posts)
}

func TestDeleteRefusesAnotherMessageOrAWrongReceipt(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	f.addMessage("MsgAda00000000001", salesID, adaID, "mine", f.now)
	f.addMessage("MsgBotDirect00001", dmID, testUser, "a direct message by the bot", f.now)

	_, err := s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": salesID, "message_id": "MsgAda00000000001", "receipt": strings.Repeat("0", 32)}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// Even with the token's receipt, a message the bot did not write is refused.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": salesID, "message_id": "MsgAda00000000001", "receipt": receipt(testToken, receiptPlain, salesID, "MsgAda00000000001")}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// A receipt for another channel does not fit the message.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": randomID, "message_id": "MsgAda00000000001", "receipt": receipt(testToken, receiptPlain, randomID, "MsgAda00000000001")}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// A direct message is never touched.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": dmID, "message_id": "MsgBotDirect00001", "receipt": receipt(testToken, receiptPlain, dmID, "MsgBotDirect00001")}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.deleted)
}

func TestReceiptsDependOnTheTokenAndKind(t *testing.T) {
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
	now := f.now
	s := &Source{noWait: true, now: func() time.Time { return now }, tick: 10 * time.Millisecond}
	f.addMessage("MsgBefore00000001", salesID, adaID, "@marmot.bot from before the watch", now.Add(-time.Second), testUser)
	events, err := watch(t, s, config(f, nil), map[string]any{"channels": []string{"#sales"}, "keywords": []string{"Outage"}}, 2, func() {
		f.addMessage("MsgBotOwn00000001", salesID, testUser, "outage by the bot itself", now.Add(time.Second))
		f.addMessage("MsgNothing0000001", salesID, adaID, "nothing to see, @\u2060marmot.bot", now.Add(2*time.Second))
		f.addMessage("MsgMention0000001", salesID, adaID, "hey @marmot.bot, the numbers?", now.Add(3*time.Second), testUser)
		// Same millisecond as the mention, which the inclusive cursor reads again and de-duplication drops.
		f.addMessage("MsgOther000000001", randomID, adaID, "outage in another channel", now.Add(3*time.Second))
		f.addMessage("MsgAll00000000001", salesID, adaID, "@all an announcement", now.Add(3*time.Second), "all")
		f.addMessage("MsgKeyword0000001", salesID, adaID, "Is there an OUTAGE?", now.Add(4*time.Second))
		f.mu.Lock()
		f.messages = append(f.messages, map[string]any{"_id": "MsgSystem00000001", "rid": salesID, "t": "uj", "msg": "outage", "ts": now.Add(5 * time.Second).Format(time.RFC3339Nano), "u": map[string]any{"_id": adaID}})
		f.mu.Unlock()
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, conditionMention, events[0].Facts["condition"])
	assert.Equal(t, "Ada Lovelace", events[0].Facts["author"])
	assert.Equal(t, "#sales", events[0].Facts["channel"])
	assert.Equal(t, "hey @marmot.bot, the numbers?", events[0].Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: "sales", Name: "MsgMention0000001"}, events[0].Target)
	assert.Equal(t, conditionKeyword, events[1].Facts["condition"])
	assert.Equal(t, "outage", events[1].Facts["keyword"])
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		assert.NotContains(t, string(raw), trapEmail)
		assert.NotContains(t, string(raw), trapDMText)
	}
}

func TestMessagePostedWatchesPrivateGroupsThroughTheirHistory(t *testing.T) {
	f := newFake(t)
	now := f.now
	s := &Source{noWait: true, now: func() time.Time { return now }, tick: 10 * time.Millisecond}
	events, err := watch(t, s, config(f, map[string]any{"include_private": true}), map[string]any{"channels": []string{"#leadership"}, "mentions": false, "keywords": []string{"budget"}}, 1, func() {
		f.addMessage("MsgLeader00000001", leaderID, adaID, "Budget review", now.Add(time.Second))
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "#leadership", events[0].Facts["channel"])
}

func TestMessagePostedRefusesAChannelThePipelineDoesNotCatalogue(t *testing.T) {
	f := newFake(t)
	_, err := watch(t, f.source(), config(f, nil), map[string]any{"channels": []string{"#leadership"}}, 1, nil)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = watch(t, f.source(), config(f, nil), map[string]any{"channels": []string{"#sales"}, "mentions": false}, 1, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestNoMentionsBreaksEveryMention(t *testing.T) {
	for _, in := range []string{"@all", "@here", "@ada", "@marmot.bot", "hi @all and @here"} {
		out := noMentions(in)
		assert.NotRegexp(t, `@[a-z]`, out, in)
		assert.Equal(t, in, restoreMentions(out))
	}
	assert.Equal(t, fmt.Sprintf("a@%sb.c", wordJoiner), noMentions("a@b.c"))
	assert.Equal(t, wordJoiner+"/giphy", noCommand("/giphy"))
	assert.Equal(t, "hi /giphy", noCommand("hi /giphy"))
}
