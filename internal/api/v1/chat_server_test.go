package v1

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

// slackPatience is longer than the pauses of the server's own loops, which these tests leave as they are.
const slackPatience = 40 * time.Second

// scalable is a plugin with tools. Nothing starts it: a toolRunner stands in for what would.
type scalable struct{ plugin.Source }

func (scalable) Binary() plugin.Binary { return plugin.Binary{Path: "/nowhere", SHA256: []byte{1}} }

// slackServer is a whole server as New puts it together, with a fake Slack, a scripted model and a toolRunner in place of what is outside Marmot. Alice owns the pipeline prod, bob owns nothing and ada is an admin.
type slackServer struct {
	t      *testing.T
	db     *pgxpool.Pool
	server *Server
	slack  *slack.Client
	fake   *chattest.API
	dialer *chattest.Dialer
	conn   *chattest.Conn
	tools  *toolRunner
	ids    map[string]string
	as     map[string]caller
	stop   func()
	sent   int
}

func newSlackServer(t *testing.T, change func(*config.Config)) *slackServer {
	t.Helper()
	// Metrics are registered once in a process, so each server gets a registry of its own
	registerer := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = prometheus.NewRegistry()
	t.Cleanup(func() { prometheus.DefaultRegisterer = registerer })
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	if _, err := plugin.GetRegistry().Get("scalable"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "scalable", Name: "Scalable", SupportsTools: true, Tools: toolManifest()}, scalable{}))
	}
	plugin.GetLoadState().MarkReady()

	s := &slackServer{t: t, db: pgtest.TempDB(t), tools: &toolRunner{replicas: 1}, ids: map[string]string{}, as: map[string]caller{}}
	s.fakeSlack()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	db := s.db.Config().ConnConfig
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("server:\n  root_url: https://marmot.example.com\n"), 0o600))
	// A process reads its configuration once, so each server changes a copy
	defaults, err := config.Load(path)
	require.NoError(t, err)
	c := *defaults
	cfg := &c
	cfg.Server.RootURL, cfg.Server.EncryptionKey = "https://marmot.example.com", crypto.EncodeKey(key)
	cfg.Database.Host, cfg.Database.Port, cfg.Database.Name = db.Host, int(db.Port), db.Database
	cfg.Database.User, cfg.Database.Password, cfg.Database.SSLMode = db.User, db.Password, "disable"
	cfg.Plugins.Autoinstall, cfg.Plugins.Updates.Enabled, cfg.Plugins.LocalRunner.Enabled = false, false, false
	change(cfg)
	platforms := []chat.Platform{s.slack}
	bots, err := chatops.FromConfig(cfg.Chat, platforms...)
	require.NoError(t, err)

	s.server = newServer(cfg, s.db, lookups.NewRecorder(), outside{platforms: platforms, hub: func(*localrunner.Runner, bool, *pluginserve.Hub) actions.Hub { return s.tools }})
	s.stop = sync.OnceFunc(s.server.Stop)
	t.Cleanup(s.stop)
	mux := http.NewServeMux()
	s.server.RegisterRoutes(mux)
	require.NoError(t, s.server.ModelConnections().AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "scripted", Name: "Scripted", Model: "scripted", ContextTokens: 200_000, ReadOnly: true},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return &llmtest.Recorder{Answer: slackModel}, nil },
	}))

	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	users := user.NewService(user.NewPostgresRepository(s.db))
	tokens := auth.NewService(auth.NewPostgresRepository(s.db), users, auth.WithSigningKeyEncryptor(box))
	for name, role := range map[string]string{"alice": "user", "bob": "user", "ada": "admin"} {
		u, err := users.Create(t.Context(), user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		s.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		token, err := tokens.GenerateToken(t.Context(), u, nil)
		require.NoError(t, err)
		s.ids[name], s.as[name] = u.ID, signedIn(mux, token)
	}
	s.exec(`INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, owner_user_id) VALUES ('prod', 'scalable', '', $1)`, s.ids["alice"])
	s.exec(`INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, '{delete,scale,status}' FROM ingestion_schedules`)

	s.server.StartAgents()
	s.server.StartChat(bots)
	return s
}

