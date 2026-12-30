// Package dataquery lets agents and users query catalogued data sources through
// Marmot. Every query runs as the requesting principal, is checked by the
// configured authorizer, is recorded, and comes back with the catalog's
// view of the data it touched.
package dataquery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-playground/validator/v10"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

var (
	ErrDenied           = errors.New("query denied by policy")
	ErrQueryUnsupported = errors.New("plugin does not support queries")
	// ErrQueryFailed wraps errors the source itself reported while planning
	// or running a statement, such as a syntax error or a missing table.
	ErrQueryFailed = errors.New("query failed")
	// ErrPluginsLoading means the source's plugin is not registered yet because Marmot is still installing and loading plugins after starting, so the caller should retry shortly rather than treat the source as broken.
	ErrPluginsLoading = errors.New("plugins are still loading")
)

// pluginLoadWait is how long a query waits for plugin loading to finish when its source's plugin is not registered yet, so a query sent just after a restart runs instead of failing.
var pluginLoadWait = 20 * time.Second

// pluginLoadState reports whether startup plugin loading has finished; plugin.LoadState satisfies it.
type pluginLoadState interface {
	Ready() bool
	Done() <-chan struct{}
}

// maxStatement is how many bytes a statement may have. A plugin plans it in a process of its own, which a list of values without end can bring down.
const maxStatement = 256 << 10

// Clients that run queries, recorded on each query.
const (
	ClientAPI = "api"
	ClientMCP = "mcp"
	ClientCLI = "cli"
	// ClientEditor is a query run from the web UI's query editors.
	ClientEditor = "editor"
	// ClientAssistant is a query Ask Marmot ran for the person it was talking to. It reaches the data through the MCP tools, but no AI client of the person's has connected.
	ClientAssistant = "assistant"
	// ClientPage is a query Marmot ran to make or refresh a page for its owner.
	ClientPage = "page"
)

// QueryRunner dispatches plan and execute calls to long-running plugin
// instances. Implemented by plugin.InstanceManager.
type QueryRunner interface {
	PlanQuery(ctx context.Context, pluginID string, config map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error)
	ExecuteQuery(ctx context.Context, pluginID string, config map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error)
	Status() []plugin.InstanceStatus
}

// ServedRunner sends queries to plugins that run outside Marmot and serve their own sources. Implemented by pluginserve.Hub. origin travels beside the plugin SDK's request, which has no field for it, so the serving plugin can record what caused each query. The stream ExecuteQuery returns implements ReceiptStream.
type ServedRunner interface {
	PlanQuery(ctx context.Context, source, origin string, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error)
	ExecuteQuery(ctx context.Context, source, queryID, origin string, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error)
}

// Source is an ingestion source that answers data queries. Config is the
// stored config, with sensitive fields still encrypted, and never leaves the
// service.
type Source struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	PluginID      string `json:"plugin_id"`
	IngestOnQuery bool   `json:"ingest_on_query"`
	// Served is set when a plugin running outside Marmot answers this source's queries; Marmot then holds no usable config for it.
	Served bool           `json:"served"`
	Config map[string]any `json:"-"`
	// Writer is what the source's pipeline signs with when it describes an asset, which nobody else can. Without it no query is sent to a database the settings don't lead to.
	Writer string `json:"-"`
	// CheckTables lets Marmot measure the source's tables by itself (see Checks).
	CheckTables bool `json:"-"`

	// Activity, filled in when sources are listed.
	TableCount      int        `json:"table_count"`
	QueriesLastWeek int64      `json:"queries_last_week"`
	LastQueriedAt   *time.Time `json:"last_queried_at,omitempty"`
} // @name QuerySource

// SourceProvider resolves queryable sources from ingestion sources. It is
// implemented at the wiring layer over the schedule service so the query domain stays
// decoupled from the ingestion domain.
type SourceProvider interface {
	ListQueryableSources(ctx context.Context, search string, limit, offset int) ([]*Source, int, error)
	GetQueryableSource(ctx context.Context, name string) (*Source, error)
}

// Explainer is a SourceProvider that can say why a source answers no queries, in words principal may hear. err is what stopped the query. It returns nil when it knows no better reason, and a reason that matches ErrSourceNotFound or ErrQueryUnsupported otherwise, or err itself for a SignInError.
type Explainer interface {
	WhyNoQueries(ctx context.Context, principal auth.Principal, name string, err error) error
}

// explain is why a source could not be queried, as far as the provider can tell, or else err.
func (s *service) explain(ctx context.Context, principal auth.Principal, name string, err error) error {
	if e, ok := s.sources.(Explainer); ok {
		if why := e.WhyNoQueries(ctx, principal, name, err); why != nil {
			return why
		}
	}
	return err
}

// told is failed with what the source said in err, as far as principal may hear it, and with what can be done about it when it did not accept Marmot's sign-in.
func (s *service) told(ctx context.Context, principal auth.Principal, input QueryInput, err error, failed func(said string) error) error {
	said := pluginMessage(err)
	if !principal.HasPermission("ingestion", "manage") {
		said = ForAReader(err)
	}
	if !SignInRefused(err) {
		return failed(said)
	}
	return s.explain(ctx, principal, input.Source, &SignInError{failed(said)})
}

// IngestTrigger enqueues an asynchronous catalog refresh for a source. A
// nil trigger disables ingest-on-query.
type IngestTrigger interface {
	TriggerIngest(ctx context.Context, sourceID string) error
}

