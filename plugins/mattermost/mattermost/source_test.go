package mattermost

import (
	"context"
	"encoding/json"
	"fmt"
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
	testToken = "mm-test-token-never-logged-000000"
	origin    = "task_run:3f2a7c1e-0000-4000-8000-000000000001"

	botID   = "bot0000000000000000000000a"
	adaID   = "ada0000000000000000000000a"
	acmeID  = "acme000000000000000000000a"
	opsID   = "ops0000000000000000000000a"
	salesID = "sales00000000000000000000a"
)

// fakeMM answers the REST API v4 endpoints the plugin calls, from a server with two teams the bot is in, the channels it belongs to and the posts made in them.
type fakeMM struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	teams    []map[string]any
	channels map[string][]map[string]any
	posts    map[string]map[string]any
	order    []string
	paths    []string
	deleted  []string
	limited  int
	nextID   int
	// forbidPosts fails any read of a channel's posts, to show discovery never makes one.
	forbidPosts bool
}

func newFake(t *testing.T) *fakeMM {
	f := &fakeMM{t: t, posts: map[string]map[string]any{}, nextID: 100}
	f.teams = []map[string]any{
		{"id": acmeID, "name": "acme", "display_name": "Acme Corp", "description": "The \ncompany", "type": "O", "create_at": 1700000000000},
		{"id": opsID, "name": "ops", "display_name": "Ops", "type": "I", "create_at": 1700000001000},
		{"id": "gone000000000000000000000a", "name": "gone", "display_name": "Gone", "type": "O", "delete_at": 1700000009000},
	}
	long := strings.Repeat("h", 700)
	f.channels = map[string][]map[string]any{
		acmeID: {
			{"id": salesID, "team_id": acmeID, "type": "O", "name": "sales", "display_name": "Sales", "purpose": "Daily\nnumbers", "header": long, "creator_id": adaID, "create_at": 1700000100000},
			{"id": "townsq0000000000000000000a", "team_id": acmeID, "type": "O", "name": "town-square", "display_name": "Town Square", "create_at": 1700000000500},
			{"id": "leader0000000000000000000a", "team_id": acmeID, "type": "P", "name": "leadership", "display_name": "Leadership", "creator_id": adaID, "create_at": 1700000200000},
			{"id": "oldlch0000000000000000000a", "team_id": acmeID, "type": "O", "name": "old-launch", "display_name": "Old launch", "delete_at": 1700000300000, "create_at": 1700000250000},
			{"id": "dm00000000000000000000000a", "team_id": "", "type": "D", "name": botID + "__" + adaID, "display_name": ""},
			{"id": "gm00000000000000000000000a", "team_id": "", "type": "G", "name": "0123456789abcdef0123456789abcdef01234567", "display_name": "a, b, c"},
		},
		opsID: {
			{"id": "opstsq0000000000000000000a", "team_id": opsID, "type": "O", "name": "town-square", "display_name": "Town Square", "create_at": 1700000001500},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMM) channel(id string) map[string]any {
	for _, list := range f.channels {
		for _, ch := range list {
			if ch["id"] == id {
				return ch
			}
		}
	}
	return nil
}

// addPost records a post as if someone made it in Mattermost.
func (f *fakeMM) addPost(id, channelID, userID, message string, at int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts[id] = map[string]any{"id": id, "channel_id": channelID, "user_id": userID, "message": message, "type": "", "create_at": at, "update_at": at, "edit_at": int64(0), "delete_at": int64(0), "props": map[string]any{}}
	f.order = append(f.order, id)
}

func (f *fakeMM) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/api/v4")
	f.paths = append(f.paths, r.Method+" "+p)
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func() {
		reply(http.StatusNotFound, map[string]any{"id": "app.not_found", "message": "Not found", "status_code": 404})
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		reply(http.StatusUnauthorized, map[string]any{"id": "api.context.session_expired.app_error", "message": "Invalid or expired session"})
		return
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("X-Ratelimit-Reset", "1")
		reply(http.StatusTooManyRequests, map[string]any{"message": "slow down"})
		return
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case r.Method == "GET" && p == "/users/me":
		reply(200, map[string]any{"id": botID, "username": "marmot", "email": "bot@example.com"})
	case r.Method == "GET" && p == "/config/client":
		reply(200, map[string]any{"SiteURL": "https://chat.example.com/"})
	case r.Method == "GET" && p == "/users/me/teams":
		reply(200, f.teams)
	case r.Method == "GET" && len(parts) == 5 && parts[0] == "users" && parts[2] == "teams" && parts[4] == "channels":
		assert.Equal(f.t, "true", r.URL.Query().Get("include_deleted"))
		list := f.channels[parts[3]]
		if list == nil {
			list = []map[string]any{}
		}
		reply(200, list)
	case r.Method == "POST" && p == "/users/ids":
		var ids []string
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&ids))
		var out []map[string]any
		for _, id := range ids {
			if id == adaID {
				out = append(out, map[string]any{"id": adaID, "username": "ada", "first_name": "Ada", "last_name": "Lovelace", "email": "ada@example.com", "phone": "+44 0000"})
			}
		}
		reply(200, out)
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "users":
		if parts[1] == adaID {
			reply(200, map[string]any{"id": adaID, "username": "ada", "first_name": "Ada", "last_name": "Lovelace"})
			return
		}
		notFound()
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "channels":
		if ch := f.channel(parts[1]); ch != nil {
			reply(200, ch)
			return
		}
		notFound()
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "teams":
		for _, t := range f.teams {
			if t["id"] == parts[1] {
				reply(200, t)
				return
			}
		}
		notFound()
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "channels" && parts[2] == "posts":
		assert.False(f.t, f.forbidPosts, "discovery never reads a message")
		var since int64
		_, _ = fmt.Sscan(r.URL.Query().Get("since"), &since)
		out := map[string]any{}
		var order []string
		for i := len(f.order) - 1; i >= 0; i-- {
			post := f.posts[f.order[i]]
			if post["channel_id"] == parts[1] && post["update_at"].(int64) >= since {
				out[f.order[i]] = post
				order = append(order, f.order[i])
			}
		}
		reply(200, map[string]any{"order": order, "posts": out})
	case r.Method == "POST" && p == "/posts":
		var body map[string]any
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.nextID++
		id := fmt.Sprintf("post%022d", f.nextID)
		body["id"], body["user_id"], body["create_at"], body["update_at"], body["edit_at"], body["delete_at"] = id, botID, int64(1733300000000), int64(1733300000000), int64(0), int64(0)
		f.posts[id] = body
		f.order = append(f.order, id)
		reply(201, body)
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "posts":
		post, ok := f.posts[parts[1]]
		if !ok || post["delete_at"] != int64(0) {
			notFound()
			return
		}
		reply(200, post)
	case r.Method == "DELETE" && len(parts) == 2 && parts[0] == "posts":
		post, ok := f.posts[parts[1]]
		if !ok {
			notFound()
			return
		}
		post["delete_at"] = int64(1733300001000)
		f.deleted = append(f.deleted, parts[1])
		reply(200, map[string]any{"status": "OK"})
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, p)
		notFound()
	}
}

