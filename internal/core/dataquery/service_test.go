package dataquery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

const testPluginID = "query-test-querier"

type nopSource struct{}

func (nopSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) { return c, nil }
func (nopSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return &plugin.DiscoveryResult{}, nil
}

func init() {
	_ = plugin.GetRegistry().Register(pluginsdk.Meta{ID: testPluginID, Name: "Query test", SupportsQuery: true}, nopSource{})
	_ = plugin.GetRegistry().Register(pluginsdk.Meta{ID: "query-test-noquery", Name: "No query"}, nopSource{})
}

type fakeSources struct {
	sources    map[string]*Source
	lastSearch string
	lastLimit  int
}

func (f *fakeSources) ListQueryableSources(_ context.Context, search string, limit, offset int) ([]*Source, int, error) {
	f.lastSearch, f.lastLimit = search, limit
	out := []*Source{}
	for _, s := range f.sources {
		out = append(out, s)
	}
	return out, len(out), nil
}

func (f *fakeSources) GetQueryableSource(_ context.Context, name string) (*Source, error) {
	s, ok := f.sources[name]
	if !ok {
		return nil, ErrSourceNotFound
	}
	return s, nil
}

type fakeRunner struct {
	mu       sync.Mutex
	plan     *pluginsdk.QueryPlan
	planErr  error
	chunks   []pluginsdk.QueryResultChunk
	execErr  error
	lastReq  pluginsdk.QueryRequest
	lastCfg  map[string]any
	executed bool
	// plans, when set, plans a statement in the database the config names, and planned counts them.
	plans   func(database, statement string) (*pluginsdk.QueryPlan, error)
	planned []string
	// ranWith is the config of the last statement that was executed.
	ranWith   map[string]any
	streamsOK bool
	// block, when set, makes execution wait until its context ends, standing in for a slow source.
	block chan struct{}
}

func (r *fakeRunner) PlanQuery(_ context.Context, _ string, config map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastReq, r.lastCfg = req, config
	if r.plans != nil {
		database := configString(config, "query_database")
		r.planned = append(r.planned, database)
		return r.plans(database, req.Statement)
	}
	return r.plan, r.planErr
}

func (r *fakeRunner) ExecuteQuery(ctx context.Context, _ string, config map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.executed, r.ranWith, r.lastReq = true, config, req
	if r.execErr != nil {
		return nil, r.execErr
	}
	if r.block != nil {
		return &blockingStream{ctx: ctx}, nil
	}
	return &fakeStream{runner: r, chunks: r.chunks}, nil
}

func (r *fakeRunner) Status() []plugin.InstanceStatus { return nil }

type blockingStream struct{ ctx context.Context }

func (s *blockingStream) Recv() (*pluginsdk.QueryResultChunk, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}
func (s *blockingStream) Close() error { return nil }

type fakeStream struct {
	runner *fakeRunner
	chunks []pluginsdk.QueryResultChunk
	i      int
}

func (s *fakeStream) Recv() (*pluginsdk.QueryResultChunk, error) {
	if s.i >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.i]
	s.i++
	return &c, nil
}

func (s *fakeStream) Close() error {
	s.runner.mu.Lock()
	defer s.runner.mu.Unlock()
	s.runner.streamsOK = true
	return nil
}

type memRepo struct {
	mu      sync.Mutex
	queries map[string]*Query
	seq     int

	lastStats  StatsFilter
	withTables []string
	databases  []string
	placed     []PlacedTable
	facts      map[string]TableFacts
	// partitioned answers which tables the partitions read are in
	partitioned []lineage.PartitionedTable
	requests    []*AccessRequest
	// tables are what a source lists, with their metadata.
	tables    []SourceTable
	tableMeta map[string]map[string]any
}

func newMemRepo() *memRepo {
	return &memRepo{queries: map[string]*Query{}}
}

func (m *memRepo) CreateCheck(_ context.Context, q *Query, most int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	read := q.MayRead
	for _, other := range m.queries {
		if other.SourceID != nil && *other.SourceID == *q.SourceID {
			read += other.MayRead
		}
	}
	if read > most {
		return false, nil
	}
	m.add(q)
	return true, nil
}

func (m *memRepo) CreateQuery(_ context.Context, q *Query) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.add(q)
	return nil
}

func (m *memRepo) add(q *Query) {
	m.seq++
	q.ID = "query-" + strconv.Itoa(m.seq)
	q.StartedAt = time.Now()
	cp := *q
	m.queries[q.ID] = &cp
}