// Options carries the data query settings from the config file.
type Options struct {
	QueryTimeout   time.Duration
	MaxRowsDefault int64
	MaxRowsCap     int64
	// IngestSourceInterval is the minimum gap between query-triggered
	// refreshes of one source; IngestGlobalInterval is the minimum gap
	// between any two, so query traffic cannot turn into ingestion load.
	IngestSourceInterval time.Duration
	IngestGlobalInterval time.Duration
	// Lineage, when set, catalogs the service accounts that query as Agent assets with observed lineage from the tables they read; ConsumerInterval is the minimum gap between writes of one edge.
	Lineage          ObservedLineage
	ConsumerInterval time.Duration
	// Served routes queries for sources served from outside Marmot. When nil, such sources cannot be queried.
	Served ServedRunner
	// Authorizer decides which tables a caller may query. When nil, anyone
	// holding assets:query may query every queryable source; the cloud
	// distribution supplies one backed by its IAM. One that is set is taken to
	// decide by table, so statements are read for tables their plans leave out.
	Authorizer Authorizer
	// Notifier and Grantors tell the people who can grant access about access requests. When either is nil, requests are recorded without notifying anyone.
	Notifier Notifier
	Grantors Grantors
	// PipelineIdentity gives a query on a source whose config signs in with
	// Marmot's identity the means to mint the pipeline's tokens, naming the
	// person or agent the query is for. It writes the audience it derives
	// into config. Nil leaves such a source unable to sign in.
	PipelineIdentity func(ctx context.Context, source *Source, config map[string]any, actor string) (context.Context, error)
	// Connections exchanges a connection in a source's decrypted config, such as a Connect to GitHub grant, for a short-lived credential before the plugin sees it. When nil, configs reach the plugin as stored.
	Connections ConnectionInjector
	// Replaced says which of some assets are replaced by which table, as far as the principal may know. When nil, tables are listed without that.
	Replaced func(ctx context.Context, principal auth.Principal, assetIDs []string) (map[string]*asset.Replaced, error)
	// Sight says which tables somebody may view, so that a query never tells of another when its database is chosen. When nil, whoever holds assets:view views them all.
	Sight sight.Sight
}

// ConnectionInjector sets a short-lived credential in an in-memory plugin config in place of its connection. *githubconnect.Injector satisfies it.
type ConnectionInjector interface {
	Inject(ctx context.Context, pluginID string, config map[string]any, write bool) ([]string, error)
}

// injectConnection asks for a read credential: a query only reads.
func (s *service) injectConnection(ctx context.Context, pluginID string, config map[string]any) error {
	if s.opts.Connections == nil {
		return nil
	}
	if _, err := s.opts.Connections.Inject(ctx, pluginID, config, false); err != nil {
		return fmt.Errorf("connecting source: %w", err)
	}
	return nil
}

// QueryInput is one statement to run against a queryable source.
type QueryInput struct {
	Source    string `json:"source" validate:"required"`
	Statement string `json:"statement" validate:"required"`
	MaxRows   int64  `json:"max_rows,omitempty"`

	// Agent and Credential are set by the transport, never by the caller: the client that identified itself on the caller's behalf, such as an MCP client's name, and the kind of credential the request authenticated with.
	Agent      string `json:"-"`
	Credential string `json:"-"`
	// Origin is set in-process by whatever caused the query, such as task_run:<id>, so the query log and a serving plugin's audit can be traced back to it. Like Agent, it never comes from request input.
	Origin string `json:"-"`
	// Consumer is the MRN of the asset that reads the data when that is not the principal, such as the agent whose run this is. Lineage is then drawn to it alone. Like Origin, it never comes from request input.
	Consumer string `json:"-"`
} // @name QueryRunInput

// QueryColumn describes one result column.
type QueryColumn struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
} // @name QueryColumn

// QueryResult carries rows back together with the query's id in the query
// log and the catalog context of everything it touched.
type QueryResult struct {
	QueryID        string         `json:"query_id"`
	Columns        []QueryColumn  `json:"columns"`
	Rows           [][]any        `json:"rows"`
	RowCount       int64          `json:"row_count"`
	Truncated      bool           `json:"truncated"`
	ReferencedMRNs []string       `json:"referenced_mrns"`
	Context        []AssetContext `json:"context,omitempty"`
	// WholeSource is set when the query needed access to the whole source and ReferencedMRNs does not say so: the statement names, or may name, a table the plan does not, or access was not decided by table and nobody looked.
	WholeSource bool `json:"-"`
	// Database is the one the statement ran in, for a source with tables in several and settings that name none.
	Database string `json:"database,omitempty"`
	// Elsewhere says that other databases the caller may view have tables of the same names.
	Elsewhere string `json:"-"`
} // @name QueryResult

