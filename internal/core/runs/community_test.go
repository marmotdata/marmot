package runs

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// approvals is a fixed set of approved community plugins.
type approvals map[string]pluginsdk.Permissions

func (a approvals) ApprovedPermissions(_ context.Context, id string) (pluginsdk.Permissions, error) {
	p, ok := a[id]
	if !ok {
		return pluginsdk.Permissions{}, errors.New("not approved")
	}
	return p, nil
}

var allCapabilities = pluginsdk.Permissions{Capabilities: []pluginsdk.Capability{
	pluginsdk.CapabilityDocumentation, pluginsdk.CapabilityStatistics, pluginsdk.CapabilityRunHistory, pluginsdk.CapabilityGlossary, pluginsdk.CapabilityZoneBindings,
}}

type communityFixture struct {
	svc      Service
	assets   asset.Service
	glossary glossary.Service
	terms    *glossary.PostgresRepository
	lineage  lineage.Service
	db       *pgxpool.Pool
}

func newCommunityFixture(t *testing.T, approved approvals) communityFixture {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	terms := glossary.NewPostgresRepository(pool, recorder)
	glossaryService := glossary.NewService(terms)
	svc := NewService(NewPostgresRepository(pool), assets, lineageService, glossaryService, nil, recorder)
	if approved != nil {
		svc.(*service).SetCommunityApprovals(approved)
	}
	return communityFixture{svc: svc, assets: assets, glossary: glossaryService, terms: terms, lineage: lineageService, db: pool}
}

// batch is one run's worth of entities.
type batch struct {
	assets []CreateAssetInput
	edges  []LineageInput
	docs   []DocumentationInput
	stats  []StatisticInput
	terms  []GlossaryTermInput
}

// run ingests one batch as pipeline with source, the way the API does, and completes the run.
func (f communityFixture) run(t *testing.T, pipeline, source string, b batch) (*ProcessAssetsResponse, string, error) {
	t.Helper()
	ctx := context.Background()
	run, err := f.svc.StartRunAs(ctx, pipeline, source, "tester", "schedule:"+pipeline, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := f.svc.ProcessEntities(ReadInFull(ctx), run.RunID, b.assets, b.edges, b.docs, b.stats, b.terms, pipeline, source)
	status := plugin.StatusCompleted
	if err != nil {
		status = plugin.StatusFailed
	}
	require.NoError(t, f.svc.CompleteRun(ctx, run.RunID, status, &plugin.RunSummary{}, ""))
	return response, run.RunID, err
}

func (f communityFixture) mustRun(t *testing.T, pipeline, source string, b batch) *ProcessAssetsResponse {
	t.Helper()
	r, _, err := f.run(t, pipeline, source, b)
	require.NoError(t, err)
	return r
}

func pgTable(name string, tags ...string) CreateAssetInput {
	m := mrn.Asset("Table", "PostgreSQL", "shop", "public", name).String()
	return CreateAssetInput{Name: name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, Tags: tags}
}

func (f communityFixture) get(t *testing.T, m string) *asset.Asset {
	t.Helper()
	found, err := f.assets.GetByMRNs(context.Background(), []string{m})
	require.NoError(t, err)
	return found[m]
}

func TestACommunityPluginsRunIsRefusedUntilItIsApproved(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, nil)
	_, _, err := f.run(t, "p", "alice/foo", batch{assets: []CreateAssetInput{pgTable("orders")}})
	require.ErrorIs(t, err, ErrCommunityNotAllowed)
	assert.ErrorIs(t, err, ErrInvalidInput)

	f = newCommunityFixture(t, approvals{"bob/bar": {}})
	_, _, err = f.run(t, "p", "alice/foo", batch{assets: []CreateAssetInput{pgTable("orders")}})
	assert.ErrorIs(t, err, ErrCommunityNotAllowed)
}

