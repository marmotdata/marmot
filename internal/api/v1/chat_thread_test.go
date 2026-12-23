package v1

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/integrations/chat/chattest"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/pkg/config"
)

// A question in a Slack thread is answered on a model outside the network with what people wrote there. What a bot or an agent posted may hold what only a local model was allowed to see, so it is left out, unless there is a local model to go on with, which gets all of it.
func TestWhatAModelIsToldOfASlackThread(t *testing.T) {
	s := newSlackServer(t, func(*config.Config) {})
	models := map[string]*llmtest.Recorder{}
	for id, at := range map[string]modelconn.Location{"outside": modelconn.LocationExternal, "inside": modelconn.LocationLocal} {
		r := &llmtest.Recorder{ModelName: id, Protocol: id, Answer: func(llmtest.Request) (*llm.Reply, error) { return says("Here is what I make of it."), nil }}
		models[id] = r
		require.NoError(t, s.server.ModelConnections().AddProvided(modelconn.Provided{
			Connection: modelconn.Connection{ID: id, Name: id, Model: id, ContextTokens: 200_000, Location: at},
			Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return r, nil },
		}))
	}
	var thread []map[string]any
	s.fake.Handle("/conversations.replies", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"ok": true, "messages": thread}}
	})
	s.fake.Handle("/users.info", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"ok": true, "user": map[string]any{"profile": map[string]any{"display_name": "Sam"}}}}
	})
	var bot, team struct {
		ID string `json:"id"`
	}
	s.ask("ada", http.MethodPost, "/chat/connections", map[string]string{"provider": "slack", "bot_token": "xoxb-1", "app_token": "xapp-1"}, &bot)
	s.opened()
	// Three people ask in turn, since one may only ask so often
	people := []string{"alice", "bob", "ada"}
	for _, who := range people {
		s.link(who)
	}
	s.ask("ada", http.MethodPost, "/teams", map[string]string{"name": "Data"}, &team)
	for _, who := range people {
		s.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual') ON CONFLICT DO NOTHING`, team.ID, s.ids[who])
	}
	s.ask("ada", http.MethodPost, "/teams/"+team.ID+"/chat-destinations", chatops.DestinationInput{ConnectionID: bot.ID, ChannelID: "C2", Answers: true}, nil)

	asked := 0
	// ask mentions Marmot in a thread that starts with a person's words and has message after them, and returns what each model was sent. report is what the run held whose report message is.
	ask := func(t *testing.T, message map[string]any, report string) map[string]string {
		t.Helper()
		asked++
		root := fmt.Sprintf("%d.1", 1000*asked)
		ts := fmt.Sprintf("%d.2", 1000*asked)
		message["type"], message["ts"] = "message", ts
		thread = []map[string]any{{"type": "message", "ts": root, "user": "USAM", "team": "T9", "text": "the loader is late"}, message}
		if report != "" {
			var run string
			require.NoError(t, s.db.QueryRow(t.Context(), `WITH agent AS (INSERT INTO tasks (name, prompt, trigger_type, run_as_type, run_as_id, owner_user_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, created_by, updated_by)
				VALUES ($1, 'Look', 'manual', 'user', $2::uuid::text, $2::uuid, 5, 5, 5, 1000, 60, 'user:alice', 'user:alice') RETURNING id)
				INSERT INTO task_runs (task_id, status, triggered_by, outcome, held_class, started_at, finished_at) SELECT id, 'succeeded', 'manual', 'completed', $3, NOW(), NOW() FROM agent RETURNING id::text`, "Check "+root, s.ids["alice"], strings.TrimPrefix(report, "none")).Scan(&run))
			s.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, kind, ref, state) VALUES ($1, 'C2', $2, 'report', $3, 'done')`, bot.ID, ts, run)
		}
		before, answers := map[string]int{}, len(s.shown("C2"))
		for id, r := range models {
			before[id] = len(r.Requests())
		}
		raw, err := json.Marshal(map[string]any{"type": "app_mention", "channel": "C2", "thread_ts": root, "user": "U" + strings.ToUpper(people[asked%len(people)]), "team": "T1", "ts": fmt.Sprintf("%d.3", 1000*asked), "text": "<@UBOT> what is going on here?"})
		require.NoError(t, err)
		s.sent++
		s.deliver("events_api", map[string]any{"type": "event_callback", "team_id": "T1", "event_id": "ET" + root, "authorizations": []map[string]any{{"team_id": "T1", "user_id": "UBOT", "is_bot": true}}, "event": json.RawMessage(raw)})
		require.Eventually(t, func() bool {
			shown := s.shown("C2")
			return len(shown) > answers && strings.Contains(shown[len(shown)-1].raw, "Here is what I make of it.")
		}, slackPatience, 20*time.Millisecond, "no answer: %+v", s.shown("C2"))
		out := map[string]string{}
		for id, r := range models {
			for _, q := range r.Requests()[before[id]:] {
				out[id] += q.Turn.Text
			}
		}
		return out
	}
	choose := func(t *testing.T, id string, rule modelconn.SensitiveData) {
		t.Helper()
		_, err := s.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id}, "")
		require.NoError(t, err)
		_, err = s.server.ModelConnections().SetSensitiveData(t.Context(), rule, "")
		require.NoError(t, err)
	}
	const note = "(left out, because this model may not receive it)"

	for name, tc := range map[string]struct {
		message func(canary string) map[string]any
		report  string
		// goes is set for words that count as the person's own
		goes bool
	}{
		"what a person wrote":                    {goes: true, message: func(c string) map[string]any { return map[string]any{"user": "UKIM", "team": "T1", "text": c} }},
		"what a person of another company wrote": {goes: true, message: func(c string) map[string]any { return map[string]any{"user": "UPAT", "team": "T7", "text": c} }},
		"the report of a run that held nothing":  {goes: true, report: "clean", message: func(c string) map[string]any { return map[string]any{"user": "UBOT", "bot_id": "B1", "text": c} }},
		"the report of a run that read PII":      {report: "sensitive", message: func(c string) map[string]any { return map[string]any{"user": "UBOT", "bot_id": "B1", "text": c} }},
		"the report of a run nobody recorded":    {report: "none", message: func(c string) map[string]any { return map[string]any{"user": "UBOT", "bot_id": "B1", "text": c} }},
		"what a bot posted":                      {message: func(c string) map[string]any { return map[string]any{"user": "UPAGE", "bot_id": "B2", "text": c} }},
		"what a webhook calls itself": {message: func(c string) map[string]any {
			return map[string]any{"subtype": "bot_message", "bot_id": "B3", "username": c, "text": "down"}
		}},
		"what a bot posted in an attachment": {message: func(c string) map[string]any {
			return map[string]any{"subtype": "bot_message", "bot_id": "B3", "attachments": []map[string]any{{"title": "Down", "text": c}}}
		}},
		"what Slackbot says": {message: func(c string) map[string]any { return map[string]any{"user": "USLACKBOT", "text": c} }},
		"a bot's message that a person passed on": {message: func(c string) map[string]any {
			return map[string]any{"user": "UKIM", "team": "T1", "text": "", "attachments": []map[string]any{{"is_share": true, "author_id": "UBOT", "text": c}}}
		}},
		"the words that came with a file": {message: func(c string) map[string]any {
			return map[string]any{"user": "UKIM", "team": "T1", "subtype": "file_share", "text": c, "files": []map[string]any{{"title": "sheet"}}}
		}},
		"what someone says with /me": {message: func(c string) map[string]any {
			return map[string]any{"user": "UKIM", "team": "T1", "subtype": "me_message", "text": c}
		}},
		"the name of a webhook that posts no text": {message: func(c string) map[string]any {
			return map[string]any{"subtype": "bot_message", "bot_id": "B3", "username": c, "text": ""}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// Short enough for a bot's name
			canary := "canary-" + uuid.NewString()[:13]
			plant := func() map[string]any { return tc.message(canary) }
			choose(t, "outside", modelconn.SensitiveData{})
			got := ask(t, plant(), tc.report)
			assert.Contains(t, got["outside"], "the loader is late", "what people wrote arrives")
			assert.Empty(t, got["inside"])
			if tc.goes {
				assert.Contains(t, got["outside"], canary)
				assert.NotContains(t, got["outside"], note)
				return
			}
			assert.NotContains(t, got["outside"], canary)
			assert.Contains(t, got["outside"], note, "the model knows that something is missing")

			choose(t, "outside", modelconn.SensitiveData{ContinueOn: "inside"})
			got = ask(t, plant(), tc.report)
			assert.NotContains(t, got["outside"], canary)
			assert.Contains(t, got["inside"], canary, "a model that may have all of it is asked instead")

			if tc.report == "" && name != "what a bot posted" {
				// The rest are alike to this rule, and the three may ask 30 times at once between them
				return
			}
			// Text that cannot be traced may go out by this rule, and what a run held of PII still may not
			choose(t, "outside", modelconn.SensitiveData{Untraced: modelconn.UntracedAllowed})
			got = ask(t, plant(), tc.report)
			assert.Equal(t, tc.report == "", strings.Contains(got["outside"], canary), got["outside"])
		})
	}
}