// Service is data querying: queryable sources, policy-checked query execution
// and the query log.
type Service interface {
	// Admits reports whether a principal may use data queries at all.
	Admits(ctx context.Context, principal auth.Principal) bool
	// MayRead reports whether a principal may query these resources of a source, decided as Query does: resources are the ReferencedMRNs of an earlier result, passed on as they are, with SourceMRN after them when it says WholeSource. It gives ErrSourceNotFound for a source that is gone.
	MayRead(ctx context.Context, principal auth.Principal, sourceName string, resources []string) (bool, error)
	ListSources(ctx context.Context, filter SourceFilter) ([]*Source, int, error)
	ListSourceTables(ctx context.Context, principal auth.Principal, sourceName, search string, limit int) ([]SourceTable, error)
	// PreviewAsset returns where and how to preview one catalogued table, or ErrSourceNotFound when no source the principal may query reaches it.
	PreviewAsset(ctx context.Context, principal auth.Principal, assetID string) (*AssetPreview, error)
	InstanceStatus() []plugin.InstanceStatus

	Query(ctx context.Context, principal auth.Principal, input QueryInput, client string) (*QueryResult, error)
	// Cancel stops a query running on this replica. The caller decides who may cancel which query.
	Cancel(ctx context.Context, id string) error
	GetQuery(ctx context.Context, id string) (*Query, error)
	ListQueries(ctx context.Context, filter QueryFilter) ([]*Query, int, error)
	// EachQuery streams every query the filter matches, newest first, for exports.
	EachQuery(ctx context.Context, filter QueryFilter, fn func(*Query) error) error
	RequestAccess(ctx context.Context, principal auth.Principal, input AccessRequestInput) (*AccessRequest, error)

	Stats(ctx context.Context, filter StatsFilter) (*Stats, error)
	SourceStats(ctx context.Context, source string, filter StatsFilter) (*SourceStats, error)
	// AssetStats summarises the queries that read one asset, for its Queries tab.
	AssetStats(ctx context.Context, mrn string, filter StatsFilter) (*AssetStats, error)
}

type service struct {
	repo       Repository
	sources    SourceProvider
	assets     asset.Service
	runner     QueryRunner
	ingest     *ingestThrottle
	consumers  *consumerRecorder
	encryptor  *crypto.Encryptor
	opts       Options
	validator  *validator.Validate
	authorizer Authorizer
	// byTable is set when access can differ between the tables of a source.
	byTable   bool
	running   *runningQueries
	loadState pluginLoadState
	// databases holds keptDatabases by source ID.
	databases sync.Map
}

func NewService(repo Repository, sources SourceProvider, assets asset.Service, runner QueryRunner, ingest IngestTrigger, encryptor *crypto.Encryptor, opts Options) Service {
	authorizer := opts.Authorizer
	if authorizer == nil {
		authorizer = permissionAuthorizer{}
	}
	if opts.Sight == nil {
		opts.Sight = sight.ByPermission(nil)
	}
	return &service{
		authorizer: authorizer,
		byTable:    opts.Authorizer != nil,
		repo:       repo,
		sources:    sources,
		assets:     assets,
		runner:     runner,
		ingest:     newIngestThrottle(ingest, opts.IngestSourceInterval, opts.IngestGlobalInterval),
		consumers:  newConsumerRecorder(assets, opts.Lineage, opts.ConsumerInterval),
		encryptor:  encryptor,
		opts:       opts,
		validator:  validator.New(),
		running:    newRunningQueries(),
		loadState:  plugin.GetLoadState(),
	}
}

// SourceFilter pages and searches queryable sources. Search matches the
// source name or plugin. Principal, when set, narrows the list to the sources it may query.
type SourceFilter struct {
	Search    string
	Limit     int
	Offset    int
	Principal auth.Principal
}

// maxVisibleSources bounds how many sources are read to narrow a restricted principal's list, which is filtered after the read.
const maxVisibleSources = 1000

func (s *service) Admits(ctx context.Context, principal auth.Principal) bool {
	return s.authorizer.Admits(ctx, principal)
}

func (s *service) MayRead(ctx context.Context, principal auth.Principal, sourceName string, resources []string) (bool, error) {
	if !s.authorizer.Admits(ctx, principal) {
		return false, nil
	}
	source, err := s.sources.GetQueryableSource(ctx, sourceName)
	if err != nil {
		return false, err
	}
	if len(resources) == 0 {
		// Nothing says what was read, so all of the source must be allowed
		resources = []string{SourceMRN(source.Name)}
	}
	decision, err := s.authorizer.Authorize(ctx, principal, source, resources)
	if err != nil {
		return false, fmt.Errorf("checking access: %w", err)
	}
	return decision.Allowed, nil
}