func (m *memRepo) CompleteQuery(_ context.Context, id string, o QueryOutcome) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.queries[id]
	q.Status, q.RowsReturned, q.Truncated, q.Error, q.Context, q.RunnerReceipt = o.Status, o.RowsReturned, o.Truncated, o.Error, o.Context, o.Receipt
	if o.Reason != "" {
		q.OutcomeReason = o.Reason
	}
	return nil
}
func (m *memRepo) GetQuery(_ context.Context, id string) (*Query, error) {
	q, ok := m.queries[id]
	if !ok {
		return nil, ErrQueryNotFound
	}
	return q, nil
}
func (m *memRepo) ListQueries(context.Context, QueryFilter) ([]*Query, int, error) {
	return nil, 0, nil
}
func (m *memRepo) Stats(_ context.Context, f StatsFilter) (*Stats, error) {
	m.lastStats = f
	return &Stats{From: f.From, To: f.To, Interval: f.Interval}, nil
}
func (m *memRepo) ListSourceTables(context.Context, SourceTablesFilter) ([]SourceTable, map[string]map[string]any, error) {
	return slices.Clone(m.tables), m.tableMeta, nil
}
func (m *memRepo) PartitionsOf(context.Context, []string) (map[string][]Partition, error) {
	return nil, nil
}
func (m *memRepo) SourceDatabases(context.Context, string, string) ([]string, error) {
	return m.databases, nil
}
func (m *memRepo) HasTablesIn(_ context.Context, _, database string) (bool, error) {
	return slices.ContainsFunc(m.placed, func(t PlacedTable) bool { return t.Database == database }), nil
}
func (m *memRepo) TablesNamed(_ context.Context, _ string, names []string) ([]PlacedTable, error) {
	var out []PlacedTable
	for _, t := range m.placed {
		if slices.Contains(names, t.Name) {
			out = append(out, t)
		}
	}
	return out, nil
}
func (m *memRepo) SourceActivity(context.Context, []*Source) error                  { return nil }
func (m *memRepo) EachQuery(context.Context, QueryFilter, func(*Query) error) error { return nil }
func (m *memRepo) TableFacts(_ context.Context, ids []string) (map[string]TableFacts, error) {
	return m.facts, nil
}
func (m *memRepo) TablesOfPartitions(context.Context, []string) ([]lineage.PartitionedTable, error) {
	return m.partitioned, nil
}
func (m *memRepo) CreateAccessRequest(_ context.Context, req *AccessRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	req.ID = "request-" + strconv.Itoa(len(m.requests)+1)
	req.CreatedAt = time.Now()
	cp := *req
	m.requests = append(m.requests, &cp)
	return nil
}
func (m *memRepo) RecentAccessRequest(_ context.Context, principalType, principalID, sourceName, needed string, since time.Time) (*AccessRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.requests) - 1; i >= 0; i-- {
		r := m.requests[i]
		if r.PrincipalType == principalType && r.PrincipalID == principalID && r.SourceName == sourceName && r.Needed == needed && !r.CreatedAt.Before(since) {
			cp := *r
			return &cp, nil
		}
	}
	return nil, nil
}
func (m *memRepo) QueryableSourcesForAsset(context.Context, string) ([]string, error) {
	return nil, nil
}

func (m *memRepo) SourcesWithTables(_ context.Context, ids []string, _ func(string, int) (string, []any)) ([]string, error) {
	return m.withTables, nil
}

func (m *memRepo) only(t *testing.T) *Query {
	t.Helper()
	require.Len(t, m.queries, 1)
	for _, q := range m.queries {
		return q
	}
	return nil
}

// last is the query that was logged last, and all are forgotten.
func (m *memRepo) last(t *testing.T) *Query {
	t.Helper()
	q := m.only(t)
	clear(m.queries)
	return q
}

// fakeAssets embeds the interface so only GetByMRNs needs implementing.
type fakeAssets struct {
	asset.Service
	byMRN map[string]*asset.Asset
}

func (f *fakeAssets) GetByMRNs(_ context.Context, mrns []string) (map[string]*asset.Asset, error) {
	out := map[string]*asset.Asset{}
	for _, m := range mrns {
		if a, ok := f.byMRN[m]; ok {
			out[m] = a
		}
	}
	return out, nil
}

type countTrigger struct {
	mu    sync.Mutex
	calls []string
}

func (c *countTrigger) TriggerIngest(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, id)
	return nil
}

func (c *countTrigger) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

const ordersMRN = "mrn://table/postgresql/shop/orders"

func strp(s string) *string { return &s }

type fixture struct {
	svc     Service
	repo    *memRepo
	runner  *fakeRunner
	trigger *countTrigger
	sources *fakeSources
	assets  *fakeAssets
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	repo := newMemRepo()
	runner := &fakeRunner{
		plan: &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}},
		chunks: []pluginsdk.QueryResultChunk{
			{Columns: []pluginsdk.QueryColumn{{Name: "id", Type: "integer"}}, Rows: [][]any{{1}, {2}}},
			{Rows: [][]any{{3}}},
		},
	}
	sources := &fakeSources{sources: map[string]*Source{
		"warehouse": {ID: "src-1", Name: "warehouse", PluginID: testPluginID, IngestOnQuery: true, Config: map[string]any{"host": "db"}},
		"noquery":   {ID: "src-2", Name: "noquery", PluginID: "query-test-noquery"},
	}}
	assets := &fakeAssets{byMRN: map[string]*asset.Asset{
		ordersMRN: {ID: "asset-1", Name: strp("orders"), Type: "Table", Providers: []string{"PostgreSQL"},
			Description: strp("from the plugin"), UserDescription: strp("One row per order"), Tags: []string{"pii"}},
	}}
	trigger := &countTrigger{}
	svc := NewService(repo, sources, assets, runner, trigger, nil, Options{
		QueryTimeout:         time.Minute,
		MaxRowsDefault:       100,
		MaxRowsCap:           1000,
		IngestSourceInterval: time.Hour,
		IngestGlobalInterval: 0,
	})
	return &fixture{svc: svc, repo: repo, runner: runner, trigger: trigger, sources: sources, assets: assets}
}

