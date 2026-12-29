package runs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	ordersMRN    = "mrn://asset/table/postgresql/orders"
	customersMRN = "mrn://asset/table/postgresql/customers"
)

type docsTestEnv struct {
	service  Service
	lineage  lineage.Service
	docs     assetdocs.Service
	pool     *pgxpool.Pool
	pipeline string
}

func newDocsTestEnv(t *testing.T) *docsTestEnv {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assetService := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assetService)
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(pool))
	return &docsTestEnv{
		service:  NewService(NewPostgresRepository(pool), assetService, lineageService, nil, docs, recorder),
		lineage:  lineageService,
		docs:     docs,
		pool:     pool,
		pipeline: "docs-pipeline",
	}
}

// run is one completed ingest of a pipeline's postgresql source by an owner, returning the response and the run's internal id.
func (e *docsTestEnv) run(t *testing.T, pipeline, owner string, assets []CreateAssetInput, edges []LineageInput, docs []DocumentationInput) (*ProcessAssetsResponse, string) {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRunAs(ctx, pipeline, "postgresql", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(ReadInFull(ctx), run.RunID, assets, edges, docs, nil, nil, pipeline, "postgresql")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return response, run.ID
}

// stored returns the asset's documents by source.
func (e *docsTestEnv) stored(t *testing.T, mrn string) map[string]assetdocs.Documentation {
	t.Helper()
	docs, err := e.docs.Get(context.Background(), mrn)
	require.NoError(t, err)
	out := map[string]assetdocs.Documentation{}
	for _, d := range docs {
		out[d.Source] = d
	}
	return out
}

func (e *docsTestEnv) entityStatuses(t *testing.T, runID, entityType string) map[string]int {
	t.Helper()
	entities, _, err := e.service.ListRunEntities(context.Background(), runID, entityType, "", 1000, 0)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, en := range entities {
		counts[en.Status]++
	}
	return counts
}

func (e *docsTestEnv) edgeExists(t *testing.T, source, target string) bool {
	t.Helper()
	exists, err := e.lineage.EdgeExists(context.Background(), source, target)
	require.NoError(t, err)
	return exists
}

var docAssets = []CreateAssetInput{tableInput("orders"), tableInput("customers")}

func TestProcessEntities_StoresTheDocumentationARunSends(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	source := documentationSource(e.pipeline, "postgresql", "readme")
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders\n\nOne row per order."}}

	e.run(t, e.pipeline, "", docAssets, nil, docs)
	got := e.stored(t, ordersMRN)
	require.Contains(t, got, source)
	assert.Equal(t, "# Orders\n\nOne row per order.", got[source].Content)

	changed := []DocumentationInput{docs[0]}
	changed[0].Content = "# Orders\n\nNow with returns."
	e.run(t, e.pipeline, "", docAssets, nil, changed)
	got = e.stored(t, ordersMRN)
	assert.Equal(t, "# Orders\n\nNow with returns.", got[source].Content)
	assert.Len(t, got, 1, "an update replaces the run's document rather than adding one")
}

func TestProcessEntities_LeavesUnchangedDocumentationUntouched(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	source := documentationSource(e.pipeline, "postgresql", "readme")
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}

	e.run(t, e.pipeline, "", docAssets, nil, docs)
	before := e.stored(t, ordersMRN)[source]

	time.Sleep(10 * time.Millisecond)
	second, _ := e.run(t, e.pipeline, "", docAssets, nil, docs)
	require.Equal(t, StatusUnchanged, second.Documentation[0].Status)
	after := e.stored(t, ordersMRN)[source]
	assert.Equal(t, before.Content, after.Content)
	assert.True(t, before.UpdatedAt.Equal(after.UpdatedAt), "an unchanged document is not written again")
}