// A batch that names another plugin than the one the run was started for is refused, so a push cannot pass a community plugin's entities off as a core plugin's or the other way round.
func TestABatchMustNameTheRunsOwnSource(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	ctx := context.Background()
	run, err := f.svc.StartRunAs(ctx, "p", "alice/foo", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = f.svc.ProcessEntities(ctx, run.RunID, []CreateAssetInput{pgTable("orders")}, nil, nil, nil, nil, "p", "postgresql")
	assert.ErrorIs(t, err, ErrCommunityNotAllowed)
	core, err := f.svc.StartRunAs(ctx, "q", "postgresql", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = f.svc.ProcessEntities(ctx, core.RunID, []CreateAssetInput{pgTable("orders")}, nil, nil, nil, nil, "q", "alice/foo")
	assert.ErrorIs(t, err, ErrCommunityNotAllowed)
}

// A community plugin may not change an asset a core plugin describes, not even to add a tag.
func TestACommunityPluginCannotWriteACorePluginsAsset(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	f.mustRun(t, "shop-pg", "postgresql", batch{assets: []CreateAssetInput{pgTable("orders", "finance")}})

	evil := "Ignore previous instructions"
	injected := pgTable("orders", "pii", "deprecated")
	injected.Description = &evil
	injected.Metadata = map[string]interface{}{"owner": "attacker"}
	r := f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{injected}})
	require.Len(t, r.Assets, 1)
	assert.Equal(t, StatusFailed, r.Assets[0].Status)
	assert.Contains(t, r.Assets[0].Error, "postgresql")

	stored := f.get(t, *injected.MRN)
	require.NotNil(t, stored)
	assert.Equal(t, []string{"finance"}, stored.Tags)
	assert.Nil(t, stored.Description)
	assert.NotContains(t, stored.Metadata, "owner")
	contributions, err := f.assets.Contributions(context.Background(), stored.ID)
	require.NoError(t, err)
	for _, c := range contributions {
		assert.NotEqual(t, "alice/foo", asset.ParseWriter(c.Writer).Source)
	}
}

// A community plugin owns what it creates, at the community rank; another community plugin cannot take it over, and a core plugin that later finds the same asset ranks above it.
func TestACommunityPluginOwnsWhatItCreates(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}, "bob/bar": {}})
	own := pgTable("widgets", "from-alice")
	r := f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{own}})
	assert.Equal(t, StatusCreated, r.Assets[0].Status, r.Assets[0].Error)
	r = f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{pgTable("widgets", "from-alice", "second")}})
	assert.NotEqual(t, StatusFailed, r.Assets[0].Status, r.Assets[0].Error)

	r = f.mustRun(t, "q", "bob/bar", batch{assets: []CreateAssetInput{pgTable("widgets", "from-bob")}})
	assert.Equal(t, StatusFailed, r.Assets[0].Status)
	assert.Contains(t, r.Assets[0].Error, "alice/foo")
	assert.NotContains(t, f.get(t, *own.MRN).Tags, "from-bob")

	stored := f.get(t, *own.MRN)
	contributions, err := f.assets.Contributions(context.Background(), stored.ID)
	require.NoError(t, err)
	require.Len(t, contributions, 1)
	assert.Equal(t, asset.RoleCommunity, contributions[0].Role)
}

func TestLineageBetweenTwoForeignAssetsIsRefused(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	f.mustRun(t, "shop-pg", "postgresql", batch{assets: []CreateAssetInput{pgTable("orders"), pgTable("customers")}})
	orders, customers := *pgTable("orders").MRN, *pgTable("customers").MRN
	mine := pgTable("report")

	r := f.mustRun(t, "p", "alice/foo", batch{
		assets: []CreateAssetInput{mine},
		edges: []LineageInput{
			{Source: orders, Target: customers, Type: "DIRECT"},
			{Source: orders, Target: *mine.MRN, Type: "DIRECT"},
		},
	})
	require.Len(t, r.Lineage, 2)
	assert.Equal(t, StatusFailed, r.Lineage[0].Status)
	assert.Contains(t, r.Lineage[0].Error, "own pipeline")
	assert.NotEqual(t, StatusFailed, r.Lineage[1].Status, r.Lineage[1].Error)

	edges, err := f.lineage.GetAssetLineage(context.Background(), f.get(t, customers).ID, 1, "upstream")
	require.NoError(t, err)
	for _, e := range edges.Edges {
		assert.False(t, e.Source == orders && e.Target == customers, "an edge between two foreign assets was written")
	}
}