func TestQueryDeniedWithoutQueryPermission(t *testing.T) {
	f := newFixture(t)

	_, err := f.svc.Query(context.Background(), fakePrincipal{}, QueryInput{Source: "warehouse", Statement: "SELECT * FROM orders", Agent: "claude-code"}, ClientMCP)
	require.ErrorIs(t, err, ErrDenied)
	assert.False(t, f.runner.executed, "a denied query must never execute")

	var denied *DeniedError
	require.ErrorAs(t, err, &denied)
	assert.Equal(t, ReasonPermission, denied.Refusal.Rule)
	assert.Equal(t, "assets:query", denied.Refusal.Permission)
	assert.Equal(t, "assets:query on warehouse", denied.Refusal.Needed)
	assert.Equal(t, []string{}, denied.Refusal.Roles)
	assert.NotEmpty(t, denied.Refusal.QueryID)
	assert.Contains(t, err.Error(), "query denied by policy: querying data needs the assets:query permission", "the message callers have always read is kept")

	q := f.repo.only(t)
	assert.Equal(t, DecisionDenied, q.Decision)
	assert.Equal(t, StatusDenied, q.Status)
	assert.Equal(t, ReasonPermission, q.OutcomeReason)
	assert.Equal(t, ClientMCP, q.Client)
	assert.Empty(t, q.ReferencedMRNs, "a caller who may not query is refused before the statement is planned")
	assert.Contains(t, q.DecisionDetail["reason"], "assets:query")
	assert.Equal(t, "assets:query on warehouse", q.DecisionDetail["needed"])
	require.NotNil(t, q.ServiceAccount)
	assert.Equal(t, "test-agent", *q.ServiceAccount)
	require.NotNil(t, q.Agent)
	assert.Equal(t, "claude-code", *q.Agent)
}