func TestProcessEntities_StoresUnchangedDocumentationThatWasNeverStored(t *testing.T) {
	t.Parallel()
	// Runs from before documentation was stored left checkpoints but no document, so the first run after the upgrade reads each one as unchanged and must still store it.
	e := newDocsTestEnv(t)
	source := documentationSource(e.pipeline, "postgresql", "readme")
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}

	e.run(t, e.pipeline, "", docAssets, nil, docs)
	_, err := e.pool.Exec(context.Background(), `DELETE FROM documentation`)
	require.NoError(t, err)

	second, _ := e.run(t, e.pipeline, "", docAssets, nil, docs)
	require.Equal(t, StatusUnchanged, second.Documentation[0].Status)
	assert.Equal(t, "# Orders", e.stored(t, ordersMRN)[source].Content)
}

func TestProcessEntities_RemovesDocumentationARunStopsSending(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	source := documentationSource(e.pipeline, "postgresql", "readme")
	docs := []DocumentationInput{
		{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"},
		{AssetMRN: "mrn://table/postgresql/customers", Type: "readme", Content: "# Customers"},
	}
	e.run(t, e.pipeline, "", docAssets, nil, docs)

	second, secondRun := e.run(t, e.pipeline, "", docAssets, nil, docs[1:])
	assert.Equal(t, 1, second.DocumentationDeleted)
	assert.Empty(t, e.stored(t, ordersMRN))
	assert.Contains(t, e.stored(t, customersMRN), source)
	assert.Equal(t, map[string]int{StatusDeleted: 1, StatusUnchanged: 1}, e.entityStatuses(t, secondRun, "documentation"))

	// The run after records nothing more about it, and sending it again creates it again.
	third, _ := e.run(t, e.pipeline, "", docAssets, nil, docs[1:])
	assert.Equal(t, 0, third.DocumentationDeleted)
	fourth, _ := e.run(t, e.pipeline, "", docAssets, nil, docs)
	assert.Equal(t, map[string]int{StatusCreated: 1, StatusUnchanged: 1}, responseDocumentationStatuses(fourth))
	assert.Equal(t, "# Orders", e.stored(t, ordersMRN)[source].Content)
}

func TestProcessEntities_KeepsDocumentationAnotherOwnerStillSends(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	source := documentationSource(e.pipeline, "postgresql", "readme")
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}
	e.run(t, e.pipeline, "user:alice", docAssets, nil, docs)
	e.run(t, e.pipeline, "user:bob", docAssets, nil, docs)

	second, _ := e.run(t, e.pipeline, "user:alice", docAssets, nil, nil)
	assert.Equal(t, 0, second.DocumentationDeleted)
	assert.Contains(t, e.stored(t, ordersMRN), source)
}

func TestProcessEntities_NeverTouchesHandWrittenDocumentation(t *testing.T) {
	t.Parallel()
	// A person's document on the same asset, even under a source spelt like the run's document type, survives the run creating, changing and withdrawing its own document. It is put away when the pipeline is destroyed and comes back with the asset.
	e := newDocsTestEnv(t)
	ctx := context.Background()
	require.NoError(t, e.docs.Create(ctx, assetdocs.Documentation{MRN: ordersMRN, Source: "readme", Content: "Written by hand"}))

	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}
	e.run(t, e.pipeline, "", docAssets, nil, docs)
	assert.Len(t, e.stored(t, ordersMRN), 2)

	docs[0].Content = "# Orders v2"
	e.run(t, e.pipeline, "", docAssets, nil, docs)
	e.run(t, e.pipeline, "", docAssets, nil, nil)
	got := e.stored(t, ordersMRN)
	require.Len(t, got, 1)
	assert.Equal(t, "Written by hand", got["readme"].Content)

	_, err := e.service.DestroyPipeline(ctx, e.pipeline)
	require.NoError(t, err)
	assert.Empty(t, e.stored(t, ordersMRN))
	e.run(t, e.pipeline, "", docAssets, nil, nil)
	assert.Equal(t, got, e.stored(t, ordersMRN))
}

