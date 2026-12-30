package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// processDocs runs one ingest that hands over assets and documentation, and returns the run's internal id so a test can read the entities it recorded.
func processDocs(t *testing.T, service Service, pipeline string, assets []CreateAssetInput, docs []DocumentationInput) (*ProcessAssetsResponse, string) {
	t.Helper()
	ctx := context.Background()

	run, err := service.StartRun(ctx, pipeline, "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)

	response, err := service.ProcessEntities(ReadInFull(ctx), run.RunID, assets, nil, docs, nil, nil, pipeline, "postgresql")
	require.NoError(t, err)

	require.NoError(t, service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))

	return response, run.ID
}

func documentationStatuses(t *testing.T, service Service, runID string) map[string]int {
	t.Helper()
	entities, _, err := service.ListRunEntities(context.Background(), runID, "documentation", "", 1000, 0)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, e := range entities {
		counts[e.Status]++
	}
	return counts
}

func responseDocumentationStatuses(response *ProcessAssetsResponse) map[string]int {
	counts := map[string]int{}
	for _, d := range response.Documentation {
		counts[d.Status]++
	}
	return counts
}

func TestProcessEntities_ReportsUnchangedDocumentationAsUnchanged(t *testing.T) {
	t.Parallel()
	// Running a pipeline twice over documentation that has not changed must not report it as changed, just as it does not report unchanged assets or edges as changed.
	pool := pgtest.TempDB(t)
	service, _ := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders"), tableInput("customers")}
	docs := []DocumentationInput{
		{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders\n\nOne row per order."},
		{AssetMRN: "mrn://table/postgresql/customers", Type: "readme", Content: "# Customers"},
	}

	first, firstRun := processDocs(t, service, "docs-pipeline", assets, docs)
	assert.Equal(t, map[string]int{StatusCreated: 2}, responseDocumentationStatuses(first))
	assert.Equal(t, map[string]int{StatusCreated: 2}, documentationStatuses(t, service, firstRun))

	second, secondRun := processDocs(t, service, "docs-pipeline", assets, docs)
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, responseDocumentationStatuses(second))
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, documentationStatuses(t, service, secondRun))

	// A third run reads the second run's checkpoints, so unchanged has to carry forward rather than flip back.
	third, _ := processDocs(t, service, "docs-pipeline", assets, docs)
	assert.Equal(t, map[string]int{StatusUnchanged: 2}, responseDocumentationStatuses(third))
}

func TestProcessEntities_ReportsChangedDocumentationAsUpdated(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	service, _ := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders"), tableInput("customers")}
	docs := []DocumentationInput{
		{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"},
		{AssetMRN: "mrn://table/postgresql/customers", Type: "readme", Content: "# Customers"},
	}
	processDocs(t, service, "docs-pipeline", assets, docs)

	changed := []DocumentationInput{docs[0], docs[1]}
	changed[0].Content = "# Orders\n\nNow with a description."
	second, secondRun := processDocs(t, service, "docs-pipeline", assets, changed)
	assert.Equal(t, map[string]int{StatusUpdated: 1, StatusUnchanged: 1}, responseDocumentationStatuses(second))
	assert.Equal(t, map[string]int{StatusUpdated: 1, StatusUnchanged: 1}, documentationStatuses(t, service, secondRun))
	for _, d := range second.Documentation {
		if d.AssetMRN == "mrn://asset/table/postgresql/orders" {
			assert.Equal(t, StatusUpdated, d.Status)
		}
	}
}

func TestProcessEntities_ReportsDocumentationUpdatedOnceAfterUpgrade(t *testing.T) {
	t.Parallel()
	// Checkpoints written before documentation was hashed held field names, so the first run after the upgrade reads each document as updated and the next as unchanged.
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	service, _ := newTestService(t, pool)

	assets := []CreateAssetInput{tableInput("orders")}
	docs := []DocumentationInput{{AssetMRN: "mrn://table/postgresql/orders", Type: "readme", Content: "# Orders"}}
	processDocs(t, service, "docs-pipeline", assets, docs)

	_, err := pool.Exec(ctx, `UPDATE run_checkpoints SET source_fields = ARRAY['asset_mrn', 'type'] WHERE entity_type = 'documentation'`)
	require.NoError(t, err)

	second, _ := processDocs(t, service, "docs-pipeline", assets, docs)
	assert.Equal(t, map[string]int{StatusUpdated: 1}, responseDocumentationStatuses(second))

	third, _ := processDocs(t, service, "docs-pipeline", assets, docs)
	assert.Equal(t, map[string]int{StatusUnchanged: 1}, responseDocumentationStatuses(third))
}