func TestQueryDeniedBeforeSourceLookup(t *testing.T) {
	f := newFixture(t)

	_, err := f.svc.Query(context.Background(), fakePrincipal{}, QueryInput{Source: "no-such-source", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrDenied, "an unknown source reads as a refusal, so its existence is not confirmed")
	assert.Nil(t, f.repo.only(t).SourceID)
}

func TestQueryContextCarriesTableFacts(t *testing.T) {
	f := newFixture(t)
	a := f.assets.byMRN[ordersMRN]
	a.Tags = []string{"certified"}
	a.Metadata = map[string]any{"row_count": float64(1284019)}
	a.Schema = map[string]string{"columns": `[{"column_name":"id"},{"column_name":"email","tags":["PII.Sensitive"]},{"column_name":"total"}]`}
	f.repo.facts = map[string]TableFacts{"asset-1": {Owners: []string{"Analytics Engineering"}, PersonalData: []string{"phone"}}}

	res, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT id FROM orders"}, ClientAPI)
	require.NoError(t, err)
	require.Len(t, res.Context, 1)
	c := res.Context[0]
	assert.Equal(t, []string{"Analytics Engineering"}, c.Owners)
	require.NotNil(t, c.RowCount)
	assert.Equal(t, int64(1284019), *c.RowCount)
	require.NotNil(t, c.ColumnsRead)
	assert.Equal(t, 1, *c.ColumnsRead, "only id came back")
	assert.True(t, c.Certified)
	assert.Equal(t, []PersonalDataColumn{{Name: "email"}, {Name: "phone"}}, c.PersonalData)
	assert.Equal(t, ReasonRole, f.repo.only(t).OutcomeReason)
}

func TestQueryContextGivesPartitionsAsTheirTable(t *testing.T) {
	const payment, january, february, march = "mrn://asset/table/postgresql/shop.payment", "mrn://asset/table/postgresql/shop.p1", "mrn://asset/table/postgresql/shop.p2", "mrn://asset/table/postgresql/shop.p3"
	f := newFixture(t)
	table := func(id, name string) *asset.Asset { return &asset.Asset{ID: id, Name: &name, Type: "Table"} }
	for m, a := range map[string]*asset.Asset{payment: table("t", "payment"), january: table("1", "p1"), february: table("2", "p2"), march: table("3", "p3")} {
		f.assets.byMRN[m] = a
	}
	f.assets.byMRN[january].Schema = map[string]string{"columns": `[{"column_name":"email","tags":["PII.Sensitive"]}]`}
	names := func(got []AssetContext) (out []string) {
		for _, c := range got {
			out = append(out, c.Name)
		}
		return out
	}
	svc := f.svc.(*service)

	f.repo.partitioned = []lineage.PartitionedTable{{MRN: payment, Partitions: []string{january, february, march}, Total: 3}}
	got := svc.assetContext(context.Background(), []string{january, february, march, ordersMRN}, []QueryColumn{{Name: "email"}})
	require.Equal(t, []string{"payment", "orders"}, names(got))
	assert.Equal(t, []string{january, february, march}, got[0].Partitions)
	assert.Equal(t, []PersonalDataColumn{{Name: "email", Read: true}}, got[0].PersonalData, "a mark on one partition holds for what was read")

	words := "March was loaded twice"
	f.assets.byMRN[march].UserDescription = &words
	got = svc.assetContext(context.Background(), []string{january, february, march}, nil)
	require.Equal(t, []string{"payment", "p3"}, names(got), "what people wrote on a partition is still said")
	assert.Equal(t, words, got[1].Description)

	f.repo.partitioned = []lineage.PartitionedTable{{MRN: payment, Partitions: []string{january}, Total: 3}}
	assert.Equal(t, []string{"p1"}, names(svc.assetContext(context.Background(), []string{january}, nil)), "one partition was asked for by its own name")
	f.repo.partitioned[0].Total = 1
	assert.Equal(t, []string{"payment"}, names(svc.assetContext(context.Background(), []string{january}, nil)), "the only partition is the whole table")
}

func TestQueryCancel(t *testing.T) {
	f := newFixture(t)
	f.runner.block = make(chan struct{})

	done := make(chan error, 1)
	go func() {
		_, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT pg_sleep(60)"}, ClientEditor)
		done <- err
	}()

	var id string
	require.Eventually(t, func() bool {
		f.repo.mu.Lock()
		defer f.repo.mu.Unlock()
		for qid, q := range f.repo.queries {
			if q.Status == StatusRunning {
				id = qid
				return true
			}
		}
		return false
	}, time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool { return f.svc.Cancel(context.Background(), id) == nil }, time.Second, 5*time.Millisecond)

	err := <-done
	require.ErrorIs(t, err, ErrCancelled)
	q := f.repo.only(t)
	assert.Equal(t, StatusCancelled, q.Status)
	assert.Equal(t, ReasonCancelled, q.OutcomeReason)
	assert.Equal(t, ClientEditor, q.Client)
	assert.ErrorIs(t, f.svc.Cancel(context.Background(), id), ErrNotRunning, "a finished query cannot be cancelled")
}

// otherPrincipal is a different service account from fakePrincipal.
type otherPrincipal struct{ fakePrincipal }

func (otherPrincipal) ID() string { return "00000000-0000-0000-0000-000000000043" }

type recordingNotifier struct {
	inputs []notification.CreateNotificationInput
}

func (r *recordingNotifier) CreateSync(_ context.Context, input notification.CreateNotificationInput) (int, error) {
	r.inputs = append(r.inputs, input)
	return len(input.Recipients), nil
}

func TestRequestAccessNotifiesGrantorsOnce(t *testing.T) {
	f := newFixture(t)
	notifier := &recordingNotifier{}
	f.svc.(*service).opts.Notifier = notifier
	f.svc.(*service).opts.Grantors = func(_ context.Context, principalType string) ([]notification.Recipient, error) {
		assert.Equal(t, "service_account", principalType)
		return []notification.Recipient{{Type: notification.RecipientTypeUser, ID: "admin-1"}}, nil
	}

	_, err := f.svc.Query(context.Background(), fakePrincipal{}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
	var denied *DeniedError
	require.ErrorAs(t, err, &denied)

	req, err := f.svc.RequestAccess(context.Background(), fakePrincipal{}, AccessRequestInput{QueryID: denied.Refusal.QueryID, Message: "for the churn report"})
	require.NoError(t, err)
	assert.Equal(t, "assets:query on warehouse", req.Needed)
	assert.Equal(t, 1, req.Notified)
	assert.False(t, req.Repeat)
	require.Len(t, notifier.inputs, 1)
	assert.Equal(t, notification.TypeAccessRequest, notifier.inputs[0].Type)
	assert.Equal(t, "/query-audit?id="+denied.Refusal.QueryID, notifier.inputs[0].Data["link"])

	again, err := f.svc.RequestAccess(context.Background(), fakePrincipal{}, AccessRequestInput{Source: "warehouse"})
	require.NoError(t, err)
	assert.True(t, again.Repeat, "the same access asked for again within a day is not sent twice")
	assert.Len(t, notifier.inputs, 1)

	_, err = f.svc.RequestAccess(context.Background(), otherPrincipal{}, AccessRequestInput{QueryID: denied.Refusal.QueryID})
	assert.ErrorIs(t, err, ErrQueryNotFound, "someone else's query cannot be the basis of a request")
}

func TestQueryAllowedReturnsRowsAndContext(t *testing.T) {
	f := newFixture(t)
	p := fakePrincipal{canQuery: true}

	res, err := f.svc.Query(context.Background(), p, QueryInput{Source: "warehouse", Statement: "SELECT id FROM orders"}, ClientAPI)
	require.NoError(t, err)

	assert.Equal(t, int64(3), res.RowCount)
	assert.False(t, res.Truncated)
	assert.Equal(t, []QueryColumn{{Name: "id", Type: "integer"}}, res.Columns)
	require.Len(t, res.Context, 1)
	assert.Equal(t, "One row per order", res.Context[0].Description, "the user description wins over the plugin's")
	assert.Equal(t, "asset-1", res.Context[0].AssetID)
	assert.True(t, f.runner.streamsOK, "the stream must be closed")

	assert.Equal(t, "service_account:test-agent", f.runner.lastReq.Identity, "the plugin learns who is asking")
	assert.Equal(t, int64(101), f.runner.lastReq.MaxRows, "one row past the limit detects truncation")

	q := f.repo.only(t)
	assert.Equal(t, res.QueryID, q.ID)
	assert.Equal(t, StatusCompleted, q.Status)
	assert.Equal(t, int64(3), *q.RowsReturned)
	require.Len(t, q.Context, 1, "the snapshot is stored with the query")

	require.Eventually(t, func() bool { return f.trigger.count() == 1 }, time.Second, 5*time.Millisecond)
}

func TestQueryTruncatesAtMaxRows(t *testing.T) {
	f := newFixture(t)

	res, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT id FROM orders", MaxRows: 2}, ClientAPI)
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.RowCount)
	assert.True(t, res.Truncated)
	assert.True(t, f.repo.only(t).Truncated)
}

func TestQueryExactlyAtLimitIsNotTruncated(t *testing.T) {
	f := newFixture(t)

	res, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT id FROM orders", MaxRows: 3}, ClientAPI)
	require.NoError(t, err)
	assert.Equal(t, int64(3), res.RowCount)
	assert.False(t, res.Truncated, "three rows with a limit of three is complete")
}

func TestQueryMaxRowsIsCapped(t *testing.T) {
	f := newFixture(t)

	_, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT 1", MaxRows: 1_000_000}, ClientAPI)
	require.NoError(t, err)
	assert.Equal(t, int64(1001), f.runner.lastReq.MaxRows)
}

func TestQueryPlanUnimplementedFallsBackToSource(t *testing.T) {
	f := newFixture(t)
	f.runner.plan = nil
	f.runner.planErr = status.Error(codes.Unimplemented, "no planner")

	res, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
	require.NoError(t, err)
	assert.Equal(t, []string{"mrn://source/warehouse"}, res.ReferencedMRNs)
	assert.Empty(t, res.Context)
}

func TestQueryExecutionFailureIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.runner.execErr = errors.New("relation does not exist")

	_, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrQueryFailed)
	require.EqualError(t, err, "query failed: relation does not exist")
	var failed *FailedError
	require.ErrorAs(t, err, &failed, "what the source said may quote what it read, so it comes with where that was")
	assert.Equal(t, []string{"mrn://table/postgresql/shop/orders"}, failed.ReferencedMRNs)

	q := f.repo.only(t)
	assert.Equal(t, StatusFailed, q.Status)
	require.NotNil(t, q.Error)
	assert.Contains(t, *q.Error, "relation does not exist")
	assert.Zero(t, f.trigger.count(), "failed queries do not refresh the catalog")
}