func TestDestroyPipeline_DeletesTheDocumentationItsRunsStored(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	ctx := context.Background()
	require.NoError(t, e.docs.Create(ctx, assetdocs.Documentation{MRN: customersMRN, Source: "wiki", Content: "Written by hand"}))
	docs := []DocumentationInput{
		{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"},
		{AssetMRN: "mrn://table/postgresql/customers", Type: "readme", Content: "# Customers"},
	}
	e.run(t, e.pipeline, "", docAssets, nil, docs)

	wiki := e.stored(t, customersMRN)["wiki"]
	response, err := e.service.DestroyPipeline(ctx, e.pipeline)
	require.NoError(t, err)
	assert.Equal(t, 2, response.DocumentationDeleted)
	assert.Empty(t, e.stored(t, ordersMRN))
	assert.Empty(t, e.stored(t, customersMRN))
	defer func() {
		e.run(t, e.pipeline, "", docAssets, nil, nil)
		assert.Equal(t, map[string]assetdocs.Documentation{"wiki": wiki}, e.stored(t, customersMRN), "what a person wrote is put away, not deleted")
	}()

	runs, _, err := e.service.ListRuns(ctx, e.pipeline, 10, 0)
	require.NoError(t, err)
	for _, r := range runs {
		if r.SourceName == "destroy" {
			assert.Equal(t, 0, r.Summary.DocumentationAdded, "a destroy run adds no documentation")
		}
	}
}

var ordersEdge = LineageInput{Source: "mrn://table/postgresql/customers", Target: "mrn://table/postgresql/orders", Type: "FOREIGN_KEY"}

// The destroy run's summary reports the edges it removed as deletions, never as updates.
func TestDestroyPipeline_ReportsDeletedEdgesAsDeletions(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	ctx := context.Background()
	e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, nil)
	require.True(t, e.edgeExists(t, customersMRN, ordersMRN))

	response, err := e.service.DestroyPipeline(ctx, e.pipeline)
	require.NoError(t, err)
	assert.Equal(t, 1, response.LineageDeleted)
	assert.Equal(t, 2, response.AssetsDeleted)
	assert.False(t, e.edgeExists(t, customersMRN, ordersMRN))

	runs, _, err := e.service.ListRuns(ctx, e.pipeline, 10, 0)
	require.NoError(t, err)
	var destroy *plugin.Run
	for _, r := range runs {
		if r.SourceName == "destroy" {
			destroy = r
		}
	}
	require.NotNil(t, destroy, "destroying a pipeline records a destroy run")
	require.NotNil(t, destroy.Summary)
	assert.Equal(t, 1, destroy.Summary.LineageDeleted)
	assert.Equal(t, 0, destroy.Summary.LineageUpdated, "a deleted edge is not an updated one")
	assert.Equal(t, 0, destroy.Summary.LineageCreated)
	assert.Equal(t, 2, destroy.Summary.AssetsDeleted)
}

func TestProcessEntities_RemovesAnEdgeARunStopsSending(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, nil)
	require.True(t, e.edgeExists(t, customersMRN, ordersMRN))

	second, secondRun := e.run(t, e.pipeline, "", docAssets, nil, nil)
	assert.Equal(t, 1, second.LineageDeleted)
	assert.False(t, e.edgeExists(t, customersMRN, ordersMRN))
	assert.Equal(t, map[string]int{StatusDeleted: 1}, e.entityStatuses(t, secondRun, "lineage"))

	third, _ := e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, nil)
	assert.Equal(t, StatusCreated, third.Lineage[0].Status)
	assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
}

func TestProcessEntities_ForgetsAnEdgeThatWentWithItsAsset(t *testing.T) {
	t.Parallel()
	env := newDocsTestEnv(t)
	orders, customers := tableInput("orders"), tableInput("customers")
	env.run(t, env.pipeline, "", []CreateAssetInput{orders, customers}, []LineageInput{{Source: ordersMRN, Target: customersMRN, Type: "FOREIGN_KEY"}}, nil)
	_, second := env.run(t, env.pipeline, "", []CreateAssetInput{customers}, nil, nil)

	var left int
	require.NoError(t, env.pool.QueryRow(context.Background(), `SELECT count(*) FROM run_checkpoints WHERE run_id = $1 AND entity_type = 'lineage'`, second).Scan(&left))
	assert.Zero(t, left, "every later run would try to remove it again")
}