func (s *service) ListSources(ctx context.Context, filter SourceFilter) ([]*Source, int, error) {
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	sources, total, err := s.visibleSources(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	if err := s.repo.SourceActivity(ctx, sources); err != nil {
		log.Warn().Err(err).Msg("Failed to load query source activity")
	}
	return sources, total, nil
}

// visibleSources lists the page of sources the filter's principal may query. Restricted principals are narrowed after the read, since the sources they reach through single tables are only known to the catalog.
func (s *service) visibleSources(ctx context.Context, filter SourceFilter) ([]*Source, int, error) {
	search := strings.TrimSpace(filter.Search)
	if filter.Principal == nil {
		return s.sources.ListQueryableSources(ctx, search, filter.Limit, filter.Offset)
	}
	visibility, err := s.authorizer.Visible(ctx, filter.Principal)
	if err != nil {
		return nil, 0, err
	}
	if visibility.All {
		return s.sources.ListQueryableSources(ctx, search, filter.Limit, filter.Offset)
	}

	all, _, err := s.sources.ListQueryableSources(ctx, search, maxVisibleSources, 0)
	if err != nil {
		return nil, 0, err
	}
	var partial []string
	for _, source := range all {
		if !visibility.coversSource(source.ID) {
			partial = append(partial, source.ID)
		}
	}
	reachable := map[string]bool{}
	if len(partial) > 0 && visibility.Assets != nil {
		ids, err := s.repo.SourcesWithTables(ctx, partial, visibility.Assets)
		if err != nil {
			return nil, 0, err
		}
		for _, id := range ids {
			reachable[id] = true
		}
	}
	visible := make([]*Source, 0, len(all))
	for _, source := range all {
		if visibility.coversSource(source.ID) || reachable[source.ID] {
			visible = append(visible, source)
		}
	}
	total := len(visible)
	start := min(filter.Offset, total)
	end := min(start+filter.Limit, total)
	return visible[start:end], total, nil
}

func (s *service) InstanceStatus() []plugin.InstanceStatus {
	return s.runner.Status()
}

func (s *service) GetQuery(ctx context.Context, id string) (*Query, error) {
	q, err := s.repo.GetQuery(ctx, id)
	if err != nil {
		return nil, err
	}
	s.running.fillProgress(q)
	return q, nil
}

func (s *service) EachQuery(ctx context.Context, filter QueryFilter, fn func(*Query) error) error {
	return s.repo.EachQuery(ctx, filter, fn)
}

func (s *service) Cancel(_ context.Context, id string) error {
	if !s.running.cancel(id) {
		return ErrNotRunning
	}
	return nil
}

func (s *service) ListQueries(ctx context.Context, filter QueryFilter) ([]*Query, int, error) {
	if filter.Limit <= 0 || filter.Limit > 500 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	queries, total, err := s.repo.ListQueries(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	for _, q := range queries {
		s.running.fillProgress(q)
	}
	return queries, total, nil
}

// maxStatsSpan bounds a stats window so a dashboard cannot ask for years of
// hourly points.
const maxStatsSpan = 90 * 24 * time.Hour

// Stats summarises activity over a window. The window defaults to the last
// day, hourly; spans over three days default to daily points.
func (s *service) Stats(ctx context.Context, filter StatsFilter) (*Stats, error) {
	now := time.Now().UTC()
	if filter.To.IsZero() || filter.To.After(now.Add(time.Hour)) {
		filter.To = now.Truncate(time.Hour).Add(time.Hour)
	}
	if filter.From.IsZero() {
		filter.From = filter.To.Add(-24 * time.Hour)
	}
	if !filter.From.Before(filter.To) {
		return nil, fmt.Errorf("%w: from must be before to", ErrInvalidInput)
	}
	if filter.To.Sub(filter.From) > maxStatsSpan {
		return nil, fmt.Errorf("%w: the window can span at most 90 days", ErrInvalidInput)
	}
	switch filter.Interval {
	case "":
		filter.Interval = IntervalHour
		if filter.To.Sub(filter.From) > 72*time.Hour {
			filter.Interval = IntervalDay
		}
	case IntervalHour, IntervalDay:
	default:
		return nil, fmt.Errorf("%w: interval must be hour or day", ErrInvalidInput)
	}
	if filter.Limit <= 0 || filter.Limit > 50 {
		filter.Limit = 6
	}
	return s.repo.Stats(ctx, filter)
}

// Query plans the statement through the source's plugin, checks the plan
// with the authorizer, records the attempt, executes, and attaches
// the catalog context of every referenced asset. Denied queries are
// recorded too, and so are statements that could not be planned.
func (s *service) Query(ctx context.Context, principal auth.Principal, input QueryInput, client string) (result *QueryResult, err error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := validateOrigin(input.Origin); err != nil {
		return nil, err
	}
	if len(input.Statement) > maxStatement {
		return nil, fmt.Errorf("%w: a statement can be at most %d KB long, and this one is longer. Put a long list of values in a table and join it instead", ErrInvalidInput, maxStatement>>10)
	}

	// A caller who may not query at all is refused before the source is looked up or the statement planned, so neither the source's existence nor the statement's errors reach them; the attempt is still recorded.
	if !s.authorizer.Admits(ctx, principal) {
		decision := permissionRefusal(&Source{Name: input.Source})
		record := s.newRecord(principal, input, client, &Source{Name: input.Source}, nil, decision)
		return nil, s.refuse(ctx, principal, record, decision)
	}

	source, err := s.sources.GetQueryableSource(ctx, input.Source)
	if err != nil {
		return nil, s.explain(ctx, principal, input.Source, err)
	}

	var runner sourceRunner
	var record *Query
	// The query log would otherwise lack it or have it run for ever. The reason of one that was let through stays that, since the source is not to blame
	about := fault.About{"source": source.Name}
	defer fault.Caught(about, "Running a query failed", func() {
		result, err = nil, fault.Err
		if record == nil {
			s.recordUnplanned(ctx, principal, input, client, source, fault.Err)
			return
		}
		msg := fault.Err.Error()
		var receipt *RunnerReceipt
		if _, served := runner.(servedRunner); served {
			receipt = &RunnerReceipt{Status: ReceiptMissing, Problem: "Marmot broke off before it read the receipt"}
		}
		s.complete(ctx, record.ID, QueryOutcome{Status: StatusFailed, Error: &msg, Receipt: receipt})
	})

	runner, err = s.runnerFor(ctx, source)
	if err != nil {
		return nil, s.explain(ctx, principal, source.Name, err)
	}

	maxRows := s.opts.MaxRowsDefault
	if input.MaxRows > 0 {
		maxRows = min(input.MaxRows, s.opts.MaxRowsCap)
	}
	// One row past the limit is requested so a full result can be told apart
	// from a truncated one; execute never returns it.
	req := pluginsdk.QueryRequest{
		Statement: input.Statement,
		MaxRows:   maxRows + 1,
		Identity:  principal.AuditSubject(),
	}

	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, s.opts.QueryTimeout)
	defer cancelTimeout()
	queryCtx, cancel := context.WithCancelCause(timeoutCtx)
	defer cancel(nil)

	at, err := s.placeOf(queryCtx, principal, source, input.Statement)
	if err != nil {
		return nil, fmt.Errorf("finding the database to query: %w", err)
	}
	resources, database, err := s.planIn(queryCtx, runner, at, func() ([]string, error) {
		return s.planResources(queryCtx, source, runner, input.Origin, req)
	})
	if said, ok := asMisplaced(err); ok {
		s.recordUnplanned(ctx, principal, input, client, source, said)
		return nil, err
	}
	wholeSource := err == nil && !slices.ContainsFunc(resources, isSourceMRN) && (!s.byTable || s.leavesOut(queryCtx, dialectOf(source.PluginID), input.Statement, resources))
	if err == nil {
		// Reading the statement stops when the query does, and access is not to be decided on what was not read
		err = queryCtx.Err()
	}
	if err != nil {
		s.recordUnplanned(ctx, principal, input, client, source, err)
		if source.Served {
			if why := s.explain(ctx, principal, source.Name, err); !errors.Is(why, err) {
				return nil, why
			}
		}
		return nil, s.told(ctx, principal, input, err, func(said string) error { return fmt.Errorf("%w: %s", ErrQueryFailed, said) })
	}

	// The query log and the result keep to what the plan says, since only access turns on a table it left out
	needed := resources
	if wholeSource {
		needed = append(slices.Clone(resources), SourceMRN(source.Name))
	}
	decision, err := s.authorizer.Authorize(ctx, principal, source, needed)
	if err != nil {
		return nil, fmt.Errorf("checking access: %w", err)
	}

	entry := s.newRecord(principal, input, client, source, resources, decision)
	if !decision.Allowed {
		return nil, s.refuse(ctx, principal, entry, decision)
	}
	if !at.several {
		database = ""
	} else if database = cmp.Or(database, databaseOf(resources)); database != "" {
		if entry.DecisionDetail == nil {
			entry.DecisionDetail = map[string]any{}
		}
		entry.DecisionDetail["database"] = database
	}
	if err := s.repo.CreateQuery(ctx, entry); err != nil {
		return nil, err
	}
	record = entry
	about["query_id"] = record.ID

	progress := s.running.add(record.ID, cancel)
	defer s.running.remove(record.ID)

	result, receipt, execErr := s.execute(queryCtx, runner, record.ID, input.Origin, req, maxRows, progress)
	if execErr != nil {
		// A query stopped by its caller, through Cancel or by hanging up, is cancelled rather than failed, and keeps the rows it had received.
		if errors.Is(context.Cause(queryCtx), errCancelled) || errors.Is(ctx.Err(), context.Canceled) {
			rows := progress.Load()
			s.complete(ctx, record.ID, QueryOutcome{Status: StatusCancelled, Reason: ReasonCancelled, RowsReturned: &rows, Receipt: receipt})
			return nil, fmt.Errorf("%w: the query was cancelled", ErrCancelled)
		}
		msg := pluginMessage(execErr)
		s.complete(ctx, record.ID, QueryOutcome{Status: StatusFailed, Reason: failureReason(execErr), Error: &msg, Receipt: receipt})
		return nil, s.told(ctx, principal, input, execErr, func(said string) error { return &FailedError{ReferencedMRNs: resources, Message: said} })
	}

	assetContext := s.assetContext(ctx, resources, result.Columns)
	s.complete(ctx, record.ID, QueryOutcome{
		Status:       StatusCompleted,
		RowsReturned: &result.RowCount,
		Truncated:    result.Truncated,
		Context:      assetContext,
		Receipt:      receipt,
	})
	result.QueryID = record.ID
	result.ReferencedMRNs, result.WholeSource = resources, wholeSource
	result.Context = assetContext
	result.Database, result.Elsewhere = database, at.others(database)

	// The query is over and logged, so nothing that goes wrong from here may take its answer away
	_ = fault.Try(fault.About{"query_id": record.ID, "source": source.Name}, "Following up a finished query failed", func() error {
		// Refresh the source's catalog off the back of real usage, so a
		// query-only source populates itself and busy sources stay current.
		// Async and rate-limited, so it never adds to query latency.
		if source.IngestOnQuery {
			s.ingest.maybeTrigger(source.ID)
		}
		if input.Consumer != "" {
			s.consumers.recordFor(input.Consumer, resources)
		} else {
			s.consumers.record(principal, resources)
		}
		return nil
	})
	return result, nil
}

// FailedError is a query that its source ran and could not finish. It matches ErrQueryFailed. Message is what the source said, which may quote a value from the tables it was reading.
type FailedError struct {
	ReferencedMRNs []string
	Message        string
}

func (e *FailedError) Error() string { return fmt.Sprintf("%v: %s", ErrQueryFailed, e.Message) }

func (e *FailedError) Unwrap() error { return ErrQueryFailed }

// errCancelled is the cause a query's context carries when Cancel stopped it.
var errCancelled = errors.New("cancelled by request")

// ErrCancelled is returned to a caller whose query was cancelled.
var ErrCancelled = errors.New("query cancelled")

// newRecord builds the log entry for a query, naming the service account behind a machine caller and the agent that spoke for it.
func (s *service) newRecord(principal auth.Principal, input QueryInput, client string, source *Source, resources []string, decision Decision) *Query {
	record := &Query{
		PrincipalType:  string(principal.Type()),
		PrincipalID:    principal.ID(),
		AuditSubject:   principal.AuditSubject(),
		Client:         client,
		SourceName:     source.Name,
		Statement:      input.Statement,
		ReferencedMRNs: resources,
		Decision:       DecisionAllowed,
		DecisionDetail: decisionDetail(decision, principal),
		Status:         StatusRunning,
		OutcomeReason:  decision.Rule,
	}
	if source.ID != "" {
		record.SourceID = &source.ID
	}
	if principal.Type() == auth.PrincipalTypeServiceAccount {
		name := principal.DisplayName()
		record.ServiceAccount = &name
	}
	if agent := strings.TrimSpace(input.Agent); agent != "" {
		agent = truncate(agent, 255)
		record.Agent = &agent
	}
	if input.Credential != "" {
		credential := input.Credential
		record.Credential = &credential
	}
	if input.Origin != "" {
		origin := input.Origin
		record.Origin = &origin
	}
	if decision.Allowed {
		if record.OutcomeReason == "" {
			record.OutcomeReason = ReasonRole
		}
	} else {
		record.Decision = DecisionDenied
		record.Status = StatusDenied
		if record.OutcomeReason == "" {
			record.OutcomeReason = ReasonPermission
		}
	}
	return record
}

// refuse records a denied query and returns the structured refusal for it.
func (s *service) refuse(ctx context.Context, principal auth.Principal, record *Query, decision Decision) error {
	if err := s.repo.CreateQuery(ctx, record); err != nil {
		return err
	}
	s.complete(ctx, record.ID, QueryOutcome{Status: StatusDenied, Reason: record.OutcomeReason})
	roles := principal.Roles()
	if roles == nil {
		roles = []string{}
	}
	return &DeniedError{Refusal: Refusal{
		QueryID:    record.ID,
		Reason:     decision.Reason,
		Rule:       record.OutcomeReason,
		Permission: decision.Permission,
		Policy:     decision.Policy,
		Needed:     decision.Needed,
		Resources:  decision.Resources,
		Roles:      roles,
		Source:     record.SourceName,
		DecidedAt:  record.StartedAt,
	}}
}

// recordUnplanned records a statement its source could not plan. Nothing ran and no access was decided, so it is kept as refused, with the source's own error as the reason. The caller gets that error either way, so a record that cannot be written is logged.
func (s *service) recordUnplanned(ctx context.Context, principal auth.Principal, input QueryInput, client string, source *Source, planErr error) {
	msg := pluginMessage(planErr)
	reason := failureReason(planErr)
	if errors.Is(ctx.Err(), context.Canceled) {
		reason, msg = ReasonCancelled, "the query was cancelled"
	}
	record := s.newRecord(principal, input, client, source, nil, Decision{Rule: reason, Reason: msg})
	if err := s.repo.CreateQuery(context.WithoutCancel(ctx), record); err != nil {
		log.Error().Err(err).Str("source", source.Name).Msg("Failed to record a data query that could not be planned")
		return
	}
	status := StatusDenied
	if errors.Is(planErr, fault.Err) {
		status = StatusFailed
	}
	s.complete(ctx, record.ID, QueryOutcome{Status: status, Reason: reason, Error: &msg})
}

// failureReason sorts a planning or execution error into the outcome reasons the audit filters by.
func failureReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return ReasonTimeout
	}
	if st, ok := status.FromError(err); ok {
		switch st.Code() {
		case codes.DeadlineExceeded:
			return ReasonTimeout
		case codes.Unavailable:
			return ReasonUnreachable
		}
	}
	return ReasonSourceError
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// sourceRunner plans and executes queries for one source. Only served sources use origin; a local plugin process has no audit of its own to put it in.
type sourceRunner interface {
	plan(ctx context.Context, origin string, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error)
	execute(ctx context.Context, queryID, origin string, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error)
}

