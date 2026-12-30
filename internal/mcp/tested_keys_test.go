package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAKeyATestShowedIsOnTheCardAndBesideAResultUntilItIsTurnedOff(t *testing.T) {
	db := pgtest.TempDB(t)
	a := tableAsset(a1, "orders", "Table", "PostgreSQL")
	a.Schema = map[string]string{"columns": `[{"column_name":"id","data_type":"integer"},{"column_name":"total","data_type":"numeric"}]`}
	a.Metadata = map[string]any{"schema": "marts", "unique_keys": []any{map[string]any{"columns": []any{"id"}, "source": "dbt", "tested": "2026-12-03"}}}
	_, err := db.Exec(context.Background(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'orders', $2, 'Table', '{postgresql}', 't')`, a.ID, *a.MRN)
	require.NoError(t, err)
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), clean{}).WithoutCounts()
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "orders", Type: "Table"}}}
	const line = "dbt tested on 3 December 2026 that id has one row for each value."
	said := func() (card, beside string) {
		res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: "SELECT count(*) FROM orders"})
		require.NoError(t, err)
		return must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1})), resultString(res)
	}
	card, beside := said()
	assert.Contains(t, card, "\n"+line+"\n")
	assert.NotContains(t, card, "unique_keys", "it is said once")
	assert.Contains(t, card, "marts")
	assert.Contains(t, beside, line)
	assert.Contains(t, a.Metadata, "unique_keys", "the asset itself is left alone")

	keys, err := tc.measured.Tested(context.Background(), a)
	require.NoError(t, err)
	require.NoError(t, tc.measured.TurnOff(context.Background(), a, tablefacts.SeesAll(true), keys[0].ID, "Ana"))
	card, beside = said()
	assert.NotContains(t, card, "one row for each value")
	assert.NotContains(t, card, "unique_keys")
	assert.NotContains(t, beside, "one row for each value")
}

func TestAForeignKeyATestShowedIsToldUntilItIsTurnedOff(t *testing.T) {
	db := pgtest.TempDB(t)
	a := tableAsset(a1, "orders", "Table", "PostgreSQL")
	a.Schema = map[string]string{"columns": `[{"column_name":"id","data_type":"integer"},{"column_name":"customer_id","data_type":"integer"}]`}
	a.Metadata = map[string]any{"schema": "marts", "foreign_keys": []any{map[string]any{"columns": []any{"customer_id"}, "referenced_table": "marts.clients", "referenced_columns": []any{"id"}, "source": "dbt", "tested": "2026-12-03"}}}
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'orders', $2, 'Table', '{postgresql}', 't')`, a.ID, *a.MRN)
	require.NoError(t, err)
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), clean{}).WithoutCounts()
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "orders", Type: "Table"}}}
	said := func() (card, beside string) {
		res, _, err := tc.queryData(t.Context(), nil, QueryDataInput{Source: "shop", Statement: "SELECT customer_id FROM orders"})
		require.NoError(t, err)
		return must(t)(tc.discoverData(t.Context(), nil, DiscoverDataInput{ID: a1})), resultString(res)
	}
	card, beside := said()
	assert.Contains(t, card, "marts.clients.id")
	assert.Contains(t, beside, "customer_id points to marts.clients.id.")
	page, err := tc.measured.Page(t.Context(), a, tablefacts.SeesAll(true), false)
	require.NoError(t, err)
	require.NoError(t, tc.measured.TurnOff(t.Context(), a, tablefacts.SeesAll(true), page.References[0].ID, "Ana"))
	card, beside = said()
	assert.NotContains(t, card, "clients")
	assert.NotContains(t, beside, "clients")
}
