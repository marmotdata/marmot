package converse

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/integrations/slack"
)

// slackBot is a ConnectionSource with one Slack workspace.
type slackBot struct{}

func (slackBot) bot() chat.Credentials {
	return chat.Credentials{Workspace: chat.Workspace{ConnectionID: "slack", Provider: "slack", WorkspaceID: "T1", OK: true}, BotToken: "fake-bot", AppToken: "fake-app", BotUserID: "UBOT"}
}

func (s slackBot) ChatWorkspaces(context.Context, string) ([]chat.Workspace, error) {
	return []chat.Workspace{s.bot().Workspace}, nil
}

func (s slackBot) ChatCredentials(context.Context, string) (*chat.Credentials, error) {
	b := s.bot()
	return &b, nil
}

// onSlack has the world listen to a fake Slack, with alice and bob linked there as UALICE and UBOB. It returns the fake and the connection events come in on.
func (w *world) onSlack() (*chattest.API, *chattest.Conn) {
	w.t.Helper()
	fake := chattest.NewAPI(w.t)
	ok := func(fields map[string]any) chattest.Reply {
		body := map[string]any{"ok": true}
		for k, v := range fields {
			body[k] = v
		}
		return chattest.Reply{Body: body}
	}
	var n atomic.Int64
	fake.Handle("/chat.postMessage", func(r chattest.Request) chattest.Reply {
		var in struct {
			Channel string `json:"channel"`
		}
		r.JSON(w.t, &in)
		if w.refuses != "" && in.Channel == w.refuses {
			return chattest.Reply{Body: map[string]any{"ok": false, "error": "cannot_dm_bot"}}
		}
		if strings.HasPrefix(in.Channel, "U") {
			in.Channel = "D" + in.Channel[1:]
		}
		return ok(map[string]any{"channel": in.Channel, "ts": fmt.Sprintf("1700000001.%06d", n.Add(1))})
	})
	for _, m := range []string{"/chat.update", "/chat.delete", "/respond"} {
		fake.Handle(m, func(chattest.Request) chattest.Reply { return ok(nil) })
	}
	fake.Handle("/conversations.info", func(chattest.Request) chattest.Reply {
		return ok(map[string]any{"channel": map[string]any{"id": "C1", "is_ext_shared": false}})
	})
	fake.Handle("/apps.connections.open", func(chattest.Request) chattest.Reply {
		return ok(map[string]any{"url": "wss://socket.example.com/link/?ticket=t"})
	})
	dialer := chattest.NewDialer()
	client := &slack.Client{API: fake.URL + "/api", HTTP: chat.HTTPClient(5 * time.Second), Dial: dialer.Dial, ResponseOrigins: []string{fake.URL}}
	bots := chatops.NewService(chatops.Config{RootURL: root}, chatops.Deps{DB: w.db, Conns: slackBot{}, Platforms: []chat.Platform{client}, Users: w.users, Teams: team.NewService(team.NewPostgresRepository(w.db)), Settings: settings.NewPostgresStore(w.db)})
	w.bots = bots
	w.svc.deps.Bots = bots
	bots.SetConversation(w.svc)
	for name, u := range w.people {
		w.exec(`INSERT INTO chat_account_links (user_id, provider, workspace_id, external_user_id) VALUES ($1, 'slack', 'T1', $2)`, u.ID, "U"+strings.ToUpper(name))
	}
	bots.Start(w.ctx)
	w.t.Cleanup(bots.Stop)
	conn, err := dialer.Accept()
	require.NoError(w.t, err)
	conn.Send(`{"type":"hello","num_connections":1}`)
	return fake, conn
}

func slackEvent(id, event string) string {
	return fmt.Sprintf(`{"type":"events_api","envelope_id":%q,"payload":{"type":"event_callback","team_id":"T1","event_id":"E-%s","authorizations":[{"team_id":"T1","user_id":"UBOT","is_bot":true}],"event":%s}}`, id, id, event)
}

func bodyOf(t *testing.T, r chattest.Request) map[string]any {
	t.Helper()
	var out map[string]any
	r.JSON(t, &out)
	return out
}

func TestAskingOnSlack(t *testing.T) {
	w := newWorld(t, says("Hello, **Alice**."), says("Hello, channel."))
	fake, conn := w.onSlack()
	message := slackEvent("e1", `{"type":"message","channel":"DALICE","channel_type":"im","user":"UALICE","team":"T1","ts":"100.1","text":"hello"}`)
	conn.Send(message)
	conn.Send(message)
	posted := fake.WaitRequests(t, "/chat.postMessage", 1)
	assert.Equal(t, "DALICE", bodyOf(t, posted[0])["channel"])
	assert.Equal(t, "100.1", bodyOf(t, posted[0])["thread_ts"])
	edits := fake.WaitRequests(t, "/chat.update", 1)
	assert.Equal(t, "Hello, Alice.", bodyOf(t, edits[len(edits)-1])["text"])

	w.exec(`INSERT INTO chat_connections (id, provider, name, workspace_id) VALUES ('slack', 'slack', 'Slack', 'T1')`)
	w.exec(`INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, events, answers) VALUES ($1, 'slack', 'slack', 'C1', '{}', TRUE)`, w.team)
	w.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, w.team, w.people["alice"].ID)
	conn.Send(slackEvent("e2", `{"type":"app_mention","channel":"C1","user":"UALICE","team":"T1","ts":"200.1","text":"<@UBOT> hello"}`))
	fake.WaitRequests(t, "/chat.postMessage", 2)
	edits = fake.WaitRequests(t, "/chat.update", 2)
	assert.Contains(t, bodyOf(t, edits[len(edits)-1])["text"], "mention me again in this thread")
	assert.Len(t, fake.Requests("/chat.postMessage"), 2, "a message delivered twice is answered once")
	raw, err := json.Marshal(w.model.Turns)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "UBOT")
}
