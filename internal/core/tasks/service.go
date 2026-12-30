package tasks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/ratelimit"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/sourcetext"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// ResourceTasks is the limit on the number of tasks.
const ResourceTasks = limitspkg.Resource("tasks")

// PlanLimits are the instance's own caps, over all its tasks. Zero means no cap.
type PlanLimits struct {
	Tasks          int64
	RunsPerDay     int64
	TokensPerMonth int64
}

// Config is how Tasks runs on this instance.
type Config struct {
	Defaults          Limits
	Ceilings          Limits
	MaxConcurrentRuns int
	// RetentionDays is how long finished runs are kept. Zero keeps them.
	RetentionDays int
	Plan          PlanLimits
	Actions       ActionsConfig
	// PollInterval is how often a replica looks for runs to start. Zero is every two seconds.
	PollInterval time.Duration
}

// QueryService is the part of the governed query service a run uses.
type QueryService interface {
	Query(ctx context.Context, principal auth.Principal, input dataquery.QueryInput, client string) (*dataquery.QueryResult, error)
	ListSources(ctx context.Context, filter dataquery.SourceFilter) ([]*dataquery.Source, int, error)
	ListSourceTables(ctx context.Context, principal auth.Principal, sourceName, search string, limit int) ([]dataquery.SourceTable, error)
}

// Catalog is the part of the asset service a run uses.
type Catalog interface {
	GetByIDs(ctx context.Context, ids []string) ([]*asset.Asset, error)
	Search(ctx context.Context, filter asset.SearchFilter, calculateCounts bool) ([]*asset.Asset, int, asset.AvailableFilters, error)
	GetByMRN(ctx context.Context, mrn string) (*asset.Asset, error)
	GetTerms(ctx context.Context, assetID string) ([]asset.AssetTerm, error)
	GetTermsOf(ctx context.Context, assetIDs []string) (map[string][]asset.AssetTerm, error)
}

// Knowledge is the part of the knowledge service the agent reads. Entries are catalog assets, so whether the run-as principal may see one is the catalog's ordinary asset:view decision.
type Knowledge interface {
	Get(ctx context.Context, assetID string) (*knowledge.Entry, error)
	List(ctx context.Context, f knowledge.ListFilter) ([]knowledge.Summary, int, error)
	About(ctx context.Context, assetID string, f knowledge.AboutFilter) (*knowledge.AboutPage, error)
	Held(ctx context.Context, assetIDs []string) (map[string]string, error)
}

// Docs reads the pages that hold a knowledge entry's write-up.
type Docs interface {
	GetPageTree(ctx context.Context, entityType docs.EntityType, entityID string) (*docs.PageTree, error)
}

// SourceTexts reads what sources hold of an entry, such as a page of a wiki.
type SourceTexts interface {
	Of(ctx context.Context, a *asset.Asset) ([]sourcetext.Text, error)
}

// PipelineRuns is the part of the ingestion run service a run reads, the same listing the runs API serves.
type PipelineRuns interface {
	ListRunsWithFilters(ctx context.Context, pipelines, statuses []string, limit, offset int) ([]*plugin.Run, int, []string, error)
}

// Deps are what the service is built on.
type Deps struct {
	DB *pgxpool.Pool
	// Models finds the model each run and draft uses. Nil lets tasks be managed while nothing runs.
	Models  Models
	Queries QueryService
	Catalog Catalog
	// SourceSettings may be nil; then a table name without its database is trusted less.
	SourceSettings  sensitivity.Settings
	Access          Access
	ServiceAccounts ServiceAccounts
	// Knowledge and Docs are optional; without them the agent is told there is no knowledge to read.
	Knowledge Knowledge
	Docs      Docs
	// SourceTexts is optional; without it an entry is read without what its source holds.
	SourceTexts SourceTexts
	// PipelineRuns is optional; without it the agent is told it cannot see pipeline runs.
	PipelineRuns PipelineRuns
	// Actions runs every read and asks for every change a task makes; nil when nothing on this instance runs tools, and then no task acts. Whoever builds it hands it Service.Guard for the changes of task runs, without which it refuses them all.
	Actions Actions
	// People says who may approve for a pipeline without being named, and is the one Actions was given. Optional: unset, it is actions.RolePeople, as it is there.
	People actions.People
	// Triggers says what the runners serve and delivers their events; nil when plugin serving is off.
	Triggers Triggers
	// Starting is the one the actions service has, for the same words about a pipeline nothing serves. Optional.
	Starting func(ctx context.Context, pipeline string) (on, starting bool, err error)
	// Pipelines reads the pipelines Marmot's own runner could serve, so that a task can name a tool or an event that is still switched off. Optional: without it only what a runner reports can be named.
	Pipelines pipelinetools.Schedules
	// Secrets encrypts the webhook secrets Marmot must keep, those a sender signs with (Grafana and generic webhooks). Optional: without it those are refused. It must encrypt: a box that keeps text as it is would store the secrets readable.
	Secrets SecretBox
	// AlertWatch reads the alerts firing on connected sources on a timer, so a task can start on them without a webhook. Nil, alerts arrive by webhook only.
	AlertWatch *AlertWatch
	// Health is told what the sources AlertWatch reads say is wrong; optional. With it a source whose alerts read is switched on is read whether or not a task listens.
	Health Health
	// Reporter tells people about finished runs and tasks that wait for them; optional.
	Reporter Reporter
	// Mirror keeps each task's asset in the catalog; optional.
	Mirror Mirror
	// Ready is closed once the sources can be queried, which runs wait for; optional, nil when they can be from the start. Events are heard and runs are queued meanwhile.
	Ready <-chan struct{}
	// Search is told of saved and deleted tasks when search uses an index outside Postgres; optional.
	Search SearchObserver
}

// Notifier sends in-app notifications.
type Notifier interface {
	Create(ctx context.Context, input notification.CreateNotificationInput) error
}