// runnerFor picks how a source's queries run: through a long-running local plugin process with the decrypted stored config, or through the plugin that serves the source from outside Marmot, which holds its own config.
func (s *service) runnerFor(ctx context.Context, source *Source) (sourceRunner, error) {
	if source.Served {
		if s.opts.Served == nil {
			return nil, fmt.Errorf("%w: serving plugins is not enabled", ErrQueryUnsupported)
		}
		return servedRunner{runner: s.opts.Served, source: source.Name}, nil
	}

	entry, err := s.loadedPlugin(ctx, source.PluginID)
	if errors.Is(err, ErrPluginsLoading) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("plugin %q for source %q is not loaded: %w", source.PluginID, source.Name, err)
	}
	if !entry.Meta.SupportsQuery {
		return nil, fmt.Errorf("%w: plugin %q", ErrQueryUnsupported, source.PluginID)
	}

	config := make(map[string]any, len(source.Config))
	for k, v := range source.Config {
		config[k] = v
	}
	if s.encryptor != nil {
		if err := plugin.DecryptConfigForPlugin(source.PluginID, config, s.encryptor); err != nil {
			return nil, fmt.Errorf("decrypting source config: %w", err)
		}
	}
	if err := s.injectConnection(plugin.WithScheduleID(ctx, source.ID), source.PluginID, config); err != nil {
		return nil, err
	}
	runner := localRunner{runner: s.runner, pluginID: source.PluginID, config: config}
	if s.opts.PipelineIdentity != nil {
		runner.identity = func(ctx context.Context, actor string) (context.Context, error) {
			return s.opts.PipelineIdentity(ctx, source, config, actor)
		}
	}
	return runner, nil
}