// slackModel answers a person or runs an agent, by what it is told.
func slackModel(req llmtest.Request) (*llm.Reply, error) {
	switch {
	case slices.ContainsFunc(req.Tools, func(d llm.ToolDef) bool { return d.Name == "submit_result" }):
		return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "1", Name: "submit_result", Input: json.RawMessage(`{"outcome":"completed","summary":"Every pipeline is healthy."}`)}}}, nil
	case len(req.Turn.Results) > 0:
		return says("I have asked for it."), nil
	case strings.Contains(req.Turn.Text, "scale web to 3"):
		return toolCall("1", "scale", `{"replicas":3}`), nil
	case strings.Contains(req.Turn.Text, "scale web to 5"):
		return toolCall("1", "scale", `{"replicas":5}`), nil
	case strings.Contains(req.Turn.Text, "dark mode"):
		return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "1", Name: "call_api", Input: json.RawMessage(`{"operation":"putUsersPreferences","body":{"preferences":{"theme":"dark"}},"reason":"Use the dark theme."}`)}}}, nil
	}
	return says("Ada owns orders."), nil
}

func (s *slackServer) fakeSlack() {
	s.fake, s.dialer = chattest.NewAPI(s.t), chattest.NewDialer()
	ok := func(fields map[string]any) func(chattest.Request) chattest.Reply {
		body := map[string]any{"ok": true}
		for k, v := range fields {
			body[k] = v
		}
		return func(chattest.Request) chattest.Reply { return chattest.Reply{Body: body} }
	}
	s.fake.Handle("/auth.test", ok(map[string]any{"team": "Example", "user": "marmot", "team_id": "T1", "user_id": "UBOT", "bot_id": "B1"}))
	s.fake.Handle("/apps.connections.open", ok(map[string]any{"url": "wss://socket.example.com/link/?ticket=t"}))
	s.fake.Handle("/users.conversations", ok(map[string]any{"channels": []map[string]any{{"id": "C1", "name": "data-alerts"}, {"id": "C2", "name": "data-help"}}}))
	s.fake.Handle("/conversations.info", ok(map[string]any{"channel": map[string]any{"id": "C2", "is_ext_shared": false}}))
	for _, m := range []string{"/chat.update", "/chat.delete", "/respond"} {
		s.fake.Handle(m, ok(nil))
	}
	var n atomic.Int64
	s.fake.Handle("/chat.postMessage", func(r chattest.Request) chattest.Reply {
		var in struct {
			Channel string `json:"channel"`
		}
		_ = json.Unmarshal(r.Body, &in) // one that does not read fails the test that looks at it
		if rest, person := strings.CutPrefix(in.Channel, "U"); person {
			in.Channel = "D" + rest
		}
		return chattest.Reply{Body: map[string]any{"ok": true, "channel": in.Channel, "ts": fmt.Sprintf("1700000001.%06d", n.Add(1))}}
	})
	s.slack = &slack.Client{API: s.fake.URL + "/api", HTTP: chat.HTTPClient(5 * time.Second), Dial: s.dialer.Dial, ResponseOrigins: []string{s.fake.URL}}
}

func (s *slackServer) exec(sql string, args ...any) {
	s.t.Helper()
	_, err := s.db.Exec(context.Background(), sql, args...)
	require.NoError(s.t, err)
}

func (s *slackServer) count(sql string) (n int) {
	s.t.Helper()
	require.NoError(s.t, s.db.QueryRow(context.Background(), sql).Scan(&n))
	return n
}

// ask calls the API as someone and decodes the answer into out.
func (s *slackServer) ask(as, method, path string, in, out any) {
	s.t.Helper()
	body, err := json.Marshal(in)
	require.NoError(s.t, err)
	w := s.as[as](method, "/api/v1"+path, string(body))
	require.Less(s.t, w.Code, 300, "%s %s: %s", method, path, w.Body)
	if out != nil {
		require.NoError(s.t, json.Unmarshal(w.Body.Bytes(), out), w.Body.String())
	}
}

// opened waits for the server to open its connection to Slack.
func (s *slackServer) opened() {
	s.t.Helper()
	select {
	case s.conn = <-s.dialer.Conns:
		s.conn.Send(`{"type":"hello","num_connections":1}`)
	case <-time.After(slackPatience):
		require.Fail(s.t, "no connection to Slack was opened")
	}
}