// SecretBox encrypts a secret Marmot has to keep in a form it can read back.
type SecretBox interface {
	Encrypt(plaintext []byte) (string, error)
	Decrypt(ciphertext string) ([]byte, error)
}

// Service is Marmot Tasks.
type Service struct {
	cfg         Config
	store       *store
	models      Models
	queries     QueryService
	catalog     Catalog
	access      Access
	accounts    ServiceAccounts
	know        Knowledge
	docs        Docs
	sourceTexts SourceTexts
	runs        PipelineRuns
	// sensitive tells whether what a run read is sensitive.
	sensitive sensitivity.Classifier
	// marks is what people marked and wrote on the columns of assets.
	marks sensitivity.FieldMarks
	// measured is what Marmot counted in the columns of tables.
	measured *tablefacts.Reader
	actions  Actions
	// people is never nil.
	people   actions.People
	triggers Triggers
	starting func(ctx context.Context, pipeline string) (on, starting bool, err error)
	secrets  SecretBox
	reporter Reporter
	mirror   Mirror
	search   SearchObserver
	ready    <-chan struct{}
	replica  string
	now      func() time.Time
	usage    *modelusage.Ledger

	pipelines  pipelinetools.Schedules
	alertWatch *AlertWatch
	health     Health
	// mirroredAt is when the scheduler last compared the tasks with their assets.
	mirroredAt time.Time

	unsubscribe func()
	// hooks limits per webhook endpoint, drafts per person.
	hooks  *ratelimit.Limiter
	drafts *ratelimit.Limiter

	events    *eventRouter
	scheduler *background.SingletonTask
	watcher   *background.SingletonTask

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewService returns the service. Call Start to run tasks.
func NewService(cfg Config, deps Deps) *Service {
	if cfg.MaxConcurrentRuns <= 0 {
		cfg.MaxConcurrentRuns = 2
	}
	if cfg.Actions.MaxProposalsPerRun <= 0 {
		cfg.Actions.MaxProposalsPerRun = defaultMaxProposalsPerRun
	}
	if cfg.Actions.BreakerThreshold <= 0 {
		cfg.Actions.BreakerThreshold = defaultBreakerThreshold
	}

	// A server without a key has a nil *crypto.Encryptor, which is not a nil SecretBox until it is made one
	if e, ok := deps.Secrets.(*crypto.Encryptor); ok && e == nil {
		deps.Secrets = nil
	}
	if a, ok := deps.Actions.(*actions.Service); ok && a == nil {
		deps.Actions = nil
	}
	if h, ok := deps.Triggers.(*pluginserve.Hub); ok && h == nil {
		deps.Triggers = nil
	}

	host, _ := os.Hostname()
	marks := assetdetail.NewStore(deps.DB)
	sensitive := sensitivity.NewClassifier(sensitivity.NewLookup(deps.Catalog, marks, deps.SourceSettings))
	s := &Service{
		cfg:         cfg,
		store:       &store{db: deps.DB},
		models:      deps.Models,
		queries:     deps.Queries,
		catalog:     deps.Catalog,
		access:      deps.Access,
		accounts:    deps.ServiceAccounts,
		know:        deps.Knowledge,
		docs:        deps.Docs,
		sourceTexts: deps.SourceTexts,
		runs:        deps.PipelineRuns,
		actions:     deps.Actions,
		people:      deps.People,
		triggers:    deps.Triggers,
		starting:    deps.Starting,
		pipelines:   deps.Pipelines,
		secrets:     deps.Secrets,
		reporter:    deps.Reporter,
		mirror:      deps.Mirror,
		search:      deps.Search,
		ready:       deps.Ready,
		alertWatch:  deps.AlertWatch,
		health:      deps.Health,
		hooks:       ratelimit.New(webhookBurst, webhookPerMin),
		drafts:      ratelimit.New(draftBurst, draftPerMin),
		sensitive:   sensitive,
		marks:       marks,
		replica:     host + "/" + uuid.NewString()[:8],
		now:         time.Now,
		usage:       modelusage.New(deps.DB),
	}
	s.measured = tablefacts.NewReader(deps.DB, deps.Catalog, marks, sensitive)
	// With data queries off nothing that was found by one is told
	if deps.Queries == nil {
		s.measured = s.measured.WithoutCounts()
	}
	if s.people == nil {
		s.people = actions.RolePeople{}
	}
	s.events = newEventRouter(s)
	return s
}

// Actor is who is calling.
type Actor struct {
	Principal auth.Principal
}

func (a Actor) name() string {
	if a.Principal == nil {
		return ""
	}
	return a.Principal.AuditSubject()
}

// Capabilities says what Tasks can do here.
func (s *Service) Capabilities(ctx context.Context) Capabilities {
	c := Capabilities{
		Events:         Events,
		Actions:        s.mayAct(ctx),
		AlertProviders: AlertProviders,
		Defaults:       s.cfg.Defaults,
		Ceilings:       s.cfg.Ceilings,
	}
	if stop := s.stops(ctx); stop != modelconn.StopsNothing {
		c.SensitiveDataBlocked, c.SensitiveDataReason = true, string(stop)
	}
	model, err := s.resolveModel(ctx, "")
	switch {
	case err == nil:
		c.Enabled, c.Model = true, model.Connection.Name
	case errors.Is(err, ErrNoDefaultModel):
		c.Reason = ReasonNoDefault
	case errors.Is(err, ErrNoModel):
		c.Reason = ReasonNoModel
	default:
		log.Warn().Str("error", llm.RedactSecrets(err.Error())).Msg("The default model for tasks cannot be used")
		c.Reason = ReasonModelUnavailable
	}
	return c
}

// mayAct reports whether tasks can act here at all, whether or not someone has paused it for now.
func (s *Service) mayAct(ctx context.Context) bool {
	if s.actions == nil {
		return false
	}
	set, err := s.actions.Settings(ctx)
	return err == nil && set.Available
}

// resolveModel is the model connection a task that names id would run on now. It returns ErrNoModel when there is none and ErrModelRemoved when id names one that is gone.
func (s *Service) resolveModel(ctx context.Context, id string) (*modelconn.Resolved, error) {
	if s.models == nil {
		return nil, ErrNoModel
	}
	m, err := s.models.Resolve(ctx, modelconn.PurposeTasks, id)
	switch {
	case errors.Is(err, modelconn.ErrNotFound) && id != "":
		return nil, ErrModelRemoved
	case errors.Is(err, modelconn.ErrNoDefault):
		return nil, ErrNoDefaultModel
	case errors.Is(err, modelconn.ErrNoModel), errors.Is(err, modelconn.ErrNotFound):
		return nil, ErrNoModel
	case err != nil:
		return nil, fmt.Errorf("setting up the model: %w", err)
	}
	return m, nil
}

// resolveModels checks that every model t names is there, and returns the one it would run on now.
func (s *Service) resolveModels(ctx context.Context, t *Task) (*modelconn.Resolved, error) {
	m, err := s.resolveModel(ctx, t.ModelConnectionID)
	if err != nil {
		return nil, err
	}
	for _, other := range []struct {
		id   string
		gone error
	}{{t.PlanningModelConnectionID, errPlanningRemoved}, {t.FallbackModelConnectionID, errFallbackRemoved}} {
		if other.id == "" {
			continue
		}
		// One that is there and cannot be used now stops nothing: a run says why it did without it
		if _, err := s.resolveModel(ctx, other.id); errors.Is(err, ErrModelRemoved) {
			return nil, other.gone
		}
	}
	return m, nil
}

// withModels fills in the name of the connection each task would run on now, and of the others it names.
func (s *Service) withModels(ctx context.Context, list []*Task) {
	names := map[string]string{}
	name := func(id string) string {
		n, ok := names[id]
		if !ok {
			if m, err := s.resolveModel(ctx, id); err == nil {
				n = m.Connection.Name
			}
			names[id] = n
		}
		return n
	}
	for _, t := range list {
		t.Model = name(t.ModelConnectionID)
		if t.PlanningModelConnectionID != "" {
			t.PlanningModel = name(t.PlanningModelConnectionID)
		}
		if t.FallbackModelConnectionID != "" {
			t.FallbackModel = name(t.FallbackModelConnectionID)
		}
	}
}

// checkModels refuses to save a task on a model connection that does not exist, or with a budget its models have no prices for. One that exists and cannot be used now is kept: its runs say why. So are the other models and the budget that was, the task as it was saved before, names already: what became of them must not stop a person from saving the rest.
func (s *Service) checkModels(ctx context.Context, t, was *Task) error {
	if was == nil {
		was = &Task{}
	}
	for _, m := range []struct{ field, id, was string }{
		{"model_connection_id", t.ModelConnectionID, ""},
		{"planning_model_connection_id", t.PlanningModelConnectionID, was.PlanningModelConnectionID},
		{"fallback_model_connection_id", t.FallbackModelConnectionID, was.FallbackModelConnectionID},
	} {
		if m.id == "" || m.id == m.was {
			continue
		}
		if _, err := s.resolveModel(ctx, m.id); errors.Is(err, ErrModelRemoved) || errors.Is(err, ErrNoModel) {
			return invalid(m.field, "no such model connection")
		}
	}
	if t.MonthlyBudgetUSD == nil || s.models == nil {
		return nil
	}
	if was.MonthlyBudgetUSD != nil && *was.MonthlyBudgetUSD == *t.MonthlyBudgetUSD && was.ModelConnectionID == t.ModelConnectionID &&
		was.PlanningModelConnectionID == t.PlanningModelConnectionID && was.FallbackModelConnectionID == t.FallbackModelConnectionID {
		return nil
	}
	models, err := s.models.ForAgent(ctx, t.ModelConnectionID, t.PlanningModelConnectionID, t.FallbackModelConnectionID)
	if err != nil {
		// Whatever it is, no call is made against a budget on a model with no price
		log.Warn().Str("error", llm.RedactSecrets(err.Error())).Msg("Could not check that the models of an agent with a budget have prices")
		return nil
	}
	if unpriced := models.Unpriced(); len(unpriced) > 0 {
		names := make([]string, 0, len(unpriced))
		for _, c := range unpriced {
			names = append(names, c.Name)
		}
		return invalid("monthly_budget_usd", fmt.Sprintf("a monthly limit needs a price for every model the agent may use, and there is none for %s: set it in Settings > Models, or 0 for a model that costs nothing", strings.Join(names, ", ")))
	}
	return nil
}

// OwnerOf returns the Owner for an actor, or nil when there is no principal.
func OwnerOf(actor Actor) *Owner {
	p := actor.Principal
	if p == nil {
		return nil
	}
	o := &Owner{ID: p.ID(), Subject: p.AuditSubject()}
	switch p.Type() {
	case auth.PrincipalTypeUser:
		o.Type = RunAsUser
	case auth.PrincipalTypeServiceAccount:
		o.Type = RunAsServiceAccount
	}
	return o
}

// List returns tasks with their last run, the total that match, and how many of those (ignoring the state filter) need attention.
func (s *Service) List(ctx context.Context, f ListFilter) ([]*Task, int, int, error) {
	list, total, counts, err := s.ListCounted(ctx, f)
	return list, total, counts.Attention, err
}

// ListCounted is List with how many matching tasks, ignoring the state filter, are in each state.
func (s *Service) ListCounted(ctx context.Context, f ListFilter) ([]*Task, int, ListCounts, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	f.Offset = max(f.Offset, 0)
	switch f.Trigger {
	case "", TriggerOnce, TriggerSchedule, TriggerEvent, TriggerManual:
	default:
		return nil, 0, ListCounts{}, &ValidationError{Field: "trigger", Message: "must be once, schedule, event or manual"}
	}
	switch f.State {
	case "", StateActive, StatePaused, StateAttention, StateRunning:
	default:
		return nil, 0, ListCounts{}, &ValidationError{Field: "state", Message: "must be active, paused, attention or running"}
	}
	switch f.Sort {
	case "", SortName, SortRecent, SortAttention:
	default:
		return nil, 0, ListCounts{}, &ValidationError{Field: "sort", Message: "must be name, recent or attention"}
	}
	list, total, counts, err := s.store.listTasks(ctx, f)
	if err != nil {
		return nil, 0, ListCounts{}, err
	}
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	last, err := s.store.lastRuns(ctx, ids)
	if err != nil {
		return nil, 0, ListCounts{}, err
	}
	if err := s.withBindings(ctx, list); err != nil {
		return nil, 0, ListCounts{}, err
	}
	if err := s.withSwitches(ctx, list); err != nil {
		return nil, 0, ListCounts{}, err
	}
	for _, t := range list {
		t.LastRun = last[t.ID]
		if t.LastRun != nil {
			t.LastRun.TriggerDetail = nil
			if !s.mayReadRun(ctx, f.Viewer, t, t.LastRun) {
				t.LastRun.withholdWhy()
			}
		}
	}
	if err := s.withSystems(ctx, list, f.Viewer); err != nil {
		return nil, 0, ListCounts{}, err
	}
	s.withModels(ctx, list)
	if f.Viewer != nil {
		latest, err := s.store.latestResults(ctx, ids)
		if err != nil {
			return nil, 0, ListCounts{}, err
		}
		for _, t := range list {
			if r := latest[t.ID]; r != nil && s.mayReadRun(ctx, f.Viewer, t, r) {
				withExcerptOnly(r)
				t.LatestResult = r
			}
		}
	}
	return list, total, counts, nil
}

// ListResults returns finished runs across all tasks, most recent first, with the start of each result viewer may read.
func (s *Service) ListResults(ctx context.Context, f ResultFilter, viewer auth.Principal) ([]*Run, int, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 25
	}
	f.Offset = max(f.Offset, 0)
	runs, total, err := s.store.listResults(ctx, f, viewer != nil)
	if err != nil {
		return nil, 0, err
	}
	if err := s.excerptsFor(ctx, viewer, runs); err != nil {
		return nil, 0, err
	}
	return runs, total, nil
}

