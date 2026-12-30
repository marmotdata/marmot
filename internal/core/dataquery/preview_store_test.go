package dataquery

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// An asset is previewed only through sources that answer queries, and the table list can be narrowed to that one asset.
func TestPreviewAssetLookups(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db)

	schedule := func(name string, queryable bool) string {
		var id string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ($1, 'duckdb', '{}', '', true, $2) RETURNING id`,
			name, queryable).Scan(&id))
		return id
	}
	asset := func(id, name, schema string) {
		_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, 'Table', '{DuckDB}', jsonb_build_object('schema', $4::text, 'table_name', $5::text), 'test')`,
			id, name, "mrn://table/duckdb/"+schema+"."+name, schema, name)
		require.NoError(t, err)
	}
	link := func(assetID, scheduleID string) {
		_, err := db.Exec(ctx, `INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, assetID, scheduleID)
		require.NoError(t, err)
	}

	served := schedule("local-duckdb", true)
	catalogOnly := schedule("nightly-duckdb", false)
	asset("a-orders", "orders", "sales")
	asset("a-customers", "customers", "sales")
	link("a-orders", served)
	link("a-customers", served)
	link("a-orders", catalogOnly)

	names, err := repo.QueryableSourcesForAsset(ctx, "a-orders")
	require.NoError(t, err)
	assert.Equal(t, []string{"local-duckdb"}, names, "a pipeline that does not answer queries is never offered")

	names, err = repo.QueryableSourcesForAsset(ctx, "a-unlinked")
	require.NoError(t, err)
	assert.Empty(t, names)

	tables, meta, err := repo.ListSourceTables(ctx, SourceTablesFilter{SourceID: served, AssetID: "a-orders", Limit: 10})
	require.NoError(t, err)
	require.Len(t, tables, 1)
	assert.Equal(t, "orders", tables[0].Name)
	assert.Equal(t, "SELECT *\nFROM sales.orders\nLIMIT 10", sourceTableLocators["duckdb"].statement(meta[tables[0].MRN], tables[0].Name))
}

// A source whose config names no query database lists the tables of the database its queries run in.
func TestSourceTablesFollowTheOnlyDatabase(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	var id string
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('shop', 'postgresql', '{"host": "db"}', '', true, true) RETURNING id`).Scan(&id))
	add := func(assetID, database, name string) {
		_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, 'Table', '{PostgreSQL}', jsonb_build_object('database', $4::text, 'schema', 'public', 'table_name', $2::text), 'test')`,
			assetID, name, "mrn://asset/table/postgresql/"+database+".public."+name, database)
		require.NoError(t, err)
		_, err = db.Exec(ctx, `INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, assetID, id)
		require.NoError(t, err)
	}
	sources := &fakeSources{sources: map[string]*Source{"shop": {ID: id, Name: "shop", PluginID: "postgresql", Config: map[string]any{"host": "db"}}}}
	svc := NewService(NewPostgresRepository(db), sources, nil, nil, nil, nil, Options{})
	listed := func() []string {
		tables, err := svc.ListSourceTables(ctx, nil, "shop", "", 0)
		require.NoError(t, err)
		names := []string{}
		for _, table := range tables {
			names = append(names, table.Name)
		}
		return names
	}

	add("a-orders", "shop", "orders")
	assert.Equal(t, []string{"orders"}, listed())
	add("a-invoices", "billing", "invoices")
	assert.Equal(t, []string{"invoices", "orders"}, listed(), "a query runs in the database its tables are in, so those of both can be read")
	add("a-jobs", "postgres", "jobs")
	add("a-orders2", "postgres", "orders")
	tables, err := svc.ListSourceTables(ctx, nil, "shop", "orders", 0)
	require.NoError(t, err)
	require.Len(t, tables, 2)
	assert.Equal(t, []string{"postgres", "shop"}, []string{tables[0].Database, tables[1].Database}, "the one a name alone reads goes first")
	assert.True(t, tables[0].Bare && !tables[1].Bare)
	assert.Equal(t, "SELECT *\nFROM shop.public.orders\nLIMIT 10", tables[1].SampleStatement)
	_, err = db.Exec(ctx, `DELETE FROM assets WHERE id = 'a-orders2'`)
	require.NoError(t, err)

	closed := NewService(NewPostgresRepository(db), sources, nil, nil, nil, nil, Options{Sight: closedTo{"a-invoices": true}})
	tables, err = closed.ListSourceTables(ctx, fakePrincipal{admin: true}, "shop", "", 0)
	require.NoError(t, err)
	require.Len(t, tables, 2)
	assert.Equal(t, []string{"jobs", "orders"}, []string{tables[0].Name, tables[1].Name}, "a table that may not be viewed is not listed")

	sources.sources["shop"].CheckTables = true
	checked, _, err := svc.(Checks).TablesToCheck(ctx, "shop") //nolint:forcetypeassert // the test is of this
	require.NoError(t, err)
	var from []string
	for _, c := range checked {
		from = append(from, c.Database+" "+c.From)
	}
	assert.ElementsMatch(t, []string{"billing public.invoices", "postgres public.jobs", "shop public.orders"}, from, "Marmot learns from every database, whichever people's queries run in, and doesn't depend on the login's search path")
	may, err := svc.(interface {
		MayCheck(ctx context.Context, source, assetID string) (bool, error)
	}).MayCheck(ctx, "shop", "a-orders")
	require.NoError(t, err)
	assert.True(t, may)

	for i := range 30 {
		add(fmt.Sprintf("a-big%d", i), "billing", fmt.Sprintf("big%d", i))
	}
	checked, _, err = svc.(Checks).TablesToCheck(ctx, "shop") //nolint:forcetypeassert // the test is of this
	require.NoError(t, err)
	require.Len(t, checked, 33)
	assert.ElementsMatch(t, []string{"billing", "postgres", "shop"}, []string{checked[0].Database, checked[1].Database, checked[2].Database}, "a database with many tables keeps no other waiting")

	sources.sources["shop"].Config["query_database"] = "shop"
	assert.Equal(t, []string{"orders"}, listed(), "settings that name a database mean that one alone")
	checked, _, err = svc.(Checks).TablesToCheck(ctx, "shop") //nolint:forcetypeassert // the test is of this
	require.NoError(t, err)
	require.Len(t, checked, 1, "the settings say which")
	assert.Equal(t, "public.orders", checked[0].From)
	assert.Empty(t, checked[0].Database)
}

