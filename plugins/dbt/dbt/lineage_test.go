package dbt

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertLineageOnlyReferencesDiscoveredAssets is the guard for the bug
// class this plugin family kept reproducing: an edge naming an MRN the
// same run never emits is silently dropped by the server, so the lineage
// disappears instead of failing loudly.
func assertLineageOnlyReferencesDiscoveredAssets(t *testing.T, assets []pluginsdk.Asset, edges []pluginsdk.LineageEdge) {
	t.Helper()

	emitted := make(map[string]struct{}, len(assets))
	for _, a := range assets {
		if a.MRN != nil {
			emitted[*a.MRN] = struct{}{}
		}
	}

	for _, edge := range edges {
		assert.Contains(t, emitted, edge.Source,
			"lineage edge source %q has no asset behind it", edge.Source)
		assert.Contains(t, emitted, edge.Target,
			"lineage edge target %q has no asset behind it", edge.Target)
	}
}

// manifestWithModelOnSource builds the smallest project that exercises the
// model-depends-on-source path: one source table and one model reading it.
func manifestWithModelOnSource() *DBTManifest {
	return &DBTManifest{
		Metadata: ManifestMetadata{AdapterType: "postgres"},
		Nodes: map[string]ManifestNode{
			"model.shop.orders_summary": {
				UniqueID:     "model.shop.orders_summary",
				Name:         "orders_summary",
				ResourceType: "model",
				Database:     "analytics",
				Schema:       "marts",
				Materialized: "table",
				DependsOn:    NodeDependency{Nodes: []string{"source.shop.raw.orders"}},
			},
		},
		Sources: map[string]ManifestNode{
			"source.shop.raw.orders": {
				UniqueID:     "source.shop.raw.orders",
				Name:         "orders",
				ResourceType: "source",
				Database:     "analytics",
				Schema:       "raw",
			},
		},
	}
}

func sourceWith(manifest *DBTManifest, discoverSources bool) *Source {
	return &Source{
		manifest: manifest,
		config: &Config{
			ProjectName:     "shop",
			DiscoverModels:  true,
			DiscoverSources: discoverSources,
		},
	}
}

// With discover_sources on, the source table becomes an asset and the
// DEPENDS_ON edge has something to point at.
func TestModelLineage_SourceEdgeKeptWhenSourcesAreDiscovered(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)

	modelAssets, lineages := s.discoverModels(context.Background())
	sourceAssets := s.discoverSources()
	all := append(modelAssets, sourceAssets...)

	assertLineageOnlyReferencesDiscoveredAssets(t, all, lineages)

	var dependsOn int
	for _, e := range lineages {
		if e.Type == "DEPENDS_ON" {
			dependsOn++
			assert.Equal(t, "mrn://asset/table/postgresql/analytics.raw.orders", e.Source)
		}
	}
	assert.Equal(t, 1, dependsOn)
}

// With discover_sources off no source asset is ever created, so the edge
// must be dropped rather than left pointing at nothing.
func TestModelLineage_SourceEdgeDroppedWhenSourcesAreNotDiscovered(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), false)

	modelAssets, lineages := s.discoverModels(context.Background())

	assertLineageOnlyReferencesDiscoveredAssets(t, modelAssets, lineages)

	for _, e := range lineages {
		assert.NotEqual(t, "DEPENDS_ON", e.Type,
			"no source asset exists, so the dependency edge must be dropped")
	}
}

// The CREATES edge must point at the same MRN the model's own asset is given, so the edge is not silently dropped. It is also the MRN plugins/postgresql emits for the table, because the adapter uses the provider string and the database.schema.table path that plugin uses.
func TestModelLineage_CreatesEdgeMatchesTheModelsOwnAsset(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)

	modelAssets, lineages := s.discoverModels(context.Background())
	all := append(modelAssets, s.discoverSources()...)

	var creates []string
	for _, e := range lineages {
		if e.Type == "CREATES" {
			creates = append(creates, e.Target)
		}
	}
	require.Len(t, creates, 1)
	assert.Equal(t, "mrn://asset/table/postgresql/analytics.marts.orders_summary", creates[0])

	// The edge and the asset agree, which is the property that matters.
	assertLineageOnlyReferencesDiscoveredAssets(t, all, lineages)
}

func TestModelMRN_IsDatabaseSchemaAndName(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)

	assets, _ := s.discoverModels(context.Background())

	var model pluginsdk.Asset
	for _, a := range assets {
		if a.Type == "Model" {
			model = a
		}
	}
	require.NotNil(t, model.MRN)
	assert.Equal(t, "mrn://asset/model/dbt/analytics.marts.orders_summary", *model.MRN)
	assert.Equal(t, "orders_summary", *model.Name)
}

func TestModelMRN_SameModelNameInDifferentSchemasDiffers(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)

	assert.NotEqual(t, s.modelMRN("analytics", "marts", "orders"), s.modelMRN("analytics", "staging", "orders"))
}