func TestQueryPlanErrorIsReadable(t *testing.T) {
	f := newFixture(t)
	f.runner.planErr = status.Error(codes.Unknown, `relation "nope" does not exist`)

	_, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT * FROM nope"}, ClientAPI)
	require.ErrorIs(t, err, ErrQueryFailed)
	assert.Equal(t, `query failed: relation "nope" does not exist`, err.Error())
}

// Nothing ran and nothing was decided about access, so a statement that cannot be planned is kept as refused, with the source's error.
func TestQueryThatCannotBePlannedIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.runner.planErr = status.Error(codes.Unknown, `relation "nope" does not exist`)
	caller := fakePrincipal{admin: true}

	_, err := f.svc.Query(context.Background(), caller, QueryInput{Source: "warehouse", Statement: "SELECT * FROM nope", Agent: "claude-code"}, ClientMCP)
	require.ErrorIs(t, err, ErrQueryFailed)
	assert.False(t, f.runner.executed)

	q := f.repo.only(t)
	assert.Equal(t, DecisionDenied, q.Decision)
	assert.Equal(t, StatusDenied, q.Status)
	assert.Equal(t, ReasonSourceError, q.OutcomeReason)
	assert.Equal(t, `relation "nope" does not exist`, q.DecisionDetail["reason"], "the audit shows this for a refused query")
	require.NotNil(t, q.Error)
	assert.Equal(t, `relation "nope" does not exist`, *q.Error)
	assert.Equal(t, "SELECT * FROM nope", q.Statement)
	assert.Equal(t, "warehouse", q.SourceName)
	assert.Empty(t, q.ReferencedMRNs)

	_, err = f.svc.RequestAccess(context.Background(), caller, AccessRequestInput{QueryID: q.ID})
	require.ErrorIs(t, err, ErrInvalidInput, "no access would make the statement run")
}

func TestQueryCancelledWhilePlanningIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.runner.planErr = status.Error(codes.Canceled, "context canceled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := f.svc.Query(ctx, fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrQueryFailed)
	assert.Equal(t, ReasonCancelled, f.repo.only(t).OutcomeReason)
}