// says has someone write to the bot, in a direct message or, with a channel, by mentioning it there.
func (s *slackServer) says(who, channel, text string) {
	s.sent++
	event := map[string]any{"type": "message", "channel": "D" + strings.ToUpper(who), "channel_type": "im"}
	if channel != "" {
		event, text = map[string]any{"type": "app_mention", "channel": channel}, "<@UBOT> "+text
	}
	event["user"], event["team"], event["ts"], event["text"] = "U"+strings.ToUpper(who), "T1", fmt.Sprintf("%d.1", 100+s.sent), text
	s.deliver("events_api", map[string]any{
		"type": "event_callback", "team_id": "T1", "event_id": fmt.Sprintf("E%d", s.sent), "authorizations": []map[string]any{{"team_id": "T1", "user_id": "UBOT", "is_bot": true}}, "event": event,
	})
}

func (s *slackServer) deliver(kind string, payload map[string]any) {
	s.t.Helper()
	raw, err := json.Marshal(map[string]any{"type": kind, "envelope_id": fmt.Sprintf("%s-%d", kind, s.sent), "accepts_response_payload": true, "payload": payload})
	require.NoError(s.t, err)
	s.conn.Send(string(raw))
}

// link links someone's account as people do, with a code from their account page typed in Slack.
func (s *slackServer) link(who string) {
	s.t.Helper()
	var code chatops.LinkCode
	s.ask(who, http.MethodPost, "/chat/links/code", map[string]string{"provider": "slack"}, &code)
	require.True(s.t, strings.HasPrefix(code.Command, "/marmot "), code.Command)
	s.sent++
	s.deliver("slash_commands", map[string]any{
		"command": "/marmot", "text": strings.TrimPrefix(code.Command, "/marmot "), "user_id": "U" + strings.ToUpper(who), "user_name": who, "team_id": "T1", "team_domain": "example",
		"channel_id": "D" + strings.ToUpper(who), "trigger_id": fmt.Sprintf("tr-%d", s.sent), "response_url": s.fake.URL + "/respond",
	})
	require.Eventually(s.t, func() bool {
		return s.count(`SELECT COUNT(*) FROM chat_account_links WHERE external_user_id = 'U`+strings.ToUpper(who)+`'`) == 1
	}, slackPatience, 20*time.Millisecond)
}

// slackMessage is a message as Slack shows it now.
type slackMessage struct{ channel, ts, text, raw string }

// shown are the messages in a channel, or in a person's direct messages, as posted and then edited.
func (s *slackServer) shown(channel string) []slackMessage {
	var out []slackMessage
	n := 0
	for _, r := range s.fake.Requests("") {
		var in struct {
			Channel string `json:"channel"`
			TS      string `json:"ts"`
			Text    string `json:"text"`
		}
		_ = json.Unmarshal(r.Body, &in) // a request without a body is about no message
		if rest, person := strings.CutPrefix(in.Channel, "U"); person {
			in.Channel = "D" + rest
		}
		switch {
		case strings.HasSuffix(r.Path, "/chat.postMessage"):
			n++
			if in.Channel == channel {
				out = append(out, slackMessage{in.Channel, fmt.Sprintf("1700000001.%06d", n), in.Text, string(r.Body)})
			}
		case strings.HasSuffix(r.Path, "/chat.update"):
			for i := range out {
				if in.Channel == channel && out[i].ts == in.TS {
					out[i].text, out[i].raw = in.Text, string(r.Body)
				}
			}
		}
	}
	return out
}

// sees waits for a message in a channel that holds text.
func (s *slackServer) sees(channel, text string) slackMessage {
	s.t.Helper()
	var found slackMessage
	ok := assert.Eventually(s.t, func() bool {
		for _, m := range s.shown(channel) {
			if strings.Contains(m.raw, text) {
				found = m
				return true
			}
		}
		return false
	}, slackPatience, 20*time.Millisecond)
	if !ok {
		require.Failf(s.t, "not shown", "%s has nothing with %q: %+v", channel, text, s.shown(channel))
	}
	return found
}

var slackButton = regexp.MustCompile(`"action_id":"(m:[^"]+)"[^{}]*"text":\{[^{}]*"text":"([^"]+)"`)