// ErrorForAll is why a run failed in words for everyone who may see its agent. A run that was refused a model says in its error what it had read, which is for those who may read the run.
func (r *Run) ErrorForAll() string {
	if r.ErrorCode == agent.CodeSensitiveData {
		return "Marmot did not send what this run had read to its model, which may not have it. Whoever may read the agent's results sees more."
	}
	return r.Error
}

// withholdWhy leaves a run the error that everyone may read.
func (r *Run) withholdWhy() { r.Error = r.ErrorForAll() }

// withExcerptOnly replaces a listed run's result with a plain excerpt and reduces its trigger detail to a count.
func withExcerptOnly(r *Run) {
	r.TriggerDetail = eventCountOnly(r.TriggerDetail)
	if r.Result != nil {
		r.Excerpt = excerptMarkup.Replace(agent.PlainText(r.Result, excerptRunes))
		r.Knowledge = r.Result.Knowledge
		r.Result = nil
	}
}

// GetWithResult returns a task with its last run, the systems it touches and, when viewer may read it, the most recent result it produced.
func (s *Service) GetWithResult(ctx context.Context, id string, viewer auth.Principal) (*Task, error) {
	t, err := s.withLastRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.LastRun != nil && !s.mayReadRun(ctx, viewer, t, t.LastRun) {
		t.LastRun.withholdWhy()
	}
	if err := s.withSystems(ctx, []*Task{t}, viewer); err != nil {
		return nil, err
	}
	if viewer == nil {
		return t, nil
	}
	if s.access.MayRead(ctx, viewer, t) {
		if err := s.withMonth(ctx, t); err != nil {
			return nil, err
		}
	}
	latest, err := s.store.latestResult(ctx, id)
	if err != nil {
		return nil, err
	}
	if latest != nil && s.mayReadRun(ctx, viewer, t, latest) {
		latest.TriggerDetail = eventCountOnly(latest.TriggerDetail)
		t.LatestResult = latest
	}
	return t, nil
}