func TestQueryRejectsUnknownAndUnsupportedSources(t *testing.T) {
	f := newFixture(t)

	_, err := f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "nope", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrSourceNotFound)

	_, err = f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "noquery", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrQueryUnsupported)

	_, err = f.svc.Query(context.Background(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse"}, ClientAPI)
	require.ErrorIs(t, err, ErrInvalidInput)

	assert.Empty(t, f.repo.queries, "requests rejected before planning are not recorded")
}

func TestAStatementHasALimit(t *testing.T) {
	f := newFixture(t)
	statement := "SELECT * FROM orders WHERE id IN (1" + strings.Repeat(" ", maxStatement)
	statement = statement[:maxStatement-1] + ")"

	_, err := f.svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: statement}, ClientMCP)
	require.NoError(t, err)
	require.True(t, f.runner.executed)

	f = newFixture(t)
	_, err = f.svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: statement + ";"}, ClientMCP)
	require.ErrorIs(t, err, ErrInvalidInput)
	assert.ErrorContains(t, err, "at most 256 KB")
	assert.False(t, f.runner.executed)
	assert.Empty(t, f.repo.queries)
}

func TestQueryUsesTheConfiguredAuthorizer(t *testing.T) {
	f := newFixture(t)
	called := false
	svc := NewService(f.repo, &fakeSources{sources: map[string]*Source{
		"warehouse": {ID: "src-1", Name: "warehouse", PluginID: testPluginID},
	}}, nil, f.runner, nil, nil, Options{
		QueryTimeout: time.Minute, MaxRowsDefault: 10, MaxRowsCap: 10,
		Authorizer: authorizerFunc(func(context.Context, auth.Principal, *Source, []string) (Decision, error) {
			called = true
			return Decision{Allowed: false, Reason: "the IAM says no"}, nil
		}),
	})

	_, err := svc.Query(context.Background(), fakePrincipal{}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrDenied)
	assert.True(t, called)
}

type authorizerFunc func(context.Context, auth.Principal, *Source, []string) (Decision, error)

func (f authorizerFunc) Admits(context.Context, auth.Principal) bool { return true }

func (f authorizerFunc) Authorize(ctx context.Context, p auth.Principal, s *Source, r []string) (Decision, error) {
	return f(ctx, p, s, r)
}

func (f authorizerFunc) Visible(context.Context, auth.Principal) (Visibility, error) {
	return Visibility{All: true}, nil
}

// visibilityAuthorizer hands every principal the same fixed visibility.
type visibilityAuthorizer struct{ v Visibility }

func (a visibilityAuthorizer) Admits(context.Context, auth.Principal) bool { return true }

func (a visibilityAuthorizer) Authorize(context.Context, auth.Principal, *Source, []string) (Decision, error) {
	return Decision{Allowed: true}, nil
}

func (a visibilityAuthorizer) Visible(context.Context, auth.Principal) (Visibility, error) {
	return a.v, nil
}

func restrictedFixture(t *testing.T, v Visibility) *fixture {
	t.Helper()
	f := newFixture(t)
	f.sources.sources["finance"] = &Source{ID: "src-3", Name: "finance", PluginID: testPluginID}
	f.svc = NewService(f.repo, f.sources, nil, f.runner, nil, nil, Options{QueryTimeout: time.Minute, Authorizer: visibilityAuthorizer{v}})
	return f
}

func TestListSourcesNarrowsToVisibleSources(t *testing.T) {
	assets := func(string, int) (string, []any) { return "TRUE", nil }
	f := restrictedFixture(t, Visibility{SourceIDs: []string{"src-1"}, Assets: assets})
	f.repo.withTables = []string{"src-3"}

	sources, total, err := f.svc.ListSources(context.Background(), SourceFilter{Principal: fakePrincipal{}})
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	var names []string
	for _, s := range sources {
		names = append(names, s.Name)
	}
	assert.ElementsMatch(t, []string{"warehouse", "finance"}, names, "a whole-source grant and a source with one visible table are listed; the rest are not")
}

func TestListSourcesWithNoVisibilityIsEmpty(t *testing.T) {
	f := restrictedFixture(t, Visibility{})

	sources, total, err := f.svc.ListSources(context.Background(), SourceFilter{Principal: fakePrincipal{}})
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Empty(t, sources)
}

func TestListSourceTablesHidesUnreachableSource(t *testing.T) {
	assets := func(string, int) (string, []any) { return "TRUE", nil }
	f := restrictedFixture(t, Visibility{Assets: assets})

	_, err := f.svc.ListSourceTables(context.Background(), fakePrincipal{}, "finance", "", 0)
	assert.ErrorIs(t, err, ErrSourceNotFound, "a source with no table the principal may query is reported as missing")

	f.repo.withTables = []string{"src-3"}
	_, err = f.svc.ListSourceTables(context.Background(), fakePrincipal{}, "finance", "", 0)
	assert.NoError(t, err)
}

func TestListSourcesDefaultsAndTrims(t *testing.T) {
	f := newFixture(t)

	_, total, err := f.svc.ListSources(context.Background(), SourceFilter{Search: "  ware  ", Limit: 5000})
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Equal(t, "ware", f.sources.lastSearch)
	assert.Equal(t, 50, f.sources.lastLimit, "an oversized page falls back to the default")
}