func TestModelMRN_CarriesTheZone(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)
	s.config.Zone = "shop"

	assert.Equal(t, "mrn://asset/model/dbt@shop/analytics.marts.orders", s.modelMRN("analytics", "marts", "orders"))
}

func TestTargetZoneAppliesToWarehouseTablesButNotToModels(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)
	s.config.TargetZone = "prod-pg"

	modelAssets, lineages := s.discoverModels(context.Background())
	all := append(modelAssets, s.discoverSources()...)

	assertLineageOnlyReferencesDiscoveredAssets(t, all, lineages)
	for _, e := range lineages {
		switch e.Type {
		case "DEPENDS_ON":
			assert.Equal(t, "mrn://asset/table/postgresql@prod-pg/analytics.raw.orders", e.Source)
			assert.Equal(t, "mrn://asset/model/dbt/analytics.marts.orders_summary", e.Target)
		case "CREATES":
			assert.Equal(t, "mrn://asset/table/postgresql@prod-pg/analytics.marts.orders_summary", e.Target)
		}
	}
}

func TestWarehouseAssetsListTheirOldMRN(t *testing.T) {
	s := sourceWith(manifestWithModelOnSource(), true)

	for _, a := range s.discoverSources() {
		assert.Equal(t, []string{"mrn://asset/table/postgres/analytics.raw.orders"}, a.PreviousMRNs)
	}
}

func TestWarehousePath_MySQLDropsTheDatabase(t *testing.T) {
	assert.Equal(t, []string{"shop", "orders"}, warehousePath(GetAdapter("mysql"), "def", "shop", "orders"))
	assert.Equal(t, []string{"analytics", "marts", "orders"}, warehousePath(GetAdapter("postgres"), "analytics", "marts", "orders"))
}

// throughEphemerals is a project whose model reads two ephemeral models, one of which reads the other and both the same source and back, a loop dbt itself refuses.
func throughEphemerals() *DBTManifest {
	node := func(kind, schema, materialized string, reads ...string) ManifestNode {
		return ManifestNode{ResourceType: kind, Database: "wh", Schema: schema, Materialized: materialized, DependsOn: NodeDependency{Nodes: reads}}
	}
	nodes := map[string]ManifestNode{
		"model.shop.final":    node("model", "marts", "table", "model.shop.outer", "model.shop.inner"),
		"model.shop.outer":    node("model", "marts", "ephemeral", "model.shop.inner", "seed.shop.codes"),
		"model.shop.inner":    node("model", "marts", "ephemeral", "source.shop.raw.orders", "snapshot.shop.past", "model.shop.outer"),
		"seed.shop.codes":     node("seed", "seeds", ""),
		"snapshot.shop.past":  node("snapshot", "snap", "snapshot", "source.shop.raw.orders"),
		"snapshot.shop.where": node("snapshot", "", "snapshot"),
		"model.shop.lost":     node("model", "marts", "table", "snapshot.shop.where", "operation.shop.x"),
	}
	sources := map[string]ManifestNode{"source.shop.raw.orders": node("source", "raw", "")}
	for _, group := range []map[string]ManifestNode{nodes, sources} {
		for id, n := range group {
			n.UniqueID, n.Name = id, id[strings.LastIndex(id, ".")+1:]
			group[id] = n
		}
	}
	final := nodes["model.shop.final"]
	final.CompiledCode = `with __dbt__cte__inner as (
select o.id, p.amount as was from "wh"."raw"."orders" o join "wh"."snap"."past" p on p.id = o.id
), __dbt__cte__outer as (
select i.id, i.was, c.label from __dbt__cte__inner i join "wh"."seeds"."codes" c on c.id = i.id
) select id as order_id, was, label from __dbt__cte__outer`
	nodes["model.shop.final"] = final
	return &DBTManifest{Metadata: ManifestMetadata{AdapterType: "postgres"}, Nodes: nodes, Sources: sources}
}

func TestAModelDependsOnWhatItsEphemeralModelsRead(t *testing.T) {
	for _, sources := range []bool{true, false} {
		s := sourceWith(throughEphemerals(), sources)
		s.catalog = &DBTCatalog{
			Nodes: map[string]CatalogNode{
				"seed.shop.codes":    {Columns: map[string]CatalogColumn{"id": {Name: "id"}, "label": {Name: "label"}}},
				"snapshot.shop.past": {Columns: map[string]CatalogColumn{"id": {Name: "id"}, "amount": {Name: "amount", Type: "numeric"}}},
			},
			Sources: map[string]CatalogNode{"source.shop.raw.orders": {Columns: map[string]CatalogColumn{"id": {Name: "id"}}}},
		}
		assets, edges := s.discoverModels(context.Background())
		assets = append(assets, s.discoverSeeds()...)
		if sources {
			assets = append(assets, s.discoverSources()...)
		}
		assertLineageOnlyReferencesDiscoveredAssets(t, assets, edges)

		from := map[string]string{}
		for _, e := range edges {
			if e.Type != "DEPENDS_ON" || e.Target != "mrn://asset/model/dbt/wh.marts.final" {
				continue
			}
			assert.NotContains(t, from, e.Source, "each table once, however many ways lead to it")
			from[e.Source] = ""
			for _, c := range e.ColumnLineage {
				from[e.Source] += strings.Join(c.FromColumns, ",") + ">" + c.ToColumn
			}
		}
		const table = "mrn://asset/table/postgresql/wh."
		want := map[string]string{table + "seeds.codes": "label>label", table + "snap.past": "amount>was"}
		if sources {
			want[table+"raw.orders"] = "id>order_id"
		}
		assert.Equal(t, want, from)
	}
}

