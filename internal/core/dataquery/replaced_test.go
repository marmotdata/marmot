package dataquery

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestASourceListsWhatReplacesATableBeforeIt(t *testing.T) {
	db := pgtest.TempDB(t)
	var id string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('shop', 'postgresql', '{}', '', true, true) RETURNING id`).Scan(&id))
	for _, name := range []string{"orders", "orders_v2", "products"} {
		_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1::text, $1::text, $2, 'Table', '{PostgreSQL}', jsonb_build_object('database', 'shop', 'schema', 'public', 'table_name', $1::text), 'test')`, name, "mrn://asset/table/postgresql/shop.public."+name)
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, name, id)
		require.NoError(t, err)
	}
	said := map[string]*asset.Replaced{"orders": {Newer: []string{"orders_v2"}}}
	var fails error
	svc := NewService(NewPostgresRepository(db), &fakeSources{sources: map[string]*Source{"shop": {ID: id, Name: "shop", PluginID: "postgresql", Config: map[string]any{}}}}, nil, nil, nil, nil, Options{
		Replaced: func(context.Context, auth.Principal, []string) (map[string]*asset.Replaced, error) {
			return said, fails
		},
	})
	listed := func() (ids []string, first *asset.Replaced) {
		tables, err := svc.ListSourceTables(t.Context(), nil, "shop", "", 0)
		require.NoError(t, err)
		for _, table := range tables {
			ids = append(ids, table.AssetID)
			if table.AssetID == "orders" {
				first = table.Replaced
			}
		}
		return ids, first
	}
	ids, replaced := listed()
	assert.Equal(t, []string{"orders_v2", "orders", "products"}, ids)
	assert.NotNil(t, replaced)
	fails = errors.New("down")
	ids, replaced = listed()
	assert.Equal(t, []string{"orders", "orders_v2", "products"}, ids)
	assert.Nil(t, replaced)
}