func TestMayReadDecidesAsAQueryDoes(t *testing.T) {
	var asked [][]string
	svc := NewService(newMemRepo(), &fakeSources{sources: map[string]*Source{
		"warehouse": {ID: "src-1", Name: "warehouse", PluginID: testPluginID},
	}}, nil, &fakeRunner{}, nil, nil, Options{Authorizer: authorizerFunc(func(_ context.Context, _ auth.Principal, _ *Source, resources []string) (Decision, error) {
		asked = append(asked, resources)
		return Decision{Allowed: len(resources) == 1 && resources[0] == ordersMRN}, nil
	})})
	may, err := svc.MayRead(t.Context(), fakePrincipal{}, "warehouse", []string{ordersMRN})
	require.NoError(t, err)
	assert.True(t, may)
	may, err = svc.MayRead(t.Context(), fakePrincipal{}, "warehouse", nil)
	require.NoError(t, err)
	assert.False(t, may)
	assert.Equal(t, [][]string{{ordersMRN}, {SourceMRN("warehouse")}}, asked, "without resources the whole source must be allowed")
	_, err = svc.MayRead(t.Context(), fakePrincipal{}, "gone", []string{ordersMRN})
	require.ErrorIs(t, err, ErrSourceNotFound)

	may, err = newFixture(t).svc.MayRead(t.Context(), fakePrincipal{}, "warehouse", []string{ordersMRN})
	require.NoError(t, err)
	assert.False(t, may, "open source asks for assets:query")
}

// What people wrote on one partition, a tag or an owner and not only a description, still reaches who reads a query of its table.
func TestTagAndOwnerOfAPartitionStayInTheQueryContext(t *testing.T) {
	const payment, january, march = "mrn://asset/table/postgresql/shop.payment", "mrn://asset/table/postgresql/shop.p1", "mrn://asset/table/postgresql/shop.p3"
	f := newFixture(t)
	table := func(id, name string) *asset.Asset { return &asset.Asset{ID: id, Name: &name, Type: "Table"} }
	f.assets.byMRN[payment], f.assets.byMRN[january], f.assets.byMRN[march] = table("t", "payment"), table("1", "p1"), table("3", "p3")
	f.assets.byMRN[march].Tags = []string{"do-not-use"}
	f.repo.facts = map[string]TableFacts{"3": {Owners: []string{"Ada"}}}
	f.repo.partitioned = []lineage.PartitionedTable{{MRN: payment, Partitions: []string{january, march}, Total: 2}}

	var tags, owners []string
	for _, c := range f.svc.(*service).assetContext(context.Background(), []string{january, march}, nil) {
		tags, owners = append(tags, c.Tags...), append(owners, c.Owners...)
	}
	assert.Contains(t, tags, "do-not-use")
	assert.Contains(t, owners, "Ada")
}

type brokenStream struct{ pluginsdk.QueryStream }

func (brokenStream) Recv() (*pluginsdk.QueryResultChunk, error) { panic("SELECT card") }
func (brokenStream) Close() error                               { return nil }

type brokenRunner struct{ *fakeRunner }

func (brokenRunner) ExecuteQuery(context.Context, string, map[string]any, pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	return brokenStream{}, nil
}

type brokenAssets struct{ *fakeAssets }

func (brokenAssets) GetByMRNs(context.Context, []string) (map[string]*asset.Asset, error) {
	panic("SELECT card")
}

func TestAQueryThatPanicsIsLoggedAsFailed(t *testing.T) {
	for name, change := range map[string]func(*fixture) (asset.Service, QueryRunner){
		"reading its rows":      func(f *fixture) (asset.Service, QueryRunner) { return f.assets, brokenRunner{f.runner} },
		"looking up its tables": func(f *fixture) (asset.Service, QueryRunner) { return brokenAssets{f.assets}, f.runner },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			assets, runner := change(f)
			f.svc = NewService(f.repo, f.sources, assets, runner, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
			_, err := f.svc.Query(context.Background(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: "SELECT card FROM orders"}, ClientMCP)
			require.ErrorIs(t, err, fault.Err)
			assert.NotErrorIs(t, err, ErrQueryFailed, "nothing is wrong with the statement")
			q := f.repo.only(t)
			assert.Equal(t, StatusFailed, q.Status, "and not running for ever")
			require.NotNil(t, q.Error)
			assert.Contains(t, *q.Error, "inside Marmot")
			assert.NotEqual(t, ReasonSourceError, q.OutcomeReason, "nor with the source")
		})
	}
}

func TestAFinishedQueryKeepsItsAnswerWhenWhatFollowsPanics(t *testing.T) {
	f := newFixture(t)
	f.svc.(*service).ingest = nil
	res, err := f.svc.Query(context.Background(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: "SELECT id FROM orders"}, ClientMCP)
	require.NoError(t, err)
	assert.EqualValues(t, 3, res.RowCount)
	assert.Equal(t, StatusCompleted, f.repo.only(t).Status, "and is not logged twice")
}

// cannotPlan breaks on the plan of a statement and quotes it, as a parser may.
type cannotPlan struct{ *fakeRunner }