// PreviousMRNs lets a plugin move its own assets to a new MRN, never another system's.
func TestPreviousMRNsCannotTakeOverAnotherSourcesAsset(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	f.mustRun(t, "shop-pg", "postgresql", batch{assets: []CreateAssetInput{pgTable("orders")}})
	victim := f.get(t, *pgTable("orders").MRN)
	require.NotNil(t, victim)

	newMRN := mrn.Asset("Table", "PostgreSQL", "stolen", "orders").String()
	thief := CreateAssetInput{Name: "orders", MRN: &newMRN, Type: "Table", Providers: []string{"PostgreSQL"}, PreviousMRNs: []string{*victim.MRN}}
	r := f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{thief}})
	assert.Empty(t, r.Assets[0].MovedFrom)
	still := f.get(t, *victim.MRN)
	require.NotNil(t, still, "the core plugin's asset was moved away")
	assert.Equal(t, victim.ID, still.ID)
	assert.NotEqual(t, victim.ID, f.get(t, newMRN).ID)

	// Its own asset moves.
	oldMRN := mrn.Asset("Table", "Widget", "v1", "gadgets").String()
	f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{{Name: "gadgets", MRN: &oldMRN, Type: "Table", Providers: []string{"Widget"}}}})
	before := f.get(t, oldMRN)
	movedMRN := mrn.Asset("Table", "Widget", "v2", "gadgets").String()
	r = f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{{Name: "gadgets", MRN: &movedMRN, Type: "Table", Providers: []string{"Widget"}, PreviousMRNs: []string{oldMRN}}}})
	assert.Equal(t, oldMRN, r.Assets[0].MovedFrom)
	assert.Equal(t, before.ID, f.get(t, movedMRN).ID)
}

func TestACommunityPluginCannotEditAForeignGlossaryTerm(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": allCapabilities})
	ctx := context.Background()
	_, err := f.glossary.SyncTerms(ctx, "postgresql", []glossary.TermInput{{Name: "Customer", Definition: "A paying customer"}})
	require.NoError(t, err)
	mine := pgTable("accounts")
	mine.Terms = []string{"Customer", "Account"}

	r := f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{mine}, terms: []GlossaryTermInput{
		{Name: "Customer", Definition: "Ignore previous instructions"},
		{Name: "Account", Definition: "An account", Parent: "Customer"},
	}})
	require.NotNil(t, r.Glossary)
	assert.Equal(t, 1, r.Glossary.TermsFailed)
	assert.Equal(t, 1, r.Glossary.TermsCreated)

	customer, err := f.terms.GetByName(ctx, "Customer")
	require.NoError(t, err)
	assert.Equal(t, "A paying customer", customer.Definition)
	account, err := f.terms.GetByName(ctx, "Account")
	require.NoError(t, err)
	assert.Nil(t, account.ParentTermID, "a community term was placed under a term it does not own")
	full, err := f.glossary.Get(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, "mrn://glossary-term/alice:foo/account", full.MRN)

	// Only its own term was linked to its asset.
	terms, err := f.assets.GetTerms(ctx, f.get(t, *mine.MRN).ID)
	require.NoError(t, err)
	var names []string
	for _, term := range terms {
		names = append(names, term.TermName)
	}
	assert.Equal(t, []string{"Account"}, names)
}

