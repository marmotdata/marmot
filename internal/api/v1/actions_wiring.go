package v1

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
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

// toolHub is where this server's tools run: the hub runners outside Marmot connect to when there is one, or else the local runner's. It is nil when nothing on this server can run a tool.
func toolHub(runner *localrunner.Runner, runnerEnabled bool, serveHub *pluginserve.Hub) actions.Hub {
	if runnerEnabled || serveHub != nil {
		return runner.ToolHub(serveHub)
	}
	return nil
}

// newActions joins the approval service to where tools run and starts expiring what nobody decides. fromChat says whether people may approve from chat. Every server of an instance has one of these on the same database.
//
// What asks for changes sets its own guard here: until it has, everything of its kind is refused. StartAgents sets the one for actions.OriginTaskRun.
func newActions(db *pgxpool.Pool, runner *localrunner.Runner, hub actions.Hub, tokens actions.TokenValidator, announcer actions.Announcer, fromChat func(ctx context.Context) (bool, error)) *actionsSetup {
	s := &actionsSetup{hub: hub, done: make(chan struct{})}
	s.service = actions.NewService(actions.Config{}, actions.Deps{
		DB:        db,
		Hub:       s.hub,
		Switches:  runner.Tools(),
		Bindings:  runner,
		Starting:  runner.Starting,
		SignsInAs: runner.SignsInAs,
		ReadGap:   runner.ReadGap,

		MayConnect: runner.MayConnect,
		Tokens:     tokens,
		OnBehalf:   origin.IsAssistant,
		Announcer:  announcer,

		ChatApprovals: fromChat,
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
		defer fault.Caught(nil, "Looking after the changes that wait for approval failed")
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

// actionSources reads what the action tools need to know of pipelines.
type actionSources struct {
	db        *pgxpool.Pool
	schedules *runs.ScheduleService
}

// WithTools names the pipelines someone switched tools on for, and those a runner of someone's own serves, whose policy says what it allows.
func (s actionSources) WithTools(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT s.name FROM ingestion_schedules s LEFT JOIN pipeline_tools t ON t.schedule_id = s.id
		WHERE cardinality(COALESCE(t.tools, '{}')) > 0
			OR (s.served_by_id IS NOT NULL AND EXISTS (SELECT 1 FROM plugin_serve_enrolments e WHERE e.expires_at > NOW() AND jsonb_exists(e.served_tools, s.name)))
		ORDER BY s.name`)
	if err != nil {
		return nil, fmt.Errorf("listing the pipelines with tools: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing the pipelines with tools: %w", err)
	}
	return names, nil
}

// Switchable names up to limit pipelines that have nothing switched on and whose plugin could read live data for them.
func (s actionSources) Switchable(ctx context.Context, limit int) ([]string, error) {
	var reading []string
	for _, entry := range plugin.GetRegistry().List() {
		if slices.ContainsFunc(entry.Tools, func(t pluginsdk.ToolSpec) bool { return t.ReadOnly() }) {
			reading = append(reading, entry.ID)
		}
	}
	rows, err := s.db.Query(ctx, `
		SELECT s.name FROM ingestion_schedules s LEFT JOIN pipeline_tools t ON t.schedule_id = s.id
		WHERE cardinality(COALESCE(t.tools, '{}')) = 0 AND s.served_by_id IS NULL AND s.plugin_id = ANY($1)
		ORDER BY s.name LIMIT 100`, reading)
	if err != nil {
		return nil, fmt.Errorf("listing the pipelines that could have tools: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing the pipelines that could have tools: %w", err)
	}
	var out []string
	for _, name := range names {
		if len(out) == limit {
			break
		}
		schedule, err := s.schedules.GetScheduleByName(ctx, name)
		if errors.Is(err, runs.ErrScheduleNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if _, _, err := pipelinetools.Eligible(schedule); err == nil {
			out = append(out, name)
		}
	}
	return out, nil
}

func (s actionSources) Plugin(ctx context.Context, pipeline string) string {
	schedule, err := s.schedules.GetScheduleByName(ctx, pipeline)
	if err != nil {
		return ""
	}
	if entry, err := plugin.GetRegistry().Get(schedule.PluginID); err == nil && entry.Meta.Name != "" {
		return entry.Meta.Name
	}
	return schedule.PluginID
}

func (s actionSources) Log(ctx context.Context, e actions.Entry) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return actions.Append(ctx, tx, time.Now(), e) })
}