func (cannotPlan) PlanQuery(_ context.Context, _ string, _ map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	panic("cannot read " + req.Statement)
}

func TestAQueryWhosePlanPanicsIsInTheQueryLog(t *testing.T) {
	f := newFixture(t)
	f.svc = NewService(f.repo, f.sources, f.assets, cannotPlan{f.runner}, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	_, err := f.svc.Query(context.Background(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: "SELECT card FROM orders WHERE name = 'Ada'"}, ClientAPI)
	require.ErrorIs(t, err, fault.Err)
	assert.NotContains(t, err.Error(), "Ada")
	q := f.repo.only(t)
	assert.Equal(t, StatusFailed, q.Status)
	assert.NotEqual(t, DecisionAllowed, q.Decision, "nobody was let through")
	require.NotNil(t, q.Error)
	assert.Equal(t, fault.Err.Error(), *q.Error)
}

// tellingSources is a provider that knows why a source answers nothing.
type tellingSources struct {
	*fakeSources
	why error
}

func (s tellingSources) WhyNoQueries(_ context.Context, _ auth.Principal, _ string, err error) error {
	if refused := (*SignInError)(nil); errors.As(err, &refused) {
		return fmt.Errorf("%w. Check it", refused.Err)
	}
	return s.why
}

func TestARefusedSignInSaysWhatToDo(t *testing.T) {
	f := newFixture(t)
	svc := NewService(f.repo, tellingSources{f.sources, nil}, f.assets, f.runner, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	ask := func() error {
		_, err := svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
		require.ErrorIs(t, err, ErrQueryFailed)
		return err
	}
	const words = "connecting to MySQL: Error 1045 (28000): Access denied for user 'reader'@'10.0.0.1'"
	f.runner.planErr = errors.New(words)
	require.EqualError(t, ask(), "query failed: "+words+". Check it")
	f.runner.planErr, f.runner.execErr = nil, errors.New(words)
	err := ask()
	require.EqualError(t, err, "query failed: "+words+". Check it")
	require.ErrorAs(t, err, new(*FailedError), "what was read is still known")
	f.runner.execErr = errors.New("permission denied for table orders")
	require.EqualError(t, ask(), "query failed: permission denied for table orders")
}

func TestADataValueThatReadsAsARefusalBlamesNoSignIn(t *testing.T) {
	f := newFixture(t)
	svc := NewService(f.repo, tellingSources{f.sources, nil}, f.assets, f.runner, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	for _, value := range []string{"401 Main Street", "login failed"} {
		words := `iterating rows: ERROR: invalid input syntax for type integer: "` + value + `" (SQLSTATE 22P02)`
		for _, who := range []fakePrincipal{{admin: true}, {canQuery: true}} {
			for _, broken := range []func(error){func(err error) { f.runner.planErr, f.runner.execErr = err, nil }, func(err error) { f.runner.planErr, f.runner.execErr = nil, err }} {
				broken(errors.New(words))
				_, err := svc.Query(t.Context(), who, QueryInput{Source: "warehouse", Statement: "SELECT note::int FROM orders"}, ClientAPI)
				require.EqualError(t, err, "query failed: "+words)
			}
		}
	}
}

func TestAFailureTellsAPlainUserNoAccountOfThePipeline(t *testing.T) {
	f := newFixture(t)
	svc := NewService(f.repo, f.sources, f.assets, f.runner, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	for words, want := range map[string]string{
		"connecting to PostgreSQL: failed to connect to `user=reader database=shop`: 10.0.0.1:5432: connection refused": "Marmot could not connect to the source",
		"connecting to MySQL: Error 1045 (28000): Access denied for user 'reader'@'10.0.0.1'":                           "the source did not accept the pipeline's sign-in",
		"something odd: login failed for user 'reader' at 10.0.0.1":                                                     "something odd: login failed for user … at …",
	} {
		for _, broken := range []func(error){func(err error) { f.runner.planErr, f.runner.execErr = err, nil }, func(err error) { f.runner.planErr, f.runner.execErr = nil, err }} {
			broken(errors.New(words))
			_, err := svc.Query(t.Context(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: "SELECT 1"}, ClientAPI)
			require.EqualError(t, err, "query failed: "+want)
			logged := f.repo.last(t)
			assert.Equal(t, words, *logged.Error, "the log keeps it for who may read it")
		}
	}
}

func TestAQueryThatCannotRunSaysWhatTheProviderKnows(t *testing.T) {
	f := newFixture(t)
	why := fmt.Errorf("%w: switched off", ErrSourceNotFound)
	svc := NewService(f.repo, tellingSources{f.sources, why}, f.assets, f.runner, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	for _, source := range []string{"gone", "noquery"} {
		_, err := svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: source, Statement: "SELECT 1"}, ClientAPI)
		require.Equal(t, why, err, source)
	}
	svc = NewService(f.repo, tellingSources{f.sources, nil}, f.assets, f.runner, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	_, err := svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: "gone", Statement: "SELECT 1"}, ClientAPI)
	require.ErrorIs(t, err, ErrSourceNotFound)
}