// Leaving out sources leaves out their edges, and not the columns that come from the tables that are catalogued.
func TestColumnsOfCataloguedTablesAreToldWithoutSources(t *testing.T) {
	manifest := manifestWithModelOnSource()
	manifest.Nodes["model.shop.customers"] = ManifestNode{UniqueID: "model.shop.customers", Name: "customers", ResourceType: "model", Database: "analytics", Schema: "marts", Materialized: "table"}
	reads := manifest.Nodes["model.shop.orders_summary"]
	reads.DependsOn.Nodes = append(reads.DependsOn.Nodes, "model.shop.customers")
	reads.CompiledCode = `select o.amount, c.name from "analytics"."raw"."orders" o join "analytics"."marts"."customers" c on c.id = o.customer_id`
	manifest.Nodes["model.shop.orders_summary"] = reads

	_, edges := sourceWith(manifest, false).discoverModels(context.Background())
	var columns []string
	for _, e := range edges {
		if e.Type == "DEPENDS_ON" {
			assert.Equal(t, "mrn://asset/table/postgresql/analytics.marts.customers", e.Source)
			for _, c := range e.ColumnLineage {
				columns = append(columns, strings.Join(c.FromColumns, ",")+">"+c.ToColumn)
			}
		}
	}
	assert.Equal(t, []string{"name>name"}, columns)
}

// A snapshot has no asset beside its table, so what it reads leads to the table itself.
func TestASnapshotDependsOnWhatItReads(t *testing.T) {
	manifest := throughEphemerals()
	past := manifest.Nodes["snapshot.shop.past"]
	past.DependsOn.Nodes = []string{"source.shop.raw.orders", "source.shop.raw.itself"}
	past.CompiledCode = `select * from "wh"."raw"."orders"`
	manifest.Nodes["snapshot.shop.past"] = past
	manifest.Sources["source.shop.raw.itself"] = ManifestNode{UniqueID: "source.shop.raw.itself", Name: "past", ResourceType: "source", Database: "wh", Schema: "snap"}
	s := sourceWith(manifest, true)
	s.catalog = &DBTCatalog{Sources: map[string]CatalogNode{"source.shop.raw.orders": {Columns: map[string]CatalogColumn{"id": {Name: "id"}, "amount": {Name: "amount"}}}}}

	_, edges := s.discoverModels(context.Background())
	var into []pluginsdk.LineageEdge
	for _, e := range edges {
		if e.Target == "mrn://asset/table/postgresql/wh.snap.past" {
			into = append(into, e)
		}
	}
	require.Len(t, into, 1, "a table does not depend on itself")
	assert.Equal(t, "mrn://asset/table/postgresql/wh.raw.orders", into[0].Source)
	assert.Equal(t, "DEPENDS_ON", into[0].Type)
	var columns []string
	for _, c := range into[0].ColumnLineage {
		columns = append(columns, strings.Join(c.FromColumns, ",")+">"+c.ToColumn)
	}
	assert.ElementsMatch(t, []string{"id>id", "amount>amount"}, columns)
}

func TestASnapshotIsTheWarehousesTable(t *testing.T) {
	s := sourceWith(throughEphemerals(), true)
	s.catalog = &DBTCatalog{Nodes: map[string]CatalogNode{"snapshot.shop.past": {Columns: map[string]CatalogColumn{"dbt_valid_to": {Name: "dbt_valid_to", Type: "timestamp"}}}}}
	assets, _ := s.discoverModels(context.Background())
	var snapshots []pluginsdk.Asset
	for _, a := range assets {
		if a.Metadata["resource_type"] == "snapshot" {
			snapshots = append(snapshots, a)
		}
	}
	require.Len(t, snapshots, 1, "one without a schema can't be placed")
	past := snapshots[0]
	assert.Equal(t, "mrn://asset/table/postgresql/wh.snap.past", *past.MRN)
	assert.Equal(t, "Table", past.Type)
	assert.Equal(t, []string{"dbt-snapshot"}, past.Tags)
	assert.NotContains(t, past.Metadata, "dbt_model")
	assert.Empty(t, past.PreviousMRNs, "no earlier release filed it, so it takes nothing over")
	assert.JSONEq(t, `[{"name":"dbt_valid_to","type":"timestamp"}]`, past.Schema["dbt"])
}