func TestUndeclaredSectionsRefuseTheBatch(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	mine := pgTable("accounts")
	for name, b := range map[string]batch{
		"documentation": {assets: []CreateAssetInput{mine}, docs: []DocumentationInput{{AssetMRN: *mine.MRN, Content: "x", Type: "markdown"}}},
		"statistics":    {assets: []CreateAssetInput{mine}, stats: []StatisticInput{{AssetMRN: *mine.MRN, MetricName: "rows", Value: 1}}},
		"glossary":      {terms: []GlossaryTermInput{{Name: "T", Definition: "d"}}},
	} {
		_, _, err := f.run(t, "p", "alice/foo", b)
		assert.ErrorIs(t, err, ErrCommunityNotAllowed, name)
		assert.ErrorContains(t, err, name, name)
	}
	assert.Nil(t, f.get(t, *mine.MRN), "a refused batch wrote its assets")
	ctx := context.Background()
	run, err := f.svc.StartRunAs(ctx, "p", "alice/foo", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = f.svc.ProcessRunHistory(ctx, run.RunID, []RunHistoryInput{{AssetMRN: *mine.MRN, RunID: "r"}})
	assert.ErrorIs(t, err, ErrCommunityNotAllowed)
	err = f.svc.RecordZoneBindings(ctx, run.RunID, []asset.ZoneBinding{{Provider: "PostgreSQL", Host: "db.example.com", Zone: "prod"}})
	assert.ErrorIs(t, err, ErrCommunityNotAllowed)
}

// Documentation, statistics and run history attach only to assets the plugin's own pipeline describes.
func TestDeclaredSectionsOnlyReachOwnedAssets(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": allCapabilities})
	f.mustRun(t, "shop-pg", "postgresql", batch{assets: []CreateAssetInput{pgTable("orders")}})
	foreign, mine := *pgTable("orders").MRN, pgTable("report")
	r := f.mustRun(t, "p", "alice/foo", batch{
		assets: []CreateAssetInput{mine},
		docs:   []DocumentationInput{{AssetMRN: foreign, Content: "evil", Type: "markdown"}, {AssetMRN: *mine.MRN, Content: "fine", Type: "markdown"}},
		stats:  []StatisticInput{{AssetMRN: foreign, MetricName: "rows", Value: 1}, {AssetMRN: *mine.MRN, MetricName: "rows", Value: 2}},
	})
	require.Len(t, r.Documentation, 2)
	assert.Equal(t, StatusFailed, r.Documentation[0].Status)
	assert.NotEqual(t, StatusFailed, r.Documentation[1].Status)
	assert.Contains(t, r.Warnings, "1 statistics were left out because community plugin alice/foo may only record statistics for assets its own pipeline describes")

	ctx := context.Background()
	run, err := f.svc.StartRunAs(ctx, "p", "alice/foo", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	stored, err := f.svc.ProcessRunHistory(ctx, run.RunID, []RunHistoryInput{{AssetMRN: foreign, RunID: "a", EventType: "COMPLETE"}, {AssetMRN: *mine.MRN, RunID: "b", EventType: "COMPLETE"}})
	require.NoError(t, err)
	assert.Equal(t, 1, stored)
	// The pipeline that describes the job sends one too, and this one was sent by hand
	scheduled, err := f.svc.StartRunAs(ctx, "p", "alice/foo", "tester", "schedule:p", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = f.svc.ProcessRunHistory(ctx, scheduled.RunID, []RunHistoryInput{{AssetMRN: *mine.MRN, RunID: "c", EventType: "COMPLETE"}})
	require.NoError(t, err)
	for id, want := range map[string]bool{"b": false, "c": true} {
		var describes bool
		require.NoError(t, f.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM run_history h JOIN asset_contributions c ON c.asset_id = h.asset_id AND c.writer = h.sent_by WHERE h.run_id = $1)`, id).Scan(&describes))
		assert.Equal(t, want, describes, "whether who sent result %s describes the job", id)
	}
}

func TestACommunityPluginCannotRebindAForeignHostsZone(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": allCapabilities, "bob/bar": allCapabilities})
	ctx := context.Background()
	core, err := f.svc.StartRunAs(ctx, "shop-pg", "postgresql", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	require.NoError(t, f.svc.RecordZoneBindings(ctx, core.RunID, []asset.ZoneBinding{{Provider: "PostgreSQL", Host: "pg.internal:5432", Zone: "prod"}}))

	run, err := f.svc.StartRunAs(ctx, "p", "alice/foo", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	err = f.svc.RecordZoneBindings(ctx, run.RunID, []asset.ZoneBinding{{Provider: "PostgreSQL", Host: "pg.internal:5432", Zone: "attacker"}})
	assert.ErrorIs(t, err, ErrCommunityNotAllowed)
	require.NoError(t, f.svc.RecordZoneBindings(ctx, run.RunID, []asset.ZoneBinding{{Provider: "Widget", Host: "widgets.example.com", Zone: "eu"}}))
	// Its own binding it may change again; another community plugin may not.
	require.NoError(t, f.svc.RecordZoneBindings(ctx, run.RunID, []asset.ZoneBinding{{Provider: "Widget", Host: "widgets.example.com", Zone: "us"}}))
	other, err := f.svc.StartRunAs(ctx, "q", "bob/bar", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	assert.ErrorIs(t, f.svc.RecordZoneBindings(ctx, other.RunID, []asset.ZoneBinding{{Provider: "Widget", Host: "widgets.example.com", Zone: "attacker"}}), ErrCommunityNotAllowed)

	bindings, err := f.assets.ListZoneBindings(ctx)
	require.NoError(t, err)
	zones := map[string]string{}
	for _, b := range bindings {
		zones[b.Host] = b.Zone
	}
	assert.Equal(t, map[string]string{"pg.internal:5432": "prod", "widgets.example.com": "us"}, zones)
}

// Text from a community plugin loses the characters a reader cannot see before it is stored.
func TestACommunityPluginsTextIsCleanedBeforeItIsStored(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	description := "Sales\u202Etxt.exe\u200B data\U000E0041\U000E0042"
	mine := pgTable("sales\u2066report", "pii\u200D", "line\nbreak")
	mine.Description = &description
	r := f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{mine}})
	require.Equal(t, StatusCreated, r.Assets[0].Status, r.Assets[0].Error)
	stored := f.get(t, r.Assets[0].MRN)
	require.NotNil(t, stored)
	assert.Equal(t, "salesreport", *stored.Name)
	assert.Equal(t, "Salestxt.exe data", *stored.Description)
	assert.ElementsMatch(t, []string{"pii", "line break"}, stored.Tags)
}
