package lineage_test

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Events go on mentioning a table a pipeline no longer sees, so the asset they make in its place has to be the one it was.
func TestAnEventBringsBackTheAssetARunRemoved(t *testing.T) {
	h := newHarness(t)
	table := func(name string) runs.CreateAssetInput {
		m := "mrn://asset/table/postgresql/shop.public." + name
		return runs.CreateAssetInput{Name: name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}}
	}
	ds := map[string]any{"namespace": "postgres://db.example.com:5432", "name": "shop.public.orders"}
	event := map[string]any{"eventType": "COMPLETE", "eventTime": "2026-12-25T10:00:00Z", "producer": "https://example.com/airflow",
		"run": map[string]any{"runId": "0193f000-0000-7000-8000-000000000001"}, "job": map[string]any{"namespace": "etl", "name": "load"}, "inputs": []any{ds}}
	h.sendJSON(event)
	filed := h.query(`SELECT mrn FROM assets WHERE type = 'Table'`)
	require.Len(t, filed, 1)
	orders := table("orders")
	mrn := filed[0]["mrn"].(string)
	orders.MRN = &mrn
	h.exec(`DELETE FROM lineage_edges`)
	h.exec(`DELETE FROM assets`)

	h.pluginRun("shop", "postgresql", []runs.CreateAssetInput{orders, table("other")}, nil)
	was, err := h.assets.GetByMRN(h.ctx, mrn)
	require.NoError(t, err)
	h.pluginRun("shop", "postgresql", []runs.CreateAssetInput{table("other")}, nil)
	_, err = h.assets.GetByMRN(h.ctx, mrn)
	require.ErrorIs(t, err, asset.ErrAssetNotFound)

	h.sendJSON(event)
	h.pluginRun("shop", "postgresql", []runs.CreateAssetInput{orders, table("other")}, nil)
	now, err := h.assets.GetByMRN(h.ctx, mrn)
	require.NoError(t, err)
	assert.Equal(t, was.ID, now.ID)
}