// loadedPlugin returns a source's plugin, waiting up to pluginLoadWait for startup loading to finish when the plugin is not registered yet. Plugins load in the background so a new replica serves the catalog straight away; only queries need their plugin, so they wait here instead.
func (s *service) loadedPlugin(ctx context.Context, pluginID string) (*plugin.RegistryEntry, error) {
	entry, err := plugin.GetRegistry().Get(pluginID)
	if err == nil || s.loadState == nil || s.loadState.Ready() {
		return entry, err
	}
	wait := time.NewTimer(pluginLoadWait)
	defer wait.Stop()
	select {
	case <-s.loadState.Done():
		return plugin.GetRegistry().Get(pluginID)
	case <-wait.C:
		return nil, ErrPluginsLoading
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type localRunner struct {
	runner   QueryRunner
	pluginID string
	config   map[string]any
	// identity attaches the pipeline's identity for a config that signs in
	// with Marmot's, minted for each call with who it is for; nil when the
	// server has none to attach.
	identity func(ctx context.Context, actor string) (context.Context, error)
}

func (l localRunner) withIdentity(ctx context.Context, req pluginsdk.QueryRequest) (context.Context, error) {
	if l.identity == nil {
		return ctx, nil
	}
	return l.identity(ctx, req.Identity)
}

func (l localRunner) plan(ctx context.Context, _ string, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	ctx, err := l.withIdentity(ctx, req)
	if err != nil {
		return nil, err
	}
	return l.runner.PlanQuery(ctx, l.pluginID, l.config, req)
}

func (l localRunner) execute(ctx context.Context, _, _ string, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	ctx, err := l.withIdentity(ctx, req)
	if err != nil {
		return nil, err
	}
	return l.runner.ExecuteQuery(ctx, l.pluginID, l.config, req)
}

type servedRunner struct {
	runner ServedRunner
	source string
}

func (r servedRunner) plan(ctx context.Context, origin string, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	return r.runner.PlanQuery(ctx, r.source, origin, req)
}

func (r servedRunner) execute(ctx context.Context, queryID, origin string, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	return r.runner.ExecuteQuery(ctx, r.source, queryID, origin, req)
}

// planResources asks the plugin what the statement touches. A plugin that
// cannot plan (Unimplemented, or a nil plan for this statement) falls back to
// the whole-source resource, so the authorizer must allow the entire source. So does
// a plan the plugin marks incomplete, because the statement may read tables the
// plan does not list; the listed tables are kept for the query log.
func (s *service) planResources(ctx context.Context, source *Source, runner sourceRunner, origin string, req pluginsdk.QueryRequest) ([]string, error) {
	plan, err := runner.plan(ctx, origin, req)
	if err != nil {
		if status.Code(err) == codes.Unimplemented {
			return []string{SourceMRN(source.Name)}, nil
		}
		return nil, err
	}
	if plan == nil || len(plan.ReferencedMRNs) == 0 {
		return []string{SourceMRN(source.Name)}, nil
	}
	if plan.Incomplete {
		return append(slices.Clone(plan.ReferencedMRNs), SourceMRN(source.Name)), nil
	}
	return plan.ReferencedMRNs, nil
}

// execute runs the statement and reads its rows, and for a served source the serving plugin's receipt, which is returned whether the query succeeded or not. The receipt is nil for a source Marmot runs itself.
func (s *service) execute(ctx context.Context, runner sourceRunner, queryID, origin string, req pluginsdk.QueryRequest, maxRows int64, progress *atomic.Int64) (*QueryResult, *RunnerReceipt, error) {
	stream, err := runner.execute(ctx, queryID, origin, req)
	if err != nil {
		return nil, missingReceipt(runner, queryID, err), err
	}
	defer func() { _ = stream.Close() }()

	result, err := readRows(stream, maxRows, progress)
	return result, streamReceipt(stream, queryID), err
}

// missingReceipt records that a served source's query never reached its serving plugin, so no receipt can exist.
func missingReceipt(runner sourceRunner, queryID string, err error) *RunnerReceipt {
	if _, served := runner.(servedRunner); !served {
		return nil
	}
	log.Warn().Err(err).Str("query_id", queryID).Msg("Served query never reached its serving plugin, so it has no receipt")
	return &RunnerReceipt{Status: ReceiptMissing, Problem: "the query never reached the serving plugin"}
}

// streamReceipt reads the receipt off a served source's stream. A missing or invalid receipt does not fail the query, since serving plugins that predate receipts send none, but it is logged and recorded as such.
func streamReceipt(stream pluginsdk.QueryStream, queryID string) *RunnerReceipt {
	rs, ok := stream.(ReceiptStream)
	if !ok {
		return nil
	}
	receipt := rs.Receipt()
	switch {
	case receipt == nil:
		log.Warn().Str("query_id", queryID).Msg("Serving plugin sent no receipt")
		return &RunnerReceipt{Status: ReceiptMissing, Problem: "the serving plugin sent no receipt"}
	case receipt.Status != ReceiptVerified:
		log.Warn().Str("query_id", queryID).Str("problem", receipt.Problem).Msg("Serving plugin's receipt did not verify")
	}
	return receipt
}

// readRows reads a result up to maxRows. A truncated served result is read on to its end, because the serving plugin's receipt follows the last rows; the serving plugin stops at the signed limit, one row past maxRows, so that is at most the rest of one chunk.
func readRows(stream pluginsdk.QueryStream, maxRows int64, progress *atomic.Int64) (*QueryResult, error) {
	result := &QueryResult{Columns: []QueryColumn{}, Rows: [][]any{}}
	for {
		chunk, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return result, nil
			}
			return nil, err
		}
		if len(chunk.Columns) > 0 && len(result.Columns) == 0 {
			result.Columns = make([]QueryColumn, len(chunk.Columns))
			for i, c := range chunk.Columns {
				result.Columns[i] = QueryColumn{Name: c.Name, Type: c.Type}
			}
		}
		for _, row := range chunk.Rows {
			if result.RowCount >= maxRows {
				result.Truncated = true
				drainForReceipt(stream)
				return result, nil
			}
			result.Rows = append(result.Rows, row)
			result.RowCount++
		}
		if progress != nil {
			progress.Store(result.RowCount)
		}
	}
}