func TestProcessEntities_KeepsAnEdgeWhoseAssetTheRunRenamed(t *testing.T) {
	t.Parallel()
	env := newDocsTestEnv(t)
	orders, customers := tableInput("orders"), tableInput("customers")
	doc := DocumentationInput{AssetMRN: ordersMRN, Content: "One row an order.", Type: "readme"}
	env.run(t, env.pipeline, "", []CreateAssetInput{orders, customers}, []LineageInput{{Source: ordersMRN, Target: customersMRN, Type: "FOREIGN_KEY"}}, []DocumentationInput{doc})

	renamed := "mrn://asset/table/postgresql/shop.public.orders"
	orders.MRN, orders.PreviousMRNs = &renamed, []string{ordersMRN}
	doc.AssetMRN = renamed
	env.run(t, env.pipeline, "", []CreateAssetInput{orders, customers}, []LineageInput{{Source: renamed, Target: customersMRN, Type: "FOREIGN_KEY"}}, []DocumentationInput{doc})
	assert.True(t, env.edgeExists(t, renamed, customersMRN))
	assert.Len(t, env.stored(t, renamed), 1)
}

func TestProcessEntities_UnchangedRunRemovesNothing(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}
	e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, docs)

	second, secondRun := e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, docs)
	assert.Equal(t, 0, second.LineageDeleted)
	assert.Equal(t, 0, second.DocumentationDeleted)
	assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
	assert.Len(t, e.stored(t, ordersMRN), 1)
	assert.Equal(t, map[string]int{StatusUnchanged: 1}, e.entityStatuses(t, secondRun, "lineage"))
	assert.Equal(t, map[string]int{StatusUnchanged: 1}, e.entityStatuses(t, secondRun, "documentation"))
}

func TestProcessEntities_KeepsAnEdgeAnotherPipelineStillSends(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// lastDeclarer is the pipeline whose run declared the edge last before the first pipeline stops sending it.
		lastDeclarer string
	}{
		{"declared last by the other pipeline", "other-pipeline"},
		{"declared last by the withdrawing pipeline", "docs-pipeline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDocsTestEnv(t)
			first, second := "other-pipeline", e.pipeline
			if tc.lastDeclarer == "other-pipeline" {
				first, second = e.pipeline, "other-pipeline"
			}
			e.run(t, first, "", docAssets, []LineageInput{ordersEdge}, nil)
			e.run(t, second, "", docAssets, []LineageInput{ordersEdge}, nil)

			response, _ := e.run(t, e.pipeline, "", docAssets, nil, nil)
			assert.Equal(t, 0, response.LineageDeleted)
			assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
		})
	}
}

func TestProcessEntities_KeepsAnEdgeSomeoneDeclaredByHand(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	ctx := context.Background()
	e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, nil)
	// A person declares the same edge, so it is theirs now.
	_, err := e.lineage.CreateDeclaredLineage(ctx, customersMRN, ordersMRN, "FOREIGN_KEY", "", "Ana Lopez", nil)
	require.NoError(t, err)

	response, _ := e.run(t, e.pipeline, "", docAssets, nil, nil)
	assert.Equal(t, 0, response.LineageDeleted)
	assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
}

func TestProcessEntities_RemovesNothingWhenTheRunInheritedAnotherOwnersBaseline(t *testing.T) {
	t.Parallel()
	// An owner's first run adopts the baseline from before runs had owners, which may hold what someone else's run found.
	e := newDocsTestEnv(t)
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}
	e.run(t, e.pipeline, "", docAssets, []LineageInput{ordersEdge}, docs)

	response, _ := e.run(t, e.pipeline, "user:alice", docAssets, nil, nil)
	assert.Equal(t, 0, response.LineageDeleted)
	assert.Equal(t, 0, response.DocumentationDeleted)
	assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
	assert.Len(t, e.stored(t, ordersMRN), 1)
}