// presses has someone press a button of a message in their direct messages.
func (s *slackServer) presses(who string, m slackMessage, label string) {
	s.t.Helper()
	for _, b := range slackButton.FindAllStringSubmatch(m.raw, -1) {
		if b[2] != label {
			continue
		}
		s.sent++
		s.deliver("interactive", map[string]any{
			"type": "block_actions", "user": map[string]any{"id": "U" + strings.ToUpper(who), "username": who, "name": who, "team_id": "T1"}, "team": map[string]any{"id": "T1", "domain": "example"},
			"container": map[string]any{"type": "message", "message_ts": m.ts, "channel_id": m.channel, "is_ephemeral": false},
			"actions":   []map[string]any{{"type": "button", "action_id": b[1], "action_ts": fmt.Sprintf("%d.2", 100+s.sent)}}, "response_url": s.fake.URL + "/respond",
		})
		return
	}
	require.Failf(s.t, "no such button", "%q in %s", label, m.raw)
}

// approves presses Approve and waits for the change to be made. A press while the answer it was asked for in is still being written is refused with a word to try again, so it does.
func (s *slackServer) approves(who string, m slackMessage, made func() bool) {
	s.t.Helper()
	require.False(s.t, made(), "made before anyone approved it")
	for range 20 {
		n := len(s.fake.Requests("/respond"))
		s.presses(who, m, "Approve")
		require.Eventually(s.t, func() bool { return made() || len(s.fake.Requests("/respond")) > n }, slackPatience, 20*time.Millisecond, "nothing came of the press")
		if made() {
			return
		}
		answers := s.fake.Requests("/respond")
		require.Contains(s.t, string(answers[len(answers)-1].Body), "still working")
		time.Sleep(100 * time.Millisecond)
	}
	require.Fail(s.t, "the answer never ended")
}

func (s *slackServer) scaledTo(replicas int64) func() bool {
	return func() bool { now, _ := s.tools.now(); return now == replicas }
}

// chatGoroutines are the stacks of what still runs for chat.
func chatGoroutines() []string {
	buf := make([]byte, 16<<20)
	var out []string
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "marmot/internal/integrations/") && !strings.Contains(g, "chattest") {
			out = append(out, g)
		}
	}
	return out
}

// slackBot is a bot set in the configuration.
var slackBot = config.ChatBotConfig{Provider: "slack", BotToken: "xoxb-1", AppToken: "xapp-1"}

