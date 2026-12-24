package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The warehouse pipeline discovers tables natively; the contracts pipeline only attaches what its contracts say to them.
const (
	warehousePipeline = "warehouse"
	contractsPipeline = "contracts"
)

type attachEnv struct {
	service Service
	assets  asset.Service
	lineage lineage.Service
}

func newAttachEnv(t *testing.T) *attachEnv {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assetService := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assetService)
	return &attachEnv{
		service: NewService(NewPostgresRepository(pool), assetService, lineageService, nil, nil, recorder),
		assets:  assetService,
		lineage: lineageService,
	}
}

func (e *attachEnv) run(t *testing.T, pipeline string, assets []CreateAssetInput, edges []LineageInput) (*ProcessAssetsResponse, string) {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRun(ctx, pipeline, "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(ReadInFull(ctx), run.RunID, assets, edges, nil, nil, nil, pipeline, "postgresql")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return response, run.ID
}

func (e *attachEnv) find(t *testing.T, mrn string) *asset.Asset {
	t.Helper()
	found, err := e.assets.GetByMRNs(context.Background(), []string{mrn})
	require.NoError(t, err)
	return found[mrn]
}

func (e *attachEnv) writers(t *testing.T, a *asset.Asset) []string {
	t.Helper()
	contribs, err := e.assets.Contributions(context.Background(), a.ID)
	require.NoError(t, err)
	out := make([]string, 0, len(contribs))
	for _, c := range contribs {
		out = append(out, c.Writer)
	}
	return out
}

func (e *attachEnv) assetStatuses(t *testing.T, runID string) map[string]int {
	t.Helper()
	entities, _, err := e.service.ListRunEntities(context.Background(), runID, "asset", "", 1000, 0)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, en := range entities {
		counts[en.Status]++
	}
	return counts
}

// contractFor is what a data contract says about a table: an owner and a contract key, sent attach-only.
func contractFor(name string) CreateAssetInput {
	in := tableInput(name)
	in.Metadata = map[string]interface{}{"contract_id": "orders-contract", "owner": "sales"}
	in.Tags = []string{"contract"}
	in.AttachOnly = true
	return in
}

var (
	warehouseWriter = WriterKey(warehousePipeline, "postgresql", "")
	contractsWriter = WriterKey(contractsPipeline, "postgresql", "")
)

func TestAttachOnly_SkipsAnAssetTheCatalogDoesNotHold(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	e.run(t, warehousePipeline, []CreateAssetInput{tableInput("customers")}, nil)

	edge := LineageInput{Source: customersMRN, Target: ordersMRN, Type: "FOREIGN_KEY"}
	first, firstRun := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, []LineageInput{edge})
	require.Len(t, first.Assets, 1)
	assert.Equal(t, StatusSkipped, first.Assets[0].Status)
	assert.Empty(t, first.Assets[0].Error, "a skipped asset is not an error")
	assert.Equal(t, ordersMRN, first.Assets[0].MRN)
	assert.Nil(t, e.find(t, ordersMRN), "an attach-only asset never creates the asset")
	assert.Equal(t, map[string]int{StatusSkipped: 1}, e.assetStatuses(t, firstRun))

	// The edge to the missing table follows the rule for any edge with a missing end.
	require.Len(t, first.Lineage, 1)
	assert.Equal(t, StatusWaiting, first.Lineage[0].Status)
	assert.Nil(t, e.find(t, ordersMRN), "an edge to a skipped asset does not create it either")

	// Nothing was checkpointed as created, so the next run skips it again rather than treating it as known.
	second, _ := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, nil)
	assert.Equal(t, StatusSkipped, second.Assets[0].Status)
	assert.Empty(t, second.StaleEntitiesRemoved)
	assert.Empty(t, second.StaleContributionsWithdrawn)
	assert.Nil(t, e.find(t, ordersMRN))
}

