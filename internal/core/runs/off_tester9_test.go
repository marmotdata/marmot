package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change. They were written at 27186ec84.

func TestATagTwoSourcesSendStaysOffBoth(t *testing.T) {
	e, _ := newScheduledEnv(t)
	with := func(text string, tags ...string) CreateAssetInput {
		in := says(text, nil)
		in.Tags = tags
		return in
	}
	off := func() {
		t.Helper()
		_, err := e.assets.RemoveTag(t.Context(), e.find(t, warehouseOrders).ID, "x")
		require.NoError(t, err)
	}
	e.sends(t, "schedule:"+keptPipeline, "kept", with("A", "x", "y"))
	e.sends(t, "schedule:"+gonePipeline, "gone", with("B", "x", "z"))
	off()
	e.sends(t, "schedule:"+keptPipeline, "kept", with("A2", "x", "y"))
	e.sends(t, "schedule:"+gonePipeline, "renamed", with("B2", "x", "z"))
	assert.ElementsMatch(t, []string{"y", "z"}, e.find(t, warehouseOrders).Tags)

	_, err := e.assets.AddTag(t.Context(), e.find(t, warehouseOrders).ID, "x")
	require.NoError(t, err)
	off()
	e.sends(t, "schedule:"+keptPipeline, "kept", with("A3", "x", "y"))
	assert.ElementsMatch(t, []string{"y", "z"}, e.find(t, warehouseOrders).Tags, "added and taken off again")
}

// A deleted pipeline finds nothing any more, so its words must not keep a table in the catalog that the pipeline that is left no longer finds.
func TestADroppedTableGoesThoughADeletedPipelineOnceFoundIt(t *testing.T) {
	e, db := newScheduledEnv(t)
	e.sends(t, "schedule:"+keptPipeline, "kept", says("A", nil))
	e.sends(t, "schedule:"+gonePipeline, "gone", says("B", nil))
	_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	e.sends(t, "schedule:"+keptPipeline, "kept", says("A", nil))

	run, err := e.service.StartRunAs(t.Context(), "kept", "postgresql", "tester", "schedule:"+keptPipeline, plugin.RawPluginConfig{})
	require.NoError(t, err)
	left, mrn := says("another table", nil), newTable
	left.MRN, left.Name = &mrn, "new"
	_, err = e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{left}, nil, nil, nil, nil, "kept", "postgresql")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	assert.Nil(t, e.find(t, warehouseOrders), "the table was dropped and no pipeline finds it")
}

// dbt without catalog.json knows only the columns somebody described. Main and 967dd44ed keep the four of the warehouse here.
func TestTheColumnsOfADeletedWarehousePipelineAreNotCutToThoseDbtDescribes(t *testing.T) {
	e, db := newScheduledEnv(t)
	all := says("orders", nil)
	all.Schema = map[string]any{"columns": `[{"column_name":"id"},{"column_name":"amount"},{"column_name":"status"},{"column_name":"at"}]`}
	e.sends(t, "schedule:"+gonePipeline, "gone", all)
	some := says("dbt", nil)
	some.Schema = map[string]any{"dbt": `[{"name":"id","description":"key"}]`}
	require.NoError(t, e.send(t.Context(), "schedule:"+keptPipeline, "kept", some))
	_, err := db.Exec(t.Context(), `UPDATE asset_contributions SET role = 'federated' WHERE writer LIKE 'run:kept/%'`)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	require.NoError(t, e.send(t.Context(), "schedule:"+keptPipeline, "kept", some))
	assert.Contains(t, e.find(t, warehouseOrders).Schema["columns"], "amount")
}
