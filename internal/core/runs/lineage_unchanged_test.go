package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// processRun is process that also hands back the run's internal id, so a test can read the entities the run recorded.
func processRun(t *testing.T, service Service, pipeline string, assets []CreateAssetInput, edges []LineageInput) (*ProcessAssetsResponse, string) {
	t.Helper()
	ctx := context.Background()

	run, err := service.StartRun(ctx, pipeline, "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)

	response, err := service.ProcessEntities(ReadInFull(ctx), run.RunID, assets, edges, nil, nil, nil, pipeline, "postgresql")
	require.NoError(t, err)

	require.NoError(t, service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))

	return response, run.ID
}

// lineageStatuses counts a run's lineage entities by status.
func lineageStatuses(t *testing.T, service Service, runID string) map[string]int {
	t.Helper()
	entities, _, err := service.ListRunEntities(context.Background(), runID, "lineage", "", 1000, 0)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, e := range entities {
		counts[e.Status]++
	}
	return counts
}

func responseLineageStatuses(response *ProcessAssetsResponse) map[string]int {
	counts := map[string]int{}
	for _, l := range response.Lineage {
		counts[l.Status]++
	}
	return counts
}

func TestProcessEntities_ReportsAnIdenticalEdgeAsUnchanged(t *testing.T) {
	t.Parallel()
	// Running a pipeline twice over a source that has not changed must not report every edge as changed, just as it does not report every asset as changed.
	pool := pgtest.TempDB(t)
	service, _ := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders"), tableInput("customers"), tableInput("payments")}
	edges := []LineageInput{
		{Source: "mrn://table/postgresql/customers", Target: "mrn://table/postgresql/orders", Type: "FOREIGN_KEY"},
		{
			Source: "mrn://table/postgresql/orders",
			Target: "mrn://table/postgresql/payments",
			Type:   "FOREIGN_KEY",
			ColumnLineage: []lineage.ColumnEdge{
				{FromColumns: []string{"id"}, ToColumn: "order_id"},
			},
		},
	}

	first, firstRun := processRun(t, service, "orders-pipeline", assets, edges)
	assert.Equal(t, map[string]int{StatusCreated: 2}, responseLineageStatuses(first))
	assert.Equal(t, map[string]int{StatusCreated: 2}, lineageStatuses(t, service, firstRun))

	second, secondRun := processRun(t, service, "orders-pipeline", assets, edges)
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, responseLineageStatuses(second))
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, lineageStatuses(t, service, secondRun))

	// A third run reads the second run's checkpoints, so unchanged has to carry forward rather than flip back.
	third, thirdRun := processRun(t, service, "orders-pipeline", assets, edges)
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, responseLineageStatuses(third))
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, lineageStatuses(t, service, thirdRun))
}

func TestProcessEntities_ReportsAnEdgeWhoseColumnLineageChangedAsUpdated(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, _ := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders"), tableInput("payments")}
	edge := LineageInput{
		Source: "mrn://table/postgresql/orders",
		Target: "mrn://table/postgresql/payments",
		Type:   "FOREIGN_KEY",
		ColumnLineage: []lineage.ColumnEdge{
			{FromColumns: []string{"id"}, ToColumn: "order_id"},
		},
	}

	processRun(t, service, "orders-pipeline", assets, []LineageInput{edge})

	changed := edge
	changed.ColumnLineage = []lineage.ColumnEdge{
		{FromColumns: []string{"id"}, ToColumn: "order_ref"},
	}
	second, secondRun := processRun(t, service, "orders-pipeline", assets, []LineageInput{changed})
	assert.Equal(t, map[string]int{StatusUpdated: 1}, responseLineageStatuses(second))
	assert.Equal(t, map[string]int{StatusUpdated: 1}, lineageStatuses(t, service, secondRun))
}

func TestProcessEntities_ReportsAnEdgeRestoredAfterOutOfBandDeletionAsChanged(t *testing.T) {
	t.Parallel()
	// The checkpoint alone cannot prove the edge is still there: one deleted by hand and written back by this run is a change.
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	service, lineageService := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders"), tableInput("customers")}
	edge := LineageInput{Source: "mrn://table/postgresql/customers", Target: "mrn://table/postgresql/orders", Type: "FOREIGN_KEY"}

	processRun(t, service, "orders-pipeline", assets, []LineageInput{edge})

	edgeID, err := lineageService.CreateDirectLineage(ctx, edge.Source, edge.Target, edge.Type, "")
	require.NoError(t, err)
	require.NoError(t, lineageService.DeleteDirectLineage(ctx, edgeID))

	second, _ := processRun(t, service, "orders-pipeline", assets, []LineageInput{edge})
	require.Len(t, second.Lineage, 1)
	assert.NotEqual(t, StatusUnchanged, second.Lineage[0].Status)
}

func TestProcessEntities_ReportsAnEdgeTakenOverFromAnotherDeclarerAsUpdated(t *testing.T) {
	t.Parallel()
	// Another pipeline declaring the same edge takes it over, so the next run of the first pipeline takes it back and that is a change.
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	service, lineageService := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders"), tableInput("customers")}
	edge := LineageInput{Source: "mrn://table/postgresql/customers", Target: "mrn://table/postgresql/orders", Type: "FOREIGN_KEY"}

	processRun(t, service, "orders-pipeline", assets, []LineageInput{edge})

	_, err := lineageService.CreateDeclaredLineage(ctx, edge.Source, edge.Target, edge.Type, "", "other-pipeline", nil)
	require.NoError(t, err)

	second, secondRun := processRun(t, service, "orders-pipeline", assets, []LineageInput{edge})
	assert.Equal(t, map[string]int{StatusUpdated: 1}, responseLineageStatuses(second))
	assert.Equal(t, map[string]int{StatusUpdated: 1}, lineageStatuses(t, service, secondRun))

	third, _ := processRun(t, service, "orders-pipeline", assets, []LineageInput{edge})
	assert.Equal(t, map[string]int{StatusUnchanged: 1}, responseLineageStatuses(third))
}

func TestProcessEntities_ReportsAnEdgeThatFailedLastRunAsChanged(t *testing.T) {
	t.Parallel()
	// A failed checkpoint carries the same hash as a successful one, but the last run never wrote the edge, so finding it in place now is not "unchanged" even when it names this pipeline as its declarer.
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	service, lineageService := newTestService(t, pool)

	edge := LineageInput{Source: "mrn://table/postgresql/customers", Target: "mrn://table/postgresql/orders", Type: "FOREIGN_KEY"}

	first, _ := processRun(t, service, "orders-pipeline", []CreateAssetInput{tableInput("orders")}, []LineageInput{edge})
	require.Len(t, first.Lineage, 1)
	require.Equal(t, StatusWaiting, first.Lineage[0].Status)

	// The other end arrives from another source, and the edge is declared under this pipeline's name before its next run.
	processRun(t, service, "customers-pipeline", []CreateAssetInput{tableInput("customers")}, nil)
	_, err := lineageService.CreateDeclaredLineage(ctx, edge.Source, edge.Target, edge.Type, "", "orders-pipeline", nil)
	require.NoError(t, err)

	second, _ := processRun(t, service, "orders-pipeline", []CreateAssetInput{tableInput("orders")}, []LineageInput{edge})
	require.Len(t, second.Lineage, 1)
	assert.NotEqual(t, StatusUnchanged, second.Lineage[0].Status)
}
