package runs

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change. They were written at 27186ec84.

func TestATagTwoSourcesSendStaysOffBoth(t *testing.T) {
	t.Parallel()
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

// dbt without catalog.json knows only the columns somebody described. Main keeps the four of the warehouse here. The second run is of a plugin that federates, as dbt does, so that it ranks below the warehouse's at every run.
func TestTheColumnsOfADeletedWarehousePipelineAreNotCutToThoseDbtDescribes(t *testing.T) {
	const federates = "tester9_federates"
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: federates, Federates: true}, nil)
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore(federates) })
	e, db := newScheduledEnv(t)
	all := says("orders", nil)
	all.Schema = map[string]any{"columns": `[{"column_name":"id"},{"column_name":"amount"},{"column_name":"status"},{"column_name":"at"}]`}
	e.sends(t, "schedule:"+gonePipeline, "gone", all)
	some := says("dbt", nil)
	some.Schema = map[string]any{"dbt": `[{"name":"id","description":"key"}]`}
	dbt := func() {
		t.Helper()
		run, err := e.service.StartRunAs(t.Context(), "kept", federates, "tester", "schedule:"+keptPipeline, plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{some}, nil, nil, nil, nil, "kept", federates)
		require.NoError(t, err)
		require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	}
	dbt()
	_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	dbt()
	contribs, err := e.assets.Contributions(t.Context(), e.find(t, warehouseOrders).ID)
	require.NoError(t, err)
	for _, c := range contribs {
		require.Equal(t, strings.HasPrefix(c.Writer, "run:gone/"), c.Past)
		require.Equal(t, map[bool]string{true: asset.RoleNative, false: asset.RoleFederated}[c.Past], c.Role)
	}
	assert.Contains(t, e.find(t, warehouseOrders).Schema["columns"], "amount")
}
