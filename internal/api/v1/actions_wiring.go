package v1

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// actionsSetup is the changes people and agents ask for through plugin tools, with what everything that asks for or decides them shares.
type actionsSetup struct {
	service *actions.Service
	// hub is where tools run, or nil when nothing on this server can run one.
	hub    actions.Hub
	cancel context.CancelFunc
	done   chan struct{}
}

// newActions joins the approval service to the runners and starts expiring what nobody decides. serveHub is the hub runners outside Marmot connect to, or nil. Every server of an instance has one of these on the same database.
//
// What asks for changes sets its own guard here: until it has, everything of its kind is refused. Agents add theirs for actions.OriginTaskRun.
func newActions(db *pgxpool.Pool, runner *localrunner.Runner, runnerEnabled bool, serveHub *pluginserve.Hub, tokens actions.TokenValidator, notifier actions.Notifier) *actionsSetup {
	s := &actionsSetup{done: make(chan struct{})}
	if runnerEnabled || serveHub != nil {
		s.hub = runner.ToolHub(serveHub)
	}
	s.service = actions.NewService(actions.Config{}, actions.Deps{
		DB:        db,
		Hub:       s.hub,
		Switches:  runner.Tools(),
		Bindings:  runner,
		Tokens:    tokens,
		OnBehalf:  origin.IsAssistant,
		Announcer: actions.NewAnnouncer(notifier),
	})
	for _, kind := range []actions.OriginKind{actions.OriginChatTurn, actions.OriginMCPCall} {
		if err := s.service.SetGuard(kind, actions.Unguarded{}); err != nil {
			log.Error().Err(err).Str("origin", string(kind)).Msg("Changes asked for this way stay refused")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		defer close(s.done)
		s.service.Run(ctx)
	}()
	return s
}

// stop ends the sweeps and waits for one under way.
func (s *actionsSetup) stop() {
	s.cancel()
	<-s.done
}

// Actions is the approval service, for what asks for changes: chat, MCP clients and agents.
func (s *Server) Actions() *actions.Service { return s.actions.service }