func (f *fakeMM) source() *Source { return &Source{noWait: true} }

func config(f *fakeMM, extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func byName(assets []pluginsdk.Asset) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range assets {
		out[a.Type+":"+*a.Name+":"+fmt.Sprint(a.Metadata["team"])] = a
	}
	return out
}

func TestDiscoverCataloguesTeamsAndPublicChannelsWithoutReadingMessages(t *testing.T) {
	f := newFake(t)
	f.forbidPosts = true
	res, err := f.source().Discover(context.Background(), config(f, nil))
	require.NoError(t, err)

	got := byName(res.Assets)
	require.Len(t, got, 5, "acme and ops, sales and two town squares; private, archived, deleted-team and direct ones left out")
	acme := got["Team:Acme Corp:<nil>"]
	assert.Equal(t, "The company", *acme.Description)
	assert.Equal(t, map[string]any{"team_id": acmeID, "name": "acme", "open": true, "url": "https://chat.example.com/acme", "created_at": "2023-11-14T22:13:20Z"}, acme.Metadata)
	assert.Equal(t, false, got["Team:Ops:<nil>"].Metadata["open"])

	sales := got["Channel:Sales:acme"]
	assert.Equal(t, "mrn://asset/channel/mattermost/"+acmeID+"."+salesID, *sales.MRN)
	assert.Equal(t, "Daily numbers", *sales.Description)
	assert.Equal(t, "sales", sales.Metadata["name"])
	assert.Equal(t, false, sales.Metadata["private"])
	assert.Equal(t, false, sales.Metadata["archived"])
	assert.Equal(t, "Ada Lovelace", sales.Metadata["created_by"], "the creator by display name only")
	assert.Len(t, sales.Metadata["header"], maxHeaderBytes)
	assert.Equal(t, "https://chat.example.com/acme/channels/sales", sales.Metadata["url"])
	for _, a := range res.Assets {
		for k := range a.Metadata {
			assert.NotContains(t, []string{"member_count", "email", "phone"}, k)
		}
	}
	_, hasCreator := got["Channel:Town Square:acme"].Metadata["created_by"]
	assert.False(t, hasCreator, "a channel without a creator has none")

	assert.Len(t, res.Lineage, 3)
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
		assert.Contains(t, e.Source, "mrn://asset/team/mattermost/")
	}
	for _, p := range f.paths {
		assert.NotContains(t, p, "/posts", "discovery never reads or writes a post")
	}
}

