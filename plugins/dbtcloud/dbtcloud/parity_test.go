package dbtcloud

import (
	"context"
	"encoding/json"
	"path/filepath"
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
func dbtObjects(result *pluginsdk.DiscoveryResult) (map[string]string, []string) {
	assets := map[string]string{}
	for _, a := range result.Assets {
		if a.Providers[0] == provider {
			continue
		}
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

// TestParityWithDBTPlugin builds plugins/dbt from this repository and runs it over the same artifacts this plugin reads from dbt Cloud, with matching settings, and requires identical assets (MRNs, previous MRNs, names, types, providers, descriptions, tags, metadata, schemas and queries) and identical lineage, column lineage included. It is what keeps artifacts.go in step with plugins/dbt/dbt/source.go.
func TestParityWithDBTPlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("builds plugins/dbt")
	}
	dbtBin := plugintest.Build(t, filepath.Join("..", "..", "dbt"))

	for _, tc := range []struct {
		name       string
		dir        string
		runResults bool
		sources    bool
	}{
		{name: "shop", dir: "shop", runResults: true, sources: true},
		{name: "column lineage", dir: "column_lineage", sources: true},
		{name: "without sources", dir: "shop", runResults: true, sources: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := filepath.Abs(filepath.Join("testdata", tc.dir))
			require.NoError(t, err)
			ctx := context.Background()

			want, err := dbtBin.Discover(ctx, pluginsdk.RawConfig{
				"target_path": dir, "project_name": "shop", "environment": "Production",
				"include_manifest": true, "include_catalog": true, "include_run_results": tc.runResults,
				"discover_models": true, "discover_sources": tc.sources,
				"zone": "analytics", "target_zone": "prod-pg", "tags": []string{"parity"},
			})
			require.NoError(t, err)

			f := newShopCloud(t)
			f.artifacts = map[string][]byte{
				"5001/manifest.json": readTestdata(t, tc.dir+"/manifest.json"),
				"5001/catalog.json":  readTestdata(t, tc.dir+"/catalog.json"),
			}
			if tc.runResults {
				f.artifacts["5001/run_results.json"] = readTestdata(t, tc.dir+"/run_results.json")
			}
			// Only the docs job runs, so its artifacts are the ones read.
			f.runs = f.runs[:1]
			var s Source
			got, err := s.Discover(ctx, f.config(map[string]any{
				"include_catalog": true, "include_run_results": tc.runResults,
				"discover_models": true, "discover_sources": tc.sources, "discover_jobs": false,
				"zone": "analytics", "target_zone": "prod-pg", "tags": []string{"parity"},
			}))
			require.NoError(t, err)

			wantAssets, wantEdges := dbtObjects(want)
			gotAssets, gotEdges := dbtObjects(got)
			require.NotEmpty(t, wantAssets)
			assert.Equal(t, wantAssets, gotAssets)
			assert.Equal(t, wantEdges, gotEdges)
		})
	}
}