// drainForReceipt reads a served stream to its end so its receipt arrives; the rows are discarded and an error only means the receipt is missing.
func drainForReceipt(stream pluginsdk.QueryStream) {
	if _, ok := stream.(ReceiptStream); !ok {
		return
	}
	for {
		if _, err := stream.Recv(); err != nil {
			return
		}
	}
}

// saysMore is whether people wrote something on a partition that its table does not say: a description, a tag or an owner.
func saysMore(part, table AssetContext, a *asset.Asset) bool {
	missing := func(words, in []string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return !slices.Contains(in, w) })
	}
	return a.UserDescription != nil && strings.TrimSpace(*a.UserDescription) != "" || missing(part.Tags, table.Tags) || missing(part.Owners, table.Owners)
}

// assetContext snapshots the catalog's view of every referenced asset, so
// agents receive meaning together with rows and the query log keeps what the
// catalog said at the time.
func (s *service) assetContext(ctx context.Context, mrns []string, columns []QueryColumn) []AssetContext {
	var catalogued []string
	for _, m := range mrns {
		if !isSourceMRN(m) {
			catalogued = append(catalogued, m)
		}
	}
	if len(catalogued) == 0 || s.assets == nil {
		return nil
	}

	partitioned, err := s.repo.TablesOfPartitions(ctx, catalogued)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to load which tables a data query read partitions of")
	}
	wanted := slices.Clone(catalogued)
	for _, t := range partitioned {
		wanted = append(wanted, t.MRN)
	}
	assets, err := s.assets.GetByMRNs(ctx, wanted)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to load asset context for data query")
		return nil
	}

	var ids []string
	for _, a := range assets {
		if a != nil && a.ID != "" {
			ids = append(ids, a.ID)
		}
	}
	facts, err := s.repo.TableFacts(ctx, ids)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to load table facts for data query")
	}

	contextOf := func(m string) (AssetContext, bool) {
		a, ok := assets[m]
		if !ok || a == nil {
			return AssetContext{}, false
		}
		ac := AssetContext{
			MRN:       m,
			AssetID:   a.ID,
			Type:      a.Type,
			Providers: a.Providers,
			Tags:      a.Tags,
			RowCount:  rowCountOf(a.Metadata),
			Certified: slices.ContainsFunc(a.Tags, func(t string) bool { return strings.EqualFold(t, "certified") }),
		}
		f := facts[a.ID]
		ac.Owners = f.Owners
		ac.ColumnsRead, ac.PersonalData = columnFacts(catalogColumns(a.Schema), f.PersonalData, columns)
		if !a.LastSyncAt.IsZero() {
			lastSync := a.LastSyncAt
			ac.LastSyncAt = &lastSync
		}
		if a.Name != nil {
			ac.Name = *a.Name
		}
		if a.UserDescription != nil && *a.UserDescription != "" {
			ac.Description = *a.UserDescription
		} else if a.Description != nil {
			ac.Description = *a.Description
		}
		return ac, true
	}

	// A query of a partitioned table reads its partitions, so they are shown as the table. One read alone was asked for by its own name.
	tableOf := map[string]AssetContext{}
	for _, t := range partitioned {
		table, ok := contextOf(t.MRN)
		if !ok || len(t.Partitions) == 1 && t.Total > 1 {
			continue
		}
		table.Partitions = t.Partitions
		for _, p := range t.Partitions {
			if part, ok := contextOf(p); ok {
				table.PersonalData = mergePersonalData(table.PersonalData, part.PersonalData)
			}
		}
		for _, p := range t.Partitions {
			tableOf[p] = table
		}
	}

	var contexts []AssetContext
	shown := map[string]bool{}
	for _, m := range catalogued {
		if table, ok := tableOf[m]; ok {
			if !shown[table.MRN] {
				shown[table.MRN] = true
				contexts = append(contexts, table)
			}
			if part, ok := contextOf(m); !ok || !saysMore(part, table, assets[m]) {
				continue
			}
		}
		if ac, ok := contextOf(m); ok && !shown[m] {
			shown[m] = true
			contexts = append(contexts, ac)
		}
	}
	return contexts
}