func TestDiscoverIncludesPrivateAndArchivedOnlyWhenAskedAndFiltersTeamsAndChannels(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), config(f, map[string]any{"include_private": true, "skip_archived": false, "teams": []any{"ACME"}, "exclude_channels": []any{"town-*"}}))
	require.NoError(t, err)
	got := byName(res.Assets)
	assert.Len(t, got, 4)
	assert.Equal(t, true, got["Channel:Leadership:acme"].Metadata["private"])
	assert.Equal(t, true, got["Channel:Old launch:acme"].Metadata["archived"])
	for k := range got {
		assert.NotContains(t, k, ", ", "a group message is never catalogued")
	}

	_, err = f.source().Discover(context.Background(), config(f, map[string]any{"teams": []any{"acme", "sales-team"}}))
	assert.ErrorContains(t, err, "not in team sales-team")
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

func TestDiscoverFailsOnABadToken(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "token": "wrong"})
	assert.ErrorContains(t, err, "401")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestValidateChecksTheConfig(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"url": "chat.example.com", "token": "x"})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "https://chat.example.com"})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "https://chat.example.com", "token": "x", "tools": map[string]any{"channels": []any{"acme/#sales["}}})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "https://chat.example.com/api/v4/", "token": "x", "tools": map[string]any{"channels": []any{"acme/#sales", "#alerts-*"}}})
	assert.NoError(t, err)
	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "https://chat.example.com/api/v4/", "token": "x"})
	require.NoError(t, err)
	assert.Equal(t, "https://chat.example.com", cfg.URL)
	assert.True(t, cfg.SkipArchived)
	assert.False(t, cfg.IncludePrivate)
}

func TestTheManifestsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:a@example.com", Origin: origin}
}

var allowSales = map[string]any{"tools": map[string]any{"channels": []any{"acme/#sales", "#leadership"}}}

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
	req := request(toolSendMessage, map[string]any{"channel": "#sales", "text": "hello"})
	_, err := s.PlanTool(context.Background(), config(f, nil), req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "nothing is allowed without tools.channels: %v", err)

	cfg := config(f, allowSales)
	for ref, want := range map[string]codes.Code{
		"#town-square":     codes.InvalidArgument, // two teams have one
		"ops/#town-square": codes.PermissionDenied,
		"#old-launch":      codes.PermissionDenied, // archived
		"#leadership":      codes.PermissionDenied, // private, and the pipeline leaves private channels out
		"#nowhere":         codes.NotFound,
	} {
		_, err := s.PlanTool(context.Background(), cfg, request(toolSendMessage, map[string]any{"channel": ref, "text": "x"}))
		assert.Equal(t, want, status.Code(err), "%s: %v", ref, err)
	}
	assert.Empty(t, f.order, "nothing was posted")
}

func TestSendMessageMentionsNobodyAndItsDeleteCanBeUndone(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	res := run(t, s, cfg, request(toolSendMessage, map[string]any{"channel": "#sales", "text": "Figures are in, @channel @ada"}))
	assert.Equal(t, "acme/#sales", res.Target)
	require.Len(t, f.order, 1)
	posted := f.posts[f.order[0]]
	assert.Equal(t, salesID, posted["channel_id"])
	msg := posted["message"].(string)
	assert.Contains(t, msg, "@\u2060channel @\u2060ada")
	assert.NotContains(t, msg, "@channel")
	assert.Contains(t, msg, "_Sent by a Marmot task (run 3f2a7c1e-0000-4000-8000-000000000001)_")
	props := posted["props"].(map[string]any)
	assert.Equal(t, true, props["disable_group_highlight"])
	assert.Equal(t, origin, props[propOrigin])
	assert.Equal(t, "Figures are in, @channel @ada", props[propText])

	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteMessage, res.Undo.Tool)
	del := run(t, s, cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []string{f.order[0]}, f.deleted)
	require.NotNil(t, del.Undo)
	assert.Equal(t, map[string]any{"channel": "acme/#sales", "text": "Figures are in, @channel @ada"}, del.Undo.Params)

	_, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, codes.NotFound, status.Code(err), "a deleted post cannot be deleted again")
}