// Get returns a task with its last run, as anyone who may see the task may read it.
func (s *Service) Get(ctx context.Context, id string) (*Task, error) {
	t, err := s.withLastRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.LastRun != nil {
		t.LastRun.withholdWhy()
	}
	return t, nil
}

// withLastRun returns a task with its last run, whose error may name what the run had read.
func (s *Service) withLastRun(ctx context.Context, id string) (*Task, error) {
	t, err := s.taskWithBindings(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.withSwitches(ctx, []*Task{t}); err != nil {
		return nil, err
	}
	last, err := s.store.lastRuns(ctx, []string{t.ID})
	if err != nil {
		return nil, err
	}
	t.LastRun = last[t.ID]
	if t.LastRun != nil {
		t.LastRun.TriggerDetail = nil
	}
	s.withModels(ctx, []*Task{t})
	return t, nil
}

// asRun is t as it was for a run made with ran's access, for asking who may read that run. A task saved to run as someone else since has a new owner too, who must not come to read what the old access read, and the old owner is not on record: that leaves the person the run acted as and those who may read every result.
func asRun(t *Task, ran RunAs) *Task {
	if ran.Type == "" || (ran.Type == t.RunAs.Type && ran.ID == t.RunAs.ID) {
		return t
	}
	was := *t
	was.RunAs, was.Owner = ran, nil
	return &was
}

// mayReadRun reports whether viewer may read what a run of t read and answered.
func (s *Service) mayReadRun(ctx context.Context, viewer auth.Principal, t *Task, r *Run) bool {
	return viewer != nil && s.access.MayRead(ctx, viewer, asRun(t, r.RunAs))
}

// excerptsFor leaves each listed run the start of its result where viewer may read it, and nothing of it otherwise.
func (s *Service) excerptsFor(ctx context.Context, viewer auth.Principal, runs []*Run) error {
	tasks := map[string]*Task{}
	if viewer != nil {
		ids := make([]string, 0, len(runs))
		for _, r := range runs {
			ids = append(ids, r.TaskID)
		}
		var err error
		if tasks, err = s.store.tasksByID(ctx, ids); err != nil {
			return err
		}
	}
	for _, r := range runs {
		if t := tasks[r.TaskID]; t == nil || !s.mayReadRun(ctx, viewer, t, r) {
			r.Result = nil
			r.withholdWhy()
		}
		withExcerptOnly(r)
	}
	return nil
}

// runAs works out who a task saved by actor runs as.
func (s *Service) runAs(ctx context.Context, actor Actor, serviceAccountID string) (RunAs, error) {
	if id := strings.TrimSpace(serviceAccountID); id != "" {
		return s.runAsAccount(ctx, actor, id)
	}
	p := actor.Principal
	if p == nil {
		return RunAs{}, ErrRunAsNotAllowed
	}
	switch p.Type() {
	case auth.PrincipalTypeUser:
		u := p.AsUser()
		if u == nil || u.Username == anonymousUsername {
			return RunAs{}, ErrRunAsNotAllowed
		}
		return RunAs{Type: RunAsUser, ID: u.ID, Name: u.Username}, nil
	case auth.PrincipalTypeServiceAccount:
		return s.runAsAccount(ctx, actor, p.ID())
	default:
		return RunAs{}, ErrRunAsNotAllowed
	}
}

// runAsAccount is the service account with this id as a task's run-as, when actor may use it. Only an administrator is told that an account does not exist: anyone else gets the answer they get for one they may not use.
func (s *Service) runAsAccount(ctx context.Context, actor Actor, id string) (RunAs, error) {
	const field = "run_as_service_account_id"
	missing := func(why string) error {
		if actor.Principal == nil || !actor.Principal.IsAdmin() {
			return ErrServiceAccountForbidden
		}
		return invalid(field, why)
	}
	if _, err := uuid.Parse(id); err != nil {
		return RunAs{}, missing("is not a service account id")
	}
	sa, err := s.accounts.Get(ctx, id)
	if errors.Is(err, serviceaccount.ErrNotFound) {
		return RunAs{}, missing("no such service account")
	}
	if err != nil {
		return RunAs{}, fmt.Errorf("reading service account: %w", err)
	}
	if err := s.access.MayRunAs(ctx, actor.Principal, sa); err != nil {
		return RunAs{}, err
	}
	if !sa.Active {
		return RunAs{}, invalid(field, "the service account is not active")
	}
	return RunAs{Type: RunAsServiceAccount, ID: sa.ID, Name: sa.Name}, nil
}

// owner is who owns a task actor saves: the person or the service account that saves it.
func (a Actor) owner() *TaskOwner {
	if a.Principal == nil || a.Principal.ID() == "" {
		return nil
	}
	switch a.Principal.Type() {
	case auth.PrincipalTypeUser:
		return &TaskOwner{Type: RunAsUser, ID: a.Principal.ID()}
	case auth.PrincipalTypeServiceAccount:
		return &TaskOwner{Type: RunAsServiceAccount, ID: a.Principal.ID()}
	}
	return nil
}

// userID is the person acting, or empty when it is not one. Drafts are kept for people only.
func (a Actor) userID() string {
	if o := a.owner(); o != nil && o.Type == RunAsUser {
		return o.ID
	}
	return ""
}

// Create saves a new task that runs as the caller, or as the service account the caller names.
func (s *Service) Create(ctx context.Context, actor Actor, in Input) (*Task, error) {
	// A task nobody named is named after its prompt. The prompt is checked by definition, so an empty or invalid one fails there, not here.
	named := strings.TrimSpace(in.Name) != ""
	if !named {
		in.Name = nameFromPrompt(in.Prompt)
	}
	t, err := s.checkNew(ctx, actor, in)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	switch t.Trigger.Type {
	case TriggerOnce:
		at := now
		if t.Trigger.RunAt != nil {
			at = *t.Trigger.RunAt
		}
		t.NextRunAt = &at
	case TriggerSchedule:
		at, err := t.Trigger.next(now)
		if err != nil {
			return nil, invalid("trigger.cron", err.Error())
		}
		t.NextRunAt = &at
	}
	// Two people asking the same question get two tasks: a name taken from a prompt gets a number rather than failing. A name someone chose still has to be free.
	base := t.Name
	for n := 2; ; n++ {
		created, err := s.store.createTask(ctx, t, actor, in.DraftID, s.cfg.Plan.Tasks)
		if errors.Is(err, ErrAlreadyExists) && !named && n <= maxAutoNameTries {
			t.Name = fmt.Sprintf("%s (%d)", base, n)
			continue
		}
		if err != nil {
			return nil, err
		}
		s.events.invalidate()
		s.logCreatedFromDraft(ctx, actor, created, in.DraftID)
		s.forgetDraft(ctx, actor, in.DraftID)
		s.published(ctx, created)
		created.NeedsSwitchingOn, created.PausedFor = t.NeedsSwitchingOn, t.PausedFor
		s.withModels(ctx, []*Task{created})
		return created, nil
	}
}

// checkNew holds a new task to every rule a save does, without saving it: its definition, its bindings and trigger, who it runs as and who approves. Create and the check of a draft share it.
func (s *Service) checkNew(ctx context.Context, actor Actor, in Input) (*Task, error) {
	t, err := s.definition(in)
	if err != nil {
		return nil, err
	}
	if err := s.checkActions(ctx, actor, t, in); err != nil {
		return nil, err
	}
	if err := s.checkModels(ctx, t, nil); err != nil {
		return nil, err
	}
	if t.RunAs, err = s.runAs(ctx, actor, in.RunAsServiceAccountID); err != nil {
		return nil, err
	}
	t.Owner = actor.owner()
	if t.ReportsTo, err = s.checkReportsTo(ctx, actor, in.ReportsTo, nil); err != nil {
		return nil, err
	}
	t.choosePosts(in.PostsReceived, nil)
	if err := s.checkRunAsMay(ctx, t); err != nil {
		return nil, err
	}
	if err := s.checkApprovers(ctx, t); err != nil {
		return nil, err
	}
	return t, s.waitForSwitches(ctx, t)
}

// logCreatedFromDraft ties a task to the draft it was made from in the action log. The task is saved by then, so a failure is logged, not returned: the draft's own entry already records what the model proposed.
func (s *Service) logCreatedFromDraft(ctx context.Context, actor Actor, t *Task, draftID string) {
	if _, err := uuid.Parse(draftID); err != nil {
		return
	}
	if err := s.store.logEvent(ctx, s.now(), actions.Entry{TaskID: t.ID, Kind: EventTaskCreatedFromDraft, Actor: actor.name(),
		Detail: map[string]any{"draft_id": draftID}}); err != nil {
		log.Error().Err(err).Str("task", t.ID).Msg("Recording the draft a task was made from")
	}
}

// checkActions validates a definition's action bindings and event trigger against what the runners and alert sources report now.
func (s *Service) checkActions(ctx context.Context, actor Actor, t *Task, in Input) error {
	var err error
	if t.Actions, err = s.checkBindings(ctx, actor, in.Actions); err != nil {
		return err
	}
	t.Reach = reachOf(t.Actions)
	return s.checkEventSources(ctx, t.Trigger)
}

// checkRunAsMay checks that whoever the task runs as may do what it is saved to do: use the tools it is given and query the sources it names. Each run asks again; this is so the person saving it hears of it rather than its first run.
func (s *Service) checkRunAsMay(ctx context.Context, t *Task) error {
	if len(t.Actions)+len(t.Sources) == 0 {
		return nil
	}
	id, err := s.access.Resolve(ctx, t.RunAs)
	if err != nil {
		return fmt.Errorf("resolving who the task runs as: %w", err)
	}
	ctx = id.Context(ctx)
	for i, name := range t.Sources {
		if !id.MayQuery(ctx, name) {
			return invalid(fmt.Sprintf("sources[%d]", i), fmt.Sprintf("%s has no permission to query %s", t.RunAs.Name, name))
		}
	}
	for i := range t.Actions {
		b := &t.Actions[i]
		does := "use"
		if b.Risk > int(pluginsdk.RiskRead) {
			does = "ask for"
		}
		if !id.MayUseSource(ctx, b.Source) {
			return invalid(fmt.Sprintf("actions[%d]", i), fmt.Sprintf("%s could not %s %s: they have no permission to use tools on %s", t.RunAs.Name, does, bindingTitle(b), b.Source))
		}
	}
	return nil
}

// maxAutoNameTries bounds the numbers tried for a name taken from a prompt.
const maxAutoNameTries = 50

// Rename changes only a task's name. Unlike Update it leaves who the task runs as and who last saved it alone, so renaming someone's task does not make it yours.
func (s *Service) Rename(ctx context.Context, actor Actor, id, name string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if err := checkText("name", name, 1, maxNameRunes, false); err != nil {
		return nil, err
	}
	if err := checkNoSecret("name", name); err != nil {
		return nil, err
	}
	if err := s.store.renameTask(ctx, id, name); err != nil {
		return nil, err
	}
	return s.getMirrored(ctx, id)
}

// Update replaces a task's definition. The task then runs as the caller, or as the service account the caller names: nobody can edit a task and have it keep someone else's access.
func (s *Service) Update(ctx context.Context, actor Actor, id string, in Input) (*Task, error) {
	existing, err := s.toChange(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = existing.Name
	}
	t, err := s.definition(in)
	if err != nil {
		return nil, err
	}
	t.ID = existing.ID
	if err := s.checkActions(ctx, actor, t, in); err != nil {
		return nil, err
	}
	if in.Enabled == nil {
		// Leaving enabled out of an edit keeps the task as it is: an edit does not resume a paused task.
		t.Enabled = existing.Enabled
	}
	if err := s.checkModels(ctx, t, existing); err != nil {
		return nil, err
	}
	if t.RunAs, err = s.runAs(ctx, actor, in.RunAsServiceAccountID); err != nil {
		return nil, err
	}
	t.Owner = actor.owner()
	if t.ReportsTo, err = s.checkReportsTo(ctx, actor, in.ReportsTo, existing.ReportsTo); err != nil {
		return nil, err
	}
	t.choosePosts(in.PostsReceived, existing)
	if err := s.checkRunAsMay(ctx, t); err != nil {
		return nil, err
	}
	if err := s.checkApprovers(ctx, t); err != nil {
		return nil, err
	}
	if in.Enabled == nil && !existing.Enabled {
		// An edit does not resume it, so it still says why it is paused
		t.PausedFor = existing.PausedFor
	}
	if err := s.waitForSwitches(ctx, t); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	switch t.Trigger.Type {
	case TriggerOnce:
		// A once task is not run again by an edit. A run_at it has not run for yet is scheduled.
		t.NextRunAt = nil
		if existing.Trigger.Type == TriggerOnce {
			t.NextRunAt = existing.NextRunAt
		}
		if t.Trigger.RunAt != nil {
			ran, err := s.store.hasSlotRun(ctx, id, *t.Trigger.RunAt)
			if err != nil {
				return nil, err
			}
			if !ran {
				at := *t.Trigger.RunAt
				t.NextRunAt = &at
			} else {
				t.NextRunAt = nil
			}
		}
	case TriggerSchedule:
		at, err := t.Trigger.next(now)
		if err != nil {
			return nil, invalid("trigger.cron", err.Error())
		}
		t.NextRunAt = &at
	}
	if t.limitChanged = t.spendsOtherwise(existing, now); t.limitChanged && t.MonthlyBudgetUSD != nil {
		month, err := s.ThisMonth(ctx, t)
		if err != nil {
			return nil, err
		}
		t.LimitReachedUntil = month.OverUntil
	}
	updated, err := s.store.updateTask(ctx, t, actor.name(), now)
	if err != nil {
		return nil, err
	}
	if existing.Trigger.Type == TriggerEvent && t.Trigger.Type != TriggerEvent {
		if err := s.store.cancelPendingEventRuns(ctx, id); err != nil {
			return nil, err
		}
	}
	s.events.invalidate()
	s.published(ctx, updated)
	updated.NeedsSwitchingOn, updated.PausedFor, updated.DisabledReason = t.NeedsSwitchingOn, t.PausedFor, t.DisabledReason
	s.withModels(ctx, []*Task{updated})
	return updated, nil
}

// Delete removes a task and its runs. The changes it asked for stay on record.
func (s *Service) Delete(ctx context.Context, actor Actor, id string) error {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return err
	}
	if err := s.store.deleteTask(ctx, id, actor.name(), s.now()); err != nil {
		return err
	}
	s.events.invalidate()
	s.unpublished(ctx, id)
	return nil
}

