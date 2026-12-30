package dbt

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testdata/history is part of what dbt wrote for a project whose snapshots had grown a second row for some ids. Its two run_results.json are those of the dbt build that found that out and of the dbt docs generate after it.
const (
	shopTable = "mrn://asset/table/postgresql/shop."
	shopView  = "mrn://asset/view/postgresql/shop."
	shopModel = "mrn://asset/model/dbt/shop."
)

func TestASnapshotsKeyNeedsAPassedTest(t *testing.T) {
	built, documented := "testdata/history", t.TempDir()
	require.NoError(t, os.CopyFS(documented, os.DirFS(built)))
	require.NoError(t, os.Rename(filepath.Join(documented, "docs_generate_run_results.json"), filepath.Join(documented, "run_results.json")))
	noResults := t.TempDir()
	require.NoError(t, os.CopyFS(noResults, os.DirFS(built)))
	require.NoError(t, os.Remove(filepath.Join(noResults, "run_results.json")))

	const day = "2026-12-30"
	for name, c := range map[string]struct {
		dir               string
		customers, orders any
		model             any
	}{
		"dbt build":         {built, []any{key(day, "dbt_scd_id")}, []any{key(day, "order_id", "dbt_valid_from")}, []any{key(day, "customer_id")}},
		"dbt docs generate": {documented, nil, nil, []any{key("", "customer_id")}},
		"no results":        {noResults, nil, nil, []any{key("", "customer_id")}},
	} {
		t.Run(name, func(t *testing.T) {
			got := discover(t, c.dir, nil)
			assert.Equal(t, c.customers, got[shopTable+"dbt.snap_customers"]["unique_keys"], "two rows have one id")
			assert.Equal(t, c.orders, got[shopTable+"snapshots.snap_orders"]["unique_keys"], "two rows have one order_id")
			assert.Equal(t, c.model, got[shopTable+"dbt_marts.dim_customers"]["unique_keys"])
			var joins []string
			for _, k := range got[shopTable+"dbt_marts.orders"]["foreign_keys"].([]any) {
				joins = append(joins, k.(map[string]any)["referenced_table"].(string))
			}
			assert.Equal(t, []string{"dbt.snap_customers"}, joins, "an order has many rows in its history, so it points to none")
		})
	}
}

func TestLineageThroughHistory(t *testing.T) {
	same := func(columns ...string) []string {
		for i, c := range columns {
			columns[i] = c + ">" + c
		}
		return columns
	}
	for _, sources := range []bool{true, false} {
		result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"target_path": "testdata/history", "project_name": "shop", "discover_sources": sources})
		require.NoError(t, err)
		assertLineageOnlyReferencesDiscoveredAssets(t, result.Assets, result.Lineage)
		got := map[string]map[string][]string{}
		for _, e := range result.Lineage {
			if e.Type != "DEPENDS_ON" {
				continue
			}
			if got[e.Target] == nil {
				got[e.Target] = map[string][]string{}
			}
			assert.NotContains(t, got[e.Target], e.Source)
			columns := []string{}
			for _, c := range e.ColumnLineage {
				columns = append(columns, strings.Join(c.FromColumns, "+")+">"+c.ToColumn)
			}
			slices.Sort(columns)
			got[e.Target][e.Source] = columns
		}

		history := shopTable + "snapshots.snap_orders"
		assert.Equal(t, map[string][]string{history: same("dbt_valid_to", "order_id")}, got[shopModel+"dbt_marts.fct_hist_source"], "a source can name a snapshot")
		union := map[string][]string{history: {}}
		incremental := map[string][]string(nil)
		if sources {
			union[shopTable+"raw.customers"], union[shopView+"raw.v_active"] = []string{}, []string{}
			incremental = map[string][]string{shopTable + "raw.orders": append(same("amount"), "id>order_id", "updated_at>updated_at")}
		}
		assert.Equal(t, incremental, got[shopModel+"dbt_marts.fct_incremental"], "it reads its own table for the rows it has")
		assert.Equal(t, union, got[shopModel+"dbt_marts.fct_union"], "the PostgreSQL reader passes over the branches that read an ephemeral model")
	}
}

// A union is told of when each branch can be read, and a WITH query without a union as before.
func TestColumnsOfAUnion(t *testing.T) {
	const orders, customers = `"analytics"."raw"."orders"`, `"analytics"."marts"."customers"`
	for name, c := range map[string]struct {
		sql  string
		want []string
	}{
		"plain branches":        {"select id, name from " + customers + " union all select id, amount from " + orders, []string{"id>id", "name>name", "id>id", "amount>name"}},
		"a branch reads a WITH": {"with c as (select id, name from " + customers + ") select id, name from c union all select id, amount from " + orders + ";\n-- end", nil},
		"no union":              {"with c as (select id, name from " + customers + ") select id, name from c -- no union", []string{"id>id", "name>name"}},
		"a time zone is no WITH": {"-- times are timestamp with time zone as told\nselect id, name from " + customers + " union all select id, amount from " + orders,
			[]string{"id>id", "name>name", "id>id", "amount>name"}},
	} {
		t.Run(name, func(t *testing.T) {
			manifest := manifestWithModelOnSource()
			manifest.Nodes["model.shop.customers"] = ManifestNode{UniqueID: "model.shop.customers", Name: "customers", ResourceType: "model", Database: "analytics", Schema: "marts", Materialized: "table"}
			reads := manifest.Nodes["model.shop.orders_summary"]
			reads.DependsOn.Nodes = append(reads.DependsOn.Nodes, "model.shop.customers")
			reads.CompiledCode = c.sql
			manifest.Nodes["model.shop.orders_summary"] = reads
			s := sourceWith(manifest, true)
			s.catalog = &DBTCatalog{
				Nodes:   map[string]CatalogNode{"model.shop.customers": {Columns: map[string]CatalogColumn{"id": {Name: "id"}, "name": {Name: "name"}}}},
				Sources: map[string]CatalogNode{"source.shop.raw.orders": {Columns: map[string]CatalogColumn{"id": {Name: "id"}, "amount": {Name: "amount"}}}},
			}
			_, edges := s.discoverModels(context.Background())
			var got []string
			for _, e := range edges {
				for _, l := range e.ColumnLineage {
					got = append(got, strings.Join(l.FromColumns, "+")+">"+l.ToColumn)
				}
			}
			assert.ElementsMatch(t, c.want, got)
		})
	}
}
