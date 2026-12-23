package v1

import (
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