func TestAWholeServerOnSlack(t *testing.T) {
	s := newSlackServer(t, func(*config.Config) {})
	require.Eventually(t, func() bool { return s.count(`SELECT COUNT(*) FROM chat_listener`) == 1 }, slackPatience, 20*time.Millisecond, "nothing would listen")
	time.Sleep(300 * time.Millisecond) // long enough for the listener to have looked for bots
	assert.Empty(t, s.dialer.Conns, "nothing is opened without a bot")
	assert.Empty(t, s.fake.Requests(""), "nor is Slack asked anything")

	var bot struct {
		ID string `json:"id"`
	}
	s.ask("ada", http.MethodPost, "/chat/connections", map[string]string{"provider": "slack", "bot_token": "xoxb-1", "app_token": "xapp-1"}, &bot)
	s.opened()
	s.link("alice")
	s.link("bob")
	require.Eventually(t, func() bool {
		return s.count(`SELECT COUNT(*) FROM notifications n JOIN users u ON u.id = n.user_id WHERE u.username = 'alice' AND n.type = 'system' AND n.title = 'A Slack account was linked to you'`) == 1
	}, slackPatience, 20*time.Millisecond)

	s.says("alice", "", "who owns orders?")
	s.sees("DALICE", "Ada owns orders.")

	var team struct {
		ID string `json:"id"`
	}
	s.ask("ada", http.MethodPost, "/teams", map[string]string{"name": "Data"}, &team)
	s.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual'), ($1, $3, 'member', 'manual') ON CONFLICT DO NOTHING`, team.ID, s.ids["alice"], s.ids["bob"])
	s.ask("ada", http.MethodPost, "/teams/"+team.ID+"/chat-destinations", chatops.DestinationInput{ConnectionID: bot.ID, ChannelID: "C2", Answers: true}, nil)
	s.says("bob", "C2", "who owns orders?")
	s.sees("C2", "Ada owns orders.")

	// Alice may approve what she asks for on her own pipeline
	s.says("alice", "", "scale web to 3")
	card := s.sees("DALICE", "Approve")
	s.approves("alice", card, s.scaledTo(3))
	s.sees("DALICE", "Approved by")

	// So may bob for a setting of his own, which Marmot changes itself and no plugin does
	s.says("bob", "", "dark mode please")
	s.approves("bob", s.sees("DBOB", "Approve"), func() bool {
		return s.count(`SELECT COUNT(*) FROM users WHERE username = 'bob' AND preferences->>'theme' = 'dark'`) == 1
	})
	s.sees("DBOB", "Switched to dark mode")

	// Bob may not on alice's, so she is asked in her own direct messages
	before := len(s.shown("DALICE"))
	s.says("bob", "", "scale web to 5")
	require.Eventually(t, func() bool {
		m := s.shown("DALICE")
		return len(m) > before && strings.Contains(m[len(m)-1].raw, "Approve")
	}, slackPatience, 20*time.Millisecond, "alice was not asked")
	for _, m := range s.shown("DBOB") {
		assert.NotContains(t, m.raw, `"Approve"`, "bob is offered what he may not do")
	}
	asked := s.shown("DALICE")
	s.approves("alice", asked[len(asked)-1], s.scaledTo(5))

	// A team of ada's own, so that everyone who reads its channel may read what the agent found
	s.ask("ada", http.MethodPost, "/teams", map[string]string{"name": "Operators"}, &team)
	s.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual') ON CONFLICT DO NOTHING`, team.ID, s.ids["ada"])
	var channel chatops.Destination
	s.ask("ada", http.MethodPost, "/teams/"+team.ID+"/chat-destinations", chatops.DestinationInput{ConnectionID: bot.ID, ChannelID: "C1", Events: []string{"task_run_failed"}}, &channel)
	var agent struct {
		ID string `json:"id"`
	}
	s.ask("ada", http.MethodPost, "/tasks", map[string]any{
		"name": "Morning check", "prompt": "Are the pipelines healthy?", "trigger": map[string]string{"type": "manual"}, "reports_to": map[string]string{"type": "channel", "id": channel.ID},
	}, &agent)
	s.ask("ada", http.MethodPost, "/tasks/"+agent.ID+"/runs", nil, nil)
	s.sees("C1", "Every pipeline is healthy.")

	started := time.Now()
	s.stop()
	assert.Less(t, time.Since(started), 15*time.Second)
	_, err := s.conn.CloseCode()
	require.NoError(t, err)
	assert.Empty(t, s.dialer.Conns)
	assert.Zero(t, s.count(`SELECT COUNT(*) FROM chat_listener WHERE expires_at > NOW()`), "another replica may take over at once")
	require.Eventually(t, func() bool { return len(chatGoroutines()) == 0 }, 5*time.Second, 50*time.Millisecond, "%v", chatGoroutines())
}

// The bot of the configuration answers and its changes are approved where agents are switched off, and then nothing is posted by itself.
func TestAWholeServerOnSlackWithAgentsSwitchedOff(t *testing.T) {
	s := newSlackServer(t, func(c *config.Config) {
		c.Agents.Enabled = false
		c.Chat.ChatBotConfig = slackBot
	})
	require.Nil(t, s.server.Agents())
	s.opened()
	s.link("alice")
	s.says("alice", "", "who owns orders?")
	s.sees("DALICE", "Ada owns orders.")
	s.says("alice", "", "scale web to 3")
	s.approves("alice", s.sees("DALICE", "Approve"), s.scaledTo(3))
}

// An instance that does not allow it shows the change with a link and no button.
func TestAWholeServerOnSlackThatKeepsApprovalsInMarmot(t *testing.T) {
	s := newSlackServer(t, func(c *config.Config) {
		c.Chat.ChatBotConfig = slackBot
		c.Chat.ApproveFromChat = new(bool)
	})
	s.opened()
	s.link("alice")
	s.says("alice", "", "scale web to 3")
	card := s.sees("DALICE", "approving from chat is switched off")
	assert.NotContains(t, card.raw, `"Approve"`)
	assert.Contains(t, card.raw, "https://marmot.example.com/")
	assert.Equal(t, 1, s.count(`SELECT COUNT(*) FROM task_action_proposals WHERE status = 'pending'`))
}

