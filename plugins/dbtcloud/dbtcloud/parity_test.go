package dbtcloud

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// normalAsset drops what is allowed to differ between two runs of either plugin: the sync time.
func normalAsset(a pluginsdk.Asset) string {
	for i := range a.Sources {
		a.Sources[i].LastSyncAt = time.Time{}
	}
	data, _ := json.Marshal(a)
	return string(data)
}

func normalEdge(e pluginsdk.LineageEdge) string {
	sort.Slice(e.ColumnLineage, func(i, j int) bool { return e.ColumnLineage[i].ToColumn < e.ColumnLineage[j].ToColumn })
	data, _ := json.Marshal(e)
	return string(data)
}

// dbtObjects keeps the assets and edges plugins/dbt would make, leaving out dbt Cloud's own projects, environments and jobs.
func dbtObjects(t *testing.T, result *pluginsdk.DiscoveryResult) (map[string]string, []string) {
	t.Helper()
	assets := map[string]string{}
	for _, a := range result.Assets {
		if a.Providers[0] == provider {
			continue
		}
		require.NotContains(t, assets, *a.MRN, "a run takes one asset for each MRN")
		assets[*a.MRN] = normalAsset(a)
	}
	var edges []string
	for _, e := range result.Lineage {
		if e.Type == "CONTAINS" || e.Type == "PRODUCES" {
			continue
		}
		edges = append(edges, normalEdge(e))
	}
	sort.Strings(edges)
	return assets, edges
}

// TestParityWithDBTPlugin builds plugins/dbt from this repository and runs it over the same artifacts this plugin reads from dbt Cloud, with matching settings, and requires identical assets (MRNs, previous MRNs, names, types, providers, descriptions, tags, metadata, schemas and queries) and identical lineage, column lineage included. It is what keeps artifacts.go in step with plugins/dbt/dbt/source.go. include_facts is off, since this plugin leaves out what the project's tests, metrics, exposures and owners say.
func TestParityWithDBTPlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("builds plugins/dbt")
	}
	dbtBin := plugintest.Build(t, filepath.Join("..", "..", "dbt"))

	type parityCase struct {
		name, dir, adapter             string
		runResults, sources, noCatalog bool
	}
	cases := []parityCase{
		{name: "shop", dir: "testdata/shop", runResults: true, sources: true},
		{name: "column lineage", dir: "testdata/column_lineage", sources: true},
		{name: "without sources", dir: "testdata/shop", runResults: true},
		// What dbt itself wrote for a project built in PostgreSQL.
		{name: "dbt's own project", dir: "../../dbt/dbt/testdata/facts", runResults: true, sources: true},
		{name: "a project with history", dir: "../../dbt/dbt/testdata/history", runResults: true, sources: true},
		{name: "a project with history, without sources", dir: "../../dbt/dbt/testdata/history", runResults: true},
		{name: "relations without a catalog", dir: "testdata/relations", sources: true, noCatalog: true},
		{name: "relations without sources", dir: "testdata/relations"},
		{name: "relations of an unknown warehouse", dir: "testdata/relations", adapter: "nobodys", sources: true},
	}
	// testdata/relations has every kind of source, model, seed and snapshot, and each warehouse names and types them in its own way.
	for _, adapter := range slices.Sorted(maps.Keys(adapterRegistry)) {
		cases = append(cases, parityCase{name: "relations of " + adapter, dir: "testdata/relations", adapter: adapter, sources: true})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newShopCloud(t)
			f.artifacts = map[string][]byte{}
			// Only the docs job runs, so its artifacts are the ones read.
			f.runs = f.runs[:1]
			target := t.TempDir()
			serve := func(name string) {
				data, err := os.ReadFile(filepath.Join(tc.dir, name))
				require.NoError(t, err)
				if tc.adapter != "" && name == "manifest.json" {
					from := []byte(`"adapter_type": "postgres"`)
					require.Contains(t, string(data), string(from))
					data = bytes.Replace(data, from, []byte(`"adapter_type": "`+tc.adapter+`"`), 1)
				}
				require.NoError(t, os.WriteFile(filepath.Join(target, name), data, 0o600))
				f.artifacts["5001/"+name] = data
			}
			serve("manifest.json")
			if !tc.noCatalog {
				serve("catalog.json")
			}
			if tc.runResults {
				serve("run_results.json")
			}

			want, err := dbtBin.Discover(ctx, pluginsdk.RawConfig{
				"target_path": target, "project_name": "shop", "environment": "Production",
				"include_manifest": true, "include_catalog": !tc.noCatalog, "include_run_results": tc.runResults, "include_facts": false,
				"discover_models": true, "discover_sources": tc.sources,
				"zone": "analytics", "target_zone": "prod-pg", "tags": []string{"parity"},
			})
			require.NoError(t, err)

			var s Source
			got, err := s.Discover(ctx, f.config(map[string]any{
				"include_catalog": !tc.noCatalog, "include_run_results": tc.runResults,
				"discover_models": true, "discover_sources": tc.sources, "discover_jobs": false,
				"zone": "analytics", "target_zone": "prod-pg", "tags": []string{"parity"},
			}))
			require.NoError(t, err)

			wantAssets, wantEdges := dbtObjects(t, want)
			gotAssets, gotEdges := dbtObjects(t, got)
			require.NotEmpty(t, wantAssets)
			assert.Equal(t, wantAssets, gotAssets)
			assert.Equal(t, wantEdges, gotEdges)
		})
	}
}
