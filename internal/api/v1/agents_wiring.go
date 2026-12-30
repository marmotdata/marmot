package v1

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/pkg/config"
)

// agentEvents is what agents hear of Marmot's own changes. None of it waits for an agent or fails a write.
type agentEvents interface {
	asset.ChangeObserver
	lineage.EdgeObserver
	runs.FinishObserver
}

// runEnds is all that hears of every pipeline run that ends on this server.
type runEnds []runs.FinishObserver

func (r runEnds) IngestionFinished(ctx context.Context, run *plugin.Run) {
	for _, observer := range r {
		// The run is over and stored, whatever comes of telling somebody
		_ = fault.Try(nil, "Telling of a finished run failed", func() error { observer.IngestionFinished(ctx, run); return nil })
	}
}

// toldOfRunEnd has a notifier hear of a run that ended.
type toldOfRunEnd struct{ runs.RunCompletionObserver }

func (t toldOfRunEnd) IngestionFinished(ctx context.Context, run *plugin.Run) {
	t.OnRunCompleted(ctx, run)
}

// tellAgents has agents hear of every change to the catalog on this server, whichever way it came in. Each change is told once, by the server that made it.
func tellAgents(agents agentEvents, assets asset.Service, teams *team.Service, edges lineage.Service) {
	assets.AddChangeObserver(agents)
	edges.SetEdgeObserver(agents)
	teams.OnAssetOwnersChanged(func(ctx context.Context, assetID string) {
		a, err := assets.Get(ctx, assetID)
		if err != nil {
			log.Warn().Err(err).Str("asset_id", assetID).Msg("Agents are not told of a change of owners")
			return
		}
		if !a.IsStub {
			agents.AssetUpdated(ctx, a, []string{"owners"})
		}
	})
}

// agentToolSet names the tools for agents among the assistant's. It is stored with every agent drafted in chat.
const agentToolSet = "agents"

// newAgentAccess says who an agent may run as and what it then may do.
func newAgentAccess(users tasks.Users, accounts tasks.ServiceAccounts) *tasks.FlatAccess {
	return tasks.NewFlatAccess(users, accounts, func(sa *serviceaccount.ServiceAccount) bool { return sa.IsSystem })
}

// newAgents joins the agents Marmot runs to what they read, act through and report to. deps has what every instance has; setup and runner add what can only be reached where tools run. It is nil where the configuration switches agents off. Every server of an instance has one of these on the same database, and nothing runs until StartAgents.
func newAgents(cfg *config.Config, deps tasks.Deps, setup *actionsSetup, runner *localrunner.Runner, serveHub *pluginserve.Hub) *tasks.Service {
	if !cfg.AgentsEnabled() {
		return nil
	}
	deps.Actions = setup.service
	if setup.hub != nil {
		deps.Triggers = agentTriggers{served: setup.hub, runner: runner, shared: serveHub}
		deps.Starting = runner.Starting
		deps.AlertWatch = &tasks.AlertWatch{Reader: setup.hub, Bindings: runner}
	}
	deps.Ready = plugin.GetLoadState().Done()
	return tasks.NewService(tasksAPI.ServiceConfig(cfg), deps)
}

// agentTriggers is what agents hear from every runner this server reaches.
type agentTriggers struct {
	served actions.Hub
	runner *localrunner.Runner
	shared *pluginserve.Hub
}

func (t agentTriggers) ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	return t.served.ServedTools(ctx, source)
}

func (t agentTriggers) SubscribeTriggers(fn pluginserve.TriggerSubscriber) (unsubscribe func()) {
	return t.runner.SubscribeTriggers(t.shared, fn)
}

// newAgentAnnouncer has people tell those a change waits on, and besides them the owner of the agent that asked for it.
func newAgentAnnouncer(db *pgxpool.Pool, people actions.Announcer, reporter tasks.Reporter, access tasks.Access) actions.Announcer {
	return tasks.NewAnnouncer(people, db, reporter, access)
}

// StartAgents lets what agents ask for through and starts running them. Call it once the models the configuration names are in use and before StartLocalRunner, so that no event of its triggers comes too early to be heard.
func (s *Server) StartAgents() {
	guard := tasks.SwitchedOff()
	if s.agents != nil {
		guard = s.agents.Guard()
	}
	if err := s.actions.service.SetGuard(actions.OriginTaskRun, guard); err != nil {
		log.Error().Err(err).Msg("Agents keep the guard they have")
	}
	if s.agents != nil {
		s.agents.Start(context.Background())
	}
}

// Agents is what runs agents, or nil where the configuration switches them off.
func (s *Server) Agents() *tasks.Service { return s.agents }

// measuredFacts reads what Marmot counted in tables, or is nil with data queries off, when nothing that was found by one is told.
func measuredFacts(queries dataquery.Service, db *pgxpool.Pool, assets asset.Service, judge sensitivity.Classifier) *tablefacts.Reader {
	if queries == nil {
		return nil
	}
	reader := tablefacts.NewReader(db, assets, assetdetail.NewStore(db), judge)
	if checks, ok := queries.(interface {
		MayCheck(ctx context.Context, source, assetID string) (bool, error)
	}); ok {
		reader.WithReach(checks.MayCheck)
	}
	return reader
}