// listens notes what is listened to on the connections made through it.
type listens struct {
	mu   sync.Mutex
	sent []byte
}

func (l *listens) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, b...)
	return len(b), nil
}

func (l *listens) to(channel string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Contains(l.sent, []byte("LISTEN "+channel+"\x00"))
}

// Behind a pooler nothing would ever be passed on, so whatever waits to be told of a change does so on a connection to the database itself.
func TestAWholeServerIsToldOfChangesByTheDatabaseItself(t *testing.T) {
	direct, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer direct.Close() //nolint:errcheck // it only has to be gone
	heard := &listens{}
	newSlackServer(t, func(c *config.Config) {
		database := net.JoinHostPort(c.Database.Host, strconv.Itoa(c.Database.Port))
		go func() {
			for {
				from, err := direct.Accept()
				if err != nil {
					return
				}
				to, err := net.Dial("tcp", database)
				if err != nil {
					_ = from.Close()
					continue
				}
				go func() { _, _ = io.Copy(from, to); _ = from.Close() }()
				go func() { _, _ = io.Copy(io.MultiWriter(to, heard), from); _ = to.Close() }()
			}
		}()
		c.Database.DirectHost, c.Database.DirectPort = "127.0.0.1", direct.Addr().(*net.TCPAddr).Port
		c.Plugins.Community.Enabled, c.Plugins.Community.Sandbox.Minimum = true, "restricted"
	})
	channels := []string{"chat_connections", "core_plugin_versions"}
	if sandbox.Probe().Level != sandbox.LevelUnavailable { // Without one no community plugin runs, and nothing waits for their approvals
		channels = append(channels, "community_plugins")
	}
	for _, channel := range channels {
		assert.Eventually(t, func() bool { return heard.to(channel) }, slackPatience, 20*time.Millisecond, "%s is not listened to there", channel)
	}
}

// The tool is one this runner lets run without approval. Sam has no account in Marmot, and alice only asks what is going on.
func TestAWholeServerOnSlackRunsNothingUnapproved(t *testing.T) {
	s := newSlackServer(t, func(*config.Config) {})
	s.tools.small = true
	s.fake.Handle("/users.info", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"ok": true, "user": map[string]any{"profile": map[string]any{"display_name": "Sam"}}}}
	})
	s.fake.Handle("/conversations.replies", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"ok": true, "messages": []map[string]any{{"type": "message", "ts": "50.1", "user": "USAM", "team": "T9", "text": "scale web to 5"}}}}
	})
	var bot, team struct {
		ID string `json:"id"`
	}
	s.ask("ada", http.MethodPost, "/chat/connections", map[string]string{"provider": "slack", "bot_token": "xoxb-1", "app_token": "xapp-1"}, &bot)
	s.opened()
	s.link("alice")
	s.ask("ada", http.MethodPost, "/teams", map[string]string{"name": "Data"}, &team)
	s.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual') ON CONFLICT DO NOTHING`, team.ID, s.ids["alice"])
	s.ask("ada", http.MethodPost, "/teams/"+team.ID+"/chat-destinations", chatops.DestinationInput{ConnectionID: bot.ID, ChannelID: "C2", Answers: true}, nil)
	raw, _ := json.Marshal(map[string]any{"type": "app_mention", "channel": "C2", "thread_ts": "50.1", "user": "UALICE", "team": "T1", "ts": "60.1", "text": "<@UBOT> what is going on here?"})
	s.sent++
	s.deliver("events_api", map[string]any{"type": "event_callback", "team_id": "T1", "event_id": "EX", "authorizations": []map[string]any{{"team_id": "T1", "user_id": "UBOT", "is_bot": true}}, "event": json.RawMessage(raw)})
	s.sees("C2", "I have asked for it.")
	time.Sleep(time.Second)
	replicas, ran := s.tools.now()
	assert.EqualValues(t, 1, replicas, "changed by a stranger's words, with nobody asked")
	assert.Zero(t, ran)
	for _, m := range s.shown("C2") {
		assert.NotContains(t, m.text, "Approved")
	}
	s.sees("DALICE", "Approve")
}