// Pause stops a task from running: its runs that have not started are cancelled, and one under way stops before it does anything more. A change its runner already has is let finish and recorded, since stopping half way could leave worse.
func (s *Service) Pause(ctx context.Context, actor Actor, id string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return nil, err
	}
	if err := s.store.setEnabled(ctx, id, false, "", nil, false, nil); err != nil {
		return nil, err
	}
	s.events.invalidate()
	return s.getMirrored(ctx, id)
}

// toChange returns the task with this id for actor to change, and ErrNotOwner when it is not theirs to change. Every method that changes a task at someone's request starts here; what the service does by itself does not.
func (s *Service) toChange(ctx context.Context, actor Actor, id string) (*Task, error) {
	t, err := s.store.getTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.access.MayChange(ctx, actor.Principal, t) {
		return nil, ErrNotOwner
	}
	return t, nil
}

// mayStart returns nil when actor, who may change t, may have it run now: they are who it runs as, or may have tasks run as its service account. An admin who is neither can save it, which makes it theirs and run as them.
func (s *Service) mayStart(ctx context.Context, actor Actor, t *Task) error {
	p := actor.Principal
	if p == nil {
		return ErrNotRunAs
	}
	switch t.RunAs.Type {
	case RunAsUser:
		if p.Type() == auth.PrincipalTypeUser && p.ID() != "" && p.ID() == t.RunAs.ID {
			return nil
		}
	case RunAsServiceAccount:
		sa, err := s.accounts.Get(ctx, t.RunAs.ID)
		if errors.Is(err, serviceaccount.ErrNotFound) {
			return ErrNotRunAs
		}
		if err != nil {
			return fmt.Errorf("reading service account: %w", err)
		}
		if err := s.access.MayRunAs(ctx, p, sa); err == nil {
			return nil
		}
	}
	return ErrNotRunAs
}