func TestAttachOnly_AttachesToAnAssetAnotherPipelineHolds(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	description := "Orders placed in the shop"
	native := tableInput("orders")
	native.Description = &description
	native.Metadata = map[string]interface{}{"row_count": 10}
	e.run(t, warehousePipeline, []CreateAssetInput{native}, nil)

	first, firstRun := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, nil)
	assert.Equal(t, StatusUpdated, first.Assets[0].Status)
	assert.Empty(t, first.Assets[0].Error)
	assert.Equal(t, map[string]int{StatusUpdated: 1}, e.assetStatuses(t, firstRun))

	got := e.find(t, ordersMRN)
	require.NotNil(t, got)
	assert.ElementsMatch(t, []string{warehouseWriter, contractsWriter}, e.writers(t, got))
	assert.Equal(t, "orders-contract", got.Metadata["contract_id"])
	assert.EqualValues(t, 10, got.Metadata["row_count"])
	assert.Contains(t, got.Tags, "contract")
	require.NotNil(t, got.Description)
	assert.Equal(t, description, *got.Description)

	second, _ := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, nil)
	assert.Equal(t, StatusUnchanged, second.Assets[0].Status)
}

func TestAttachOnly_WithdrawsLikeAnyContributionWhenNoLongerSent(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	e.run(t, warehousePipeline, []CreateAssetInput{tableInput("orders")}, nil)
	e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders"), contractFor("customers")}, nil)

	stopped, _ := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("customers")}, nil)
	assert.Equal(t, []string{ordersMRN}, stopped.StaleContributionsWithdrawn)
	assert.Empty(t, stopped.StaleEntitiesRemoved, "the table its own plugin found stays")

	got := e.find(t, ordersMRN)
	require.NotNil(t, got)
	assert.Equal(t, []string{warehouseWriter}, e.writers(t, got))
	assert.NotContains(t, got.Metadata, "contract_id")
}

func TestAttachOnly_DoesNotKeepAnAssetItsOwnPluginStoppedFinding(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	e.run(t, warehousePipeline, []CreateAssetInput{tableInput("orders"), tableInput("customers")}, nil)
	e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, nil)

	// The table is dropped: its own plugin withdraws, and the contract's contribution alone keeps the asset for now, as the existing rules say.
	dropped, _ := e.run(t, warehousePipeline, []CreateAssetInput{tableInput("customers")}, nil)
	assert.Equal(t, []string{ordersMRN}, dropped.StaleContributionsWithdrawn)
	require.NotNil(t, e.find(t, ordersMRN))

	// The contract's next run finds nothing else describing the table, so it skips it and withdraws, which removes the asset.
	next, _ := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, nil)
	assert.Equal(t, StatusSkipped, next.Assets[0].Status)
	assert.Equal(t, []string{ordersMRN}, next.StaleEntitiesRemoved)
	assert.Nil(t, e.find(t, ordersMRN))
}

func TestAttachOnly_SkipsAnAssetHeldOnlyAsALineageStub(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	ctx := context.Background()
	name := "orders"
	mrnValue := ordersMRN
	_, err := e.assets.Create(ctx, asset.CreateInput{
		Name: &name, MRN: &mrnValue, Type: "Table", Providers: []string{"PostgreSQL"},
		CreatedBy: "tester", IsStub: true, Writer: "openlineage", Role: asset.RoleReference,
	})
	require.NoError(t, err)

	response, _ := e.run(t, contractsPipeline, []CreateAssetInput{contractFor("orders")}, nil)
	assert.Equal(t, StatusSkipped, response.Assets[0].Status)

	got := e.find(t, ordersMRN)
	require.NotNil(t, got)
	assert.True(t, got.IsStub, "attaching to a stub would turn it into a stand-in")
	assert.Equal(t, []string{"openlineage"}, e.writers(t, got))
}

func TestAttachOnly_NeverMovesAnAssetFromAPreviousMRN(t *testing.T) {
	t.Parallel()
	e := newAttachEnv(t)
	e.run(t, warehousePipeline, []CreateAssetInput{tableInput("orders_old")}, nil)
	oldMRN := "mrn://asset/table/postgresql/orders_old"
	require.NotNil(t, e.find(t, oldMRN))

	contract := contractFor("orders")
	contract.PreviousMRNs = []string{oldMRN}
	response, _ := e.run(t, contractsPipeline, []CreateAssetInput{contract}, nil)
	assert.Equal(t, StatusSkipped, response.Assets[0].Status)
	assert.Empty(t, response.Assets[0].MovedFrom)
	assert.NotNil(t, e.find(t, oldMRN), "the old asset stays where its own plugin put it")
	assert.Nil(t, e.find(t, ordersMRN))
}