// The table a query reads by a name alone goes first and is marked, however many others have that name, and a name with a wrong letter finds those spelt like it.
func TestSourceTablesByName(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	sources := &fakeSources{sources: map[string]*Source{}}
	svc := NewService(NewPostgresRepository(db), sources, nil, nil, nil, nil, Options{})
	source := func(plugin string, config map[string]any, tables ...[2]string) {
		var id string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ($1::text, $1::text, '{}', '', true, true) RETURNING id`, plugin).Scan(&id))
		sources.sources[plugin] = &Source{ID: id, Name: plugin, PluginID: plugin, Config: config}
		for _, at := range tables {
			assetID := plugin + "." + at[0] + "." + at[1]
			_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, 'Table', '{x}', jsonb_build_object('database', CASE WHEN $4 = 'clickhouse' THEN $5::text ELSE 'shop' END, 'schema', CASE WHEN $4 <> 'clickhouse' THEN $5::text END, 'table_name', $2::text, 'catalog', 'c'), 'test')`,
				assetID, at[1], "mrn://asset/table/"+plugin+"/"+at[0]+"."+at[1], plugin, at[0])
			require.NoError(t, err)
			_, err = db.Exec(ctx, `INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, assetID, id)
			require.NoError(t, err)
		}
	}
	find := func(source, name string) (ids []string, bare string) {
		tables, err := svc.ListSourceTables(ctx, nil, source, name, 10)
		require.NoError(t, err)
		for _, table := range tables {
			ids = append(ids, table.AssetID)
			if table.Bare {
				bare += table.AssetID
			}
		}
		return ids, bare
	}
	var many [][2]string
	for _, tenant := range "abcdefghijklm" {
		many = append(many, [2]string{"a_" + string(tenant), "orders"}, [2]string{"a_" + string(tenant), "all_orders"})
	}
	source("postgresql", map[string]any{"query_database": "shop", "user": "reader"}, append(many, [2]string{"public", "orders"})...)
	ids, bare := find("postgresql", "Orders")
	assert.Equal(t, "postgresql.public.orders", ids[0])
	assert.Equal(t, "postgresql.public.orders", bare)
	assert.NotContains(t, ids, "postgresql.a_a.all_orders", "one of that very name goes first")
	ids, _ = find("postgresql", "orderz")
	assert.Contains(t, ids, "postgresql.a_a.orders")
	assert.Len(t, ids, maxAlike)
	alike, err := svc.ListSourceTables(ctx, nil, "postgresql", "orderz", 2)
	require.NoError(t, err)
	require.Len(t, alike, 2)
	assert.True(t, alike[0].Alike && alike[1].Alike)
	real, err := svc.ListSourceTables(ctx, nil, "postgresql", "order", 2)
	require.NoError(t, err)
	require.Len(t, real, 2)
	assert.False(t, real[0].Alike || real[1].Alike)
	ids, _ = find("postgresql", "invoices")
	assert.Empty(t, ids)

	source("timescale", map[string]any{"database": "shop", "user": "sales"}, [2]string{"public", "orders"}, [2]string{"sales", "orders"}, [2]string{"public", "customers"})
	_, bare = find("timescale", "orders")
	assert.Equal(t, "timescale.sales.orders", bare, "the login's own schema goes before public")
	_, bare = find("timescale", "customers")
	assert.Equal(t, "timescale.public.customers", bare)
	sources.sources["timescale"].Config = nil
	_, bare = find("timescale", "orders")
	assert.Empty(t, bare, "a source that runs elsewhere does not say")

	source("clickhouse", map[string]any{"database": "west"}, [2]string{"east", "events"}, [2]string{"west", "events"})
	_, bare = find("clickhouse", "events")
	assert.Equal(t, "clickhouse.west.events", bare)
	source("trino", map[string]any{"host": "x"}, [2]string{"east", "events"}, [2]string{"west", "events"})
	_, bare = find("trino", "events")
	assert.Empty(t, bare)
}