// mayRun returns nil when actor, who may change t, may have it run now, or have it run again from now on when resume is set. Having no model at all does not stop a resume: connecting one is enough. A model of its own that is gone would only pause it again.
func (s *Service) mayRun(ctx context.Context, actor Actor, t *Task, resume bool) error {
	if err := s.mayStart(ctx, actor, t); err != nil {
		return err
	}
	if _, err := s.resolveModels(ctx, t); modelStops(err, resume) {
		return err
	}
	if err := s.checkSwitches(ctx, t); err != nil {
		return err
	}
	if !resume && !t.Enabled {
		return t.paused()
	}
	return nil
}

// modelStops reports whether err, from resolving a task's model, keeps someone from running or resuming it.
func modelStops(err error, resume bool) bool {
	return errors.Is(err, ErrModelRemoved) || (!resume && errors.Is(err, ErrNoModel))
}

// Resume lets a paused task run again. A schedule continues from now; a once task that has not run yet keeps its slot. Only the principal the task runs as may resume it: otherwise anyone who may manage tasks could set a paused task running with someone else's access.
func (s *Service) Resume(ctx context.Context, actor Actor, id string) (*Task, error) {
	t, err := s.toChange(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	if err := s.mayRun(ctx, actor, t, true); err != nil {
		return nil, err
	}
	// One saved while a tool was off was not held to who could approve it, and those it names may have gone since
	if err := s.checkApprovers(ctx, t); err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			return nil, &ValidationError{Field: ve.Field, Message: strings.TrimSuffix(ve.Message, ".") + ". Edit the agent and choose who approves its changes, then resume it", Err: ve.Err}
		}
		return nil, err
	}
	var next *time.Time
	setNext := false
	if t.Trigger.Type == TriggerSchedule {
		at, err := t.Trigger.next(s.now())
		if err == nil {
			next, setNext = &at, true
		}
	}
	if err := s.store.setEnabled(ctx, id, true, "", next, setNext, t); err != nil {
		if errors.Is(err, errTaskTakenOver) {
			return nil, ErrNotOwner
		}
		return nil, err
	}
	s.events.invalidate()
	return s.getMirrored(ctx, id)
}

