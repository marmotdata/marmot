package v1

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
)

// process is one more server on the database, which can be cut off from Slack and from Postgres with nothing told: all that is seen of a killed process from outside it.
type process struct {
	noSlack, noPostgres atomic.Bool
	kill                func()
}

func (p *process) RoundTrip(r *http.Request) (*http.Response, error) {
	if p.noSlack.Load() {
		return nil, errors.New("the process was killed")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func scripted(modelconn.Purpose) (llm.ChatModel, error) {
	return &llmtest.Recorder{Answer: slackModel}, nil
}

// process starts a server and waits until it listens to Slack.
func (s *slackServer) process(model func(modelconn.Purpose) (llm.ChatModel, error)) *process {
	s.t.Helper()
	p := &process{}
	pc := s.db.Config().Copy()
	pc.ConnConfig.RuntimeParams["application_name"] = "killed"
	pc.MaxConns = 10
	pc.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
		if p.noPostgres.Load() {
			return errors.New("the process was killed")
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), pc)
	require.NoError(s.t, err)
	client := &slack.Client{API: s.fake.URL + "/api", HTTP: &http.Client{Transport: p, Timeout: 5 * time.Second}, Dial: s.dialer.Dial, ResponseOrigins: []string{s.fake.URL}}
	cfg := *s.server.config
	// Every server registers its metrics, which one registry takes once
	registry := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = prometheus.NewRegistry()
	srv := newServer(&cfg, pool, lookups.NewRecorder(), outside{platforms: []chat.Platform{client}, hub: func(*localrunner.Runner, bool, *pluginserve.Hub) actions.Hub { return s.tools }})
	prometheus.DefaultRegisterer = registry
	require.NoError(s.t, srv.ModelConnections().AddProvided(modelconn.Provided{Connection: modelconn.Connection{ID: "scripted", Name: "Scripted", Model: "scripted", ContextTokens: 200_000, ReadOnly: true}, Build: model}))
	bots, err := chatops.FromConfig(cfg.Chat, client)
	require.NoError(s.t, err)
	srv.RegisterRoutes(http.NewServeMux())
	srv.StartAgents()
	srv.StartChat(bots)
	s.t.Cleanup(func() { srv.Stop(); pool.Close() })
	p.kill = func() {
		p.noSlack.Store(true)
		p.noPostgres.Store(true)
		s.exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'killed' AND datname = current_database()`)
	}
	s.exec(`DELETE FROM chat_listener`)
	select {
	case s.conn = <-s.dialer.Conns:
		s.conn.Send(`{"type":"hello","num_connections":1}`)
	case <-time.After(70 * time.Second):
		require.Fail(s.t, "nobody listens to Slack")
	}
	return p
}

// later moves what the killed process held back by as long as the test does not wait.
func (s *slackServer) later(d string) {
	s.exec(`UPDATE chat_threads SET locked_until = locked_until - $1::interval`, d)
	s.exec(`UPDATE assistant_conversations SET busy_until = busy_until - $1::interval`, d)
	s.exec(`UPDATE assistant_actions SET decided_at = decided_at - $1::interval, expires_at = expires_at - $1::interval`, d)
}

// approvesDarkMode has bob approve a change that waits on a lock until let go.
func (s *slackServer) approvesDarkMode() (card slackMessage, letGo func()) {
	s.t.Helper()
	s.link("bob")
	s.says("bob", "", "dark mode please")
	card = s.sees("DBOB", "Approve")
	tx, err := s.db.Begin(s.t.Context())
	require.NoError(s.t, err)
	_, err = tx.Exec(s.t.Context(), `SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE`, s.ids["bob"])
	require.NoError(s.t, err)
	require.Eventually(s.t, func() bool {
		return s.count(`SELECT COUNT(*) FROM chat_threads WHERE locked_until > NOW()`) == 0
	}, 20*time.Second, 50*time.Millisecond, "the turn that asked never ended")
	s.presses("bob", card, "Approve")
	s.sees("DBOB", "It is running")
	return card, func() { require.NoError(s.t, tx.Rollback(context.Background())) }
}

func (s *slackServer) neverLeaves(card slackMessage, text string) {
	s.t.Helper()
	require.Eventually(s.t, func() bool {
		for _, m := range s.shown("DBOB") {
			if m.ts == card.ts && !strings.Contains(m.text, text) {
				return true
			}
		}
		return false
	}, 40*time.Second, 200*time.Millisecond, "the card still says %q", text)
}

// A change that was being made when its process was killed is still "running" an hour later.
func TestAChangeWhoseProcessWasKilledIsNotShownAsRunningForEver(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.stop()
	p := s.process(scripted)
	card, letGo := s.approvesDarkMode()
	p.kill()
	letGo()
	s.later("1 hour")
	s.process(scripted)
	s.neverLeaves(card, "It is running")
}

// The change is made and recorded, and the process killed before it could edit the card.
func TestTheCardOfAChangeMadeJustBeforeAKillSaysSo(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.stop()
	p := s.process(scripted)
	card, letGo := s.approvesDarkMode()
	p.noSlack.Store(true)
	letGo()
	require.Eventually(t, func() bool { return s.count(`SELECT COUNT(*) FROM assistant_actions WHERE status = 'done'`) == 1 }, 10*time.Second, 5*time.Millisecond)
	p.kill()
	s.later("1 hour")
	s.process(scripted)
	s.neverLeaves(card, "It is running")
}

// The message of an answer cut off by a kill says to ask again, so asking again there is answered.
func TestAskingAgainAfterAKillIsAnswered(t *testing.T) {
	s := newSlackServer(t, withSlackBot)
	s.opened()
	s.stop()
	p := s.process(func(modelconn.Purpose) (llm.ChatModel, error) {
		return endless{&llmtest.Recorder{}, make(chan struct{})}, nil
	})
	s.link("alice")
	s.says("alice", "", "Who owns orders?")
	thread := fmt.Sprintf("%d.1", 100+s.sent)
	s.sees("DALICE", "Working on it")
	// Slack shows the message a moment before its row is written, and only a recorded one can be found again.
	require.Eventually(t, func() bool { return s.count(`SELECT COUNT(*) FROM chat_posts WHERE kind = 'answer' AND state = 'streaming'`) == 1 }, 10*time.Second, 5*time.Millisecond)
	p.kill()
	s.later("100 seconds")
	s.process(scripted)
	s.sees("DALICE", "Ask again")
	s.deliver("events_api", map[string]any{"type": "event_callback", "team_id": "T1", "event_id": "Ev-again", "authorizations": []map[string]any{{"team_id": "T1", "user_id": "UBOT", "is_bot": true}}, "event": map[string]any{
		"type": "message", "channel": "DALICE", "channel_type": "im", "user": "UALICE", "team": "T1", "ts": "900.1", "thread_ts": thread, "text": "Who owns orders?",
	}})
	s.sees("DALICE", "Ada owns orders.")
}