func TestPostReportPostsAnAttachmentWithFields(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	res := run(t, s, cfg, request(toolPostReport, map[string]any{
		"channel": "acme/#sales", "title": "Sales, 4 December", "body": "Up on last week, @all", "fields": "Orders: 1,204\nRevenue: £50k", "url": "https://marmot.example.com/runs/1",
	}))
	posted := f.posts[f.order[0]]
	assert.Equal(t, "", posted["message"])
	props := posted["props"].(map[string]any)
	assert.Equal(t, postReport, props[propKind])
	att := props["attachments"].([]any)[0].(map[string]any)
	assert.Equal(t, "Sales, 4 December", att["title"])
	assert.Equal(t, "https://marmot.example.com/runs/1", att["title_link"])
	assert.Equal(t, "Up on last week, @\u2060all", att["text"])
	assert.Contains(t, att["footer"], "Sent by a Marmot task")
	assert.Len(t, att["fields"], 2)

	plan, err := s.PlanTool(context.Background(), cfg, request(res.Undo.Tool, res.Undo.Params))
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings, "a report cannot be posted again from its text")

	_, err = s.PlanTool(context.Background(), cfg, request(toolPostReport, map[string]any{"channel": "#sales", "title": "x", "body": "y", "fields": "no colon"}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestPrivateChannelsTheRunnerAllowsGetAWarning(t *testing.T) {
	f := newFake(t)
	cfg := config(f, map[string]any{"include_private": true, "tools": map[string]any{"channels": []any{"#leadership"}}})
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
	f.channels[acmeID][0]["id"] = "sales2" + strings.Repeat("0", 20)
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.order)
}

func TestDeleteRefusesAnotherPostOrAWrongReceipt(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := config(f, allowSales)
	someone := "zzz0000000000000000000000a"
	f.addPost(someone, salesID, adaID, "mine", 1733300000000)

	_, err := s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": salesID, "message_id": someone, "receipt": strings.Repeat("0", 32)}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	// Even with the token's receipt, a post the account did not write is refused.
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": salesID, "message_id": someone, "receipt": receipt(testToken, salesID, someone)}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	dm := "dm00000000000000000000000a"
	_, err = s.PlanTool(context.Background(), cfg, request(toolDeleteMessage, map[string]any{"channel_id": dm, "message_id": someone, "receipt": receipt(testToken, dm, someone)}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.deleted)
}

func TestReceiptsDependOnTheToken(t *testing.T) {
	assert.NotEqual(t, receipt("a", "c", "p"), receipt("b", "c", "p"))
	assert.NotEqual(t, receipt("a", "c", "p"), receipt("a", "c", "q"))
	assert.Len(t, receipt("a", "c", "p"), receiptHexLen)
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
		time.Sleep(30 * time.Millisecond)
		during()
	}
	err := <-done
	mu.Lock()
	defer mu.Unlock()
	return got, err
}

func TestMessagePostedReportsNewMentionsAndKeywordsOnce(t *testing.T) {
	f := newFake(t)
	now := time.UnixMilli(1733300000000)
	s := &Source{noWait: true, now: func() time.Time { return now }, tick: 10 * time.Millisecond}
	f.addPost("old00000000000000000000000", salesID, adaID, "@marmot from before the watch", now.UnixMilli()-1)
	events, err := watch(t, s, config(f, nil), map[string]any{"channels": []string{"acme/#sales"}, "keywords": []string{"Outage"}}, 2, func() {
		f.addPost("own00000000000000000000000", salesID, botID, "outage by the bot itself", now.UnixMilli()+1)
		f.addPost("noise0000000000000000000000"[:26], salesID, adaID, "nothing to see, @marmots", now.UnixMilli()+2)
		f.addPost("mention00000000000000000000"[:26], salesID, adaID, "hey @marmot, the numbers?", now.UnixMilli()+3)
		f.addPost("keyword00000000000000000000"[:26], salesID, adaID, "Is there an OUTAGE?", now.UnixMilli()+4)
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, conditionMention, events[0].Facts["condition"])
	assert.Equal(t, "Ada Lovelace", events[0].Facts["author"])
	assert.Equal(t, "hey @marmot, the numbers?", events[0].Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: "acme/sales", Name: "mention0000000000000000000"}, events[0].Target)
	assert.Equal(t, conditionKeyword, events[1].Facts["condition"])
	assert.Equal(t, "outage", events[1].Facts["keyword"])
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
}

func TestMessagePostedRefusesAChannelThePipelineDoesNotCatalogue(t *testing.T) {
	f := newFake(t)
	_, err := watch(t, f.source(), config(f, nil), map[string]any{"channels": []string{"#leadership"}}, 1, nil)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = watch(t, f.source(), config(f, nil), map[string]any{"channels": []string{"#sales"}, "mentions": false}, 1, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestNoMentionsBreaksEveryMention(t *testing.T) {
	assert.Equal(t, "@\u2060here and @\u2060all and a@\u2060b.c", noMentions("@here and @all and a@b.c"))
}