func (s *service) complete(ctx context.Context, id string, outcome QueryOutcome) {
	// Record the outcome even when the caller has gone away mid-query.
	ctx = context.WithoutCancel(ctx)
	if err := s.repo.CompleteQuery(ctx, id, outcome); err != nil {
		log.Error().Err(err).Str("query_id", id).Msg("Failed to record data query outcome")
	}
}

// pluginMessage strips the gRPC envelope from an error a plugin returned, so
// callers see the engine's own message.
func pluginMessage(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "the query timed out"
	}
	if st, ok := status.FromError(err); ok {
		if st.Code() == codes.DeadlineExceeded {
			return "the query timed out"
		}
		return st.Message()
	}
	return err.Error()
}

// decisionDetail keeps what a refusal said, and the caller's roles when it was made, so the audit can show it later as the caller saw it.
func decisionDetail(d Decision, principal auth.Principal) map[string]any {
	detail := map[string]any{}
	if d.Reason != "" {
		detail["reason"] = d.Reason
	}
	for key, value := range map[string]string{"rule": d.Rule, "permission": d.Permission, "policy": d.Policy, "needed": d.Needed} {
		if value != "" {
			detail[key] = value
		}
	}
	if len(d.Resources) > 0 {
		detail["resources"] = d.Resources
	}
	if !d.Allowed && principal != nil {
		roles := principal.Roles()
		if roles == nil {
			roles = []string{}
		}
		detail["roles"] = roles
	}
	if len(detail) == 0 {
		return nil
	}
	return detail
}