// RunNow queues a run of a task that is not paused, or returns the manual run already waiting. Only the principal the task runs as may ask: a run reads with that principal's access. A task that events start runs on the newest one it had, see lastEvent. The instance's run caps are checked now, so the caller hears about them.
func (s *Service) RunNow(ctx context.Context, actor Actor, id string) (*Run, error) {
	t, err := s.toChange(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	if stopped, err := allStopped(ctx, s.store.db); err != nil {
		return nil, err
	} else if stopped {
		return nil, ErrAllStopped
	}
	if err := s.mayRun(ctx, actor, t, false); err != nil {
		return nil, err
	}
	if err := s.checkPlan(ctx); err != nil {
		return nil, err
	}
	if err := s.checkBudget(ctx, t); err != nil {
		return nil, err
	}
	on, err := s.lastEvent(ctx, t)
	if err != nil {
		return nil, err
	}
	runID, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) {
		if err := stillRuns(ctx, tx, t); err != nil {
			return "", err
		}
		return queueManualRun(ctx, tx, id, actor.name(), on)
	})
	if err != nil {
		return nil, err
	}
	return s.store.getRun(ctx, runID, false)
}

// excerptRunes is how long a result excerpt on a list is.
const excerptRunes = 280

// excerptMarkup takes emphasis, code markers and escapes out of an excerpt, which is shown as one line of plain text.
var excerptMarkup = strings.NewReplacer(`\_`, "_", `\*`, "*", "**", "", "__", "", "`", "")

