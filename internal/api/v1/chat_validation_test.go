package v1

import (
	"context"
	"encoding/json"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/pkg/config"
)

func withSlackBot(c *config.Config) { c.Chat.ChatBotConfig = slackBot }

// Whoever sets a channel up may not have put anyone in its team yet, and a mention there must not go unanswered.
func TestAQuestionInAChannelWhoseTeamIsEmptyIsNotMetWithSilence(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.link("bob")
	var bot, team struct {
		ID string `json:"id"`
	}
	require.NoError(t, s.db.QueryRow(t.Context(), `SELECT id FROM chat_connections`).Scan(&bot.ID))
	s.ask("ada", http.MethodPost, "/teams", map[string]string{"name": "Data"}, &team)
	s.exec(`DELETE FROM team_members WHERE team_id = $1`, team.ID)
	s.ask("ada", http.MethodPost, "/teams/"+team.ID+"/chat-destinations", chatops.DestinationInput{ConnectionID: bot.ID, ChannelID: "C2", Answers: true}, nil)
	s.says("bob", "C2", "who owns orders?")
	require.Eventually(t, func() bool { return len(s.shown("C2"))+len(s.shown("DBOB")) > 0 }, 10*time.Second, 50*time.Millisecond, "bob is told nothing at all")
}

// Slack takes no command of an app in a thread, so an answer that says to send one here cannot be in one.
func TestHowToLinkIsSaidWhereSlackTakesTheCommand(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.says("bob", "", "hello")
	m := s.sees("DBOB", "/marmot link")
	require.False(t, strings.Contains(m.raw, `"thread_ts"`) && !strings.Contains(m.text, "thread"), "said in a thread, where the command does not work: %s", m.text)
}

// endless is a model that is asked and then thinks until it is told to stop.
type endless struct {
	*llmtest.Recorder
	asked chan struct{}
}

func (m endless) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	c, err := m.Recorder.Chat(scope, system, tools, history)
	return endlessChat{c, m.asked}, err
}

type endlessChat struct {
	llm.Chat
	asked chan struct{}
}

func (c endlessChat) SendStream(ctx context.Context, _ llm.Turn, _ func(string)) (*llm.Reply, error) {
	close(c.asked)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAnAnswerCutOffByAStoppingServerSaysSoOnce(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	asked := make(chan struct{})
	require.NoError(t, s.server.ModelConnections().AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "endless", Name: "Endless", Model: "endless", ContextTokens: 200_000, ReadOnly: true},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return endless{&llmtest.Recorder{}, asked}, nil },
	}))
	_, err := s.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: "endless", TasksModelID: "endless"}, "")
	require.NoError(t, err)
	s.opened()
	s.link("bob")
	s.says("bob", "", "who owns orders?")
	select {
	case <-asked:
	case <-time.After(slackPatience):
		require.Fail(t, "the model was not asked")
	}
	s.stop()
	require.Equal(t, 1, strings.Count(s.sees("DBOB", "interrupted").text, "This answer was interrupted."), "%+v", s.shown("DBOB"))
}

// Nobody can decide on a change that expired, in Marmot either.
func TestAPressOnAnExpiredChangeDoesNotSendAnyoneToDecideIt(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.link("alice")
	s.says("alice", "", "scale web to 3")
	card := s.sees("DALICE", "Approve")
	s.exec(`UPDATE task_action_proposals SET expires_at = NOW() - INTERVAL '1 second'`)
	s.exec(`UPDATE chat_buttons SET expires_at = NOW() - INTERVAL '1 second'`)
	s.presses("alice", card, "Approve")
	require.Eventually(t, func() bool { return len(s.fake.Requests("/respond")) > 0 }, slackPatience, 20*time.Millisecond)
	require.NotContains(t, string(s.fake.Requests("/respond")[0].Body), "Open Marmot to decide it")
}

func TestAnApproverWhoLeftTheTeamIsToldWhyTheyCannotDecide(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.link("alice")
	s.link("bob")
	var team struct {
		ID string `json:"id"`
	}
	s.ask("ada", http.MethodPost, "/teams", map[string]string{"name": "Owners"}, &team)
	s.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team.ID, s.ids["alice"])
	s.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL, owner_team_id = $1`, team.ID)
	s.says("bob", "", "scale web to 5")
	card := s.sees("DALICE", "Approve")
	s.exec(`DELETE FROM team_members WHERE user_id = $1`, s.ids["alice"])
	s.presses("alice", card, "Approve")
	after := s.sees("DALICE", "It no longer waits for you.")
	require.True(t, s.scaledTo(1)(), "nothing may change")
	require.NotContains(t, after.text, "change not found", "it is there, and she just read it")
}