// ListRuns returns a task's runs, newest first, with the start of each result viewer may read.
func (s *Service) ListRuns(ctx context.Context, taskID string, f RunFilter, viewer auth.Principal) ([]*Run, int, RunCounts, error) {
	switch f.Kind {
	case "", RunsProblems, RunsChanges:
	default:
		return nil, 0, RunCounts{}, &ValidationError{Field: "kind", Message: "must be problems or changes"}
	}
	if _, err := s.store.getTask(ctx, taskID); err != nil {
		return nil, 0, RunCounts{}, err
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 25
	}
	f.Offset = max(f.Offset, 0)
	runs, total, counts, err := s.store.listRuns(ctx, taskID, f, viewer != nil)
	if err != nil {
		return nil, 0, RunCounts{}, err
	}
	if err := s.excerptsFor(ctx, viewer, runs); err != nil {
		return nil, 0, RunCounts{}, err
	}
	return runs, total, counts, nil
}

// GetRun returns a run and, when viewer may read it, what it read: its result, the record of its steps and the events that started it.
func (s *Service) GetRun(ctx context.Context, id string, viewer auth.Principal) (*Run, error) {
	r, err := s.store.getRun(ctx, id, viewer != nil)
	if err != nil {
		return nil, err
	}
	full := false
	if viewer != nil {
		t, err := s.store.getTask(ctx, r.TaskID)
		if err != nil {
			return nil, err
		}
		if full = s.mayReadRun(ctx, viewer, t, r); !full {
			r.Result = nil
		}
	}
	if !full {
		r.withholdWhy()
	}
	if full {
		if r.Steps, err = s.store.listSteps(ctx, r.ID); err != nil {
			return nil, err
		}
		if r.FinishedAt != nil {
			r.HeldClass, r.HeldWhy = r.Held.Class.Known(), r.Held.Why
		}
		if r.Models, err = s.usage.Models(ctx, modelusage.Filter{RunID: r.ID}); err != nil {
			return nil, err
		}
	}
	// Events are reduced to what the run-as principal may see when the run starts. Until then, or when a run ended before that, they are unfiltered, so only counted.
	if !full || !filteredDetail(r.TriggerDetail) {
		r.TriggerDetail = eventCountOnly(r.TriggerDetail)
	}
	return r, nil
}

// CancelRun cancels a run that has not started or asks a running one to stop.
func (s *Service) CancelRun(ctx context.Context, actor Actor, id string) (*Run, error) {
	r, err := s.store.getRun(ctx, id, false)
	if err != nil {
		return nil, err
	}
	if _, err := s.toChange(ctx, actor, r.TaskID); err != nil {
		return nil, err
	}
	if err := s.store.requestCancel(ctx, id); err != nil {
		return nil, err
	}
	return s.store.getRun(ctx, id, false)
}

// checkPlan refuses a run the instance's caps have no room for.
func (s *Service) checkPlan(ctx context.Context) error {
	now := s.now()
	if limit := s.cfg.Plan.RunsPerDay; limit > 0 {
		n, err := s.store.runsStartedSince(ctx, now.Add(-24*time.Hour), true)
		if err != nil {
			return err
		}
		if n >= limit {
			return &limitspkg.ErrLimitExceeded{
				Resource: limitspkg.Resource("task_runs_per_day"), Current: n, Limit: limit,
				Message: fmt.Sprintf("This run did not start, because agents here may start %d runs a day.", limit),
			}
		}
	}
	if limit := s.cfg.Plan.TokensPerMonth; limit > 0 {
		n, err := s.store.tokensSince(ctx, monthStart(now))
		if err != nil {
			return err
		}
		if n >= limit {
			return monthError(now, n, limit)
		}
	}
	return nil
}

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Start runs the scheduler, the runner and the event router until Stop.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
	s.startScheduler(ctx)
	s.events.start(ctx)
	s.startTriggers(ctx)
	s.startAlertWatch(ctx)
	if s.models != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.runLoop(ctx)
		}()
	}
	log.Info().Str("replica", s.replica).Bool("models", s.models != nil).Msg("Tasks started")
}

// FlushEvents records what agents were told of after Stop, such as the pipeline runs that the server ended last. The next server starts the agents that wait for it.
func (s *Service) FlushEvents() { s.events.flush(context.Background()) }

// Stop ends background work. Runs in progress on this replica end as interrupted.
func (s *Service) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	if s.unsubscribe != nil {
		s.unsubscribe()
		s.unsubscribe = nil
	}
	cancel()
	s.stopScheduler()
	s.stopAlertWatch()
	s.wg.Wait()
}
