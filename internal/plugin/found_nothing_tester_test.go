package plugin

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

// realMeta gives a core plugin's asset types as its released Meta names them.
func realMeta(t *testing.T, id string, spec ...pluginsdk.ConfigField) pluginsdk.Meta {
	t.Helper()
	raw, err := os.ReadFile("install/core_plugins.json")
	require.NoError(t, err)
	var pins struct {
		Plugins map[string]struct {
			Summary struct {
				Category string   `json:"category"`
				Catalogs []string `json:"catalogs"`
			} `json:"summary"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(raw, &pins))
	require.Contains(t, pins.Plugins, id)
	meta := pluginsdk.Meta{ID: id, Category: pins.Plugins[id].Summary.Category, ConfigSpec: spec}
	for _, c := range pins.Plugins[id].Summary.Catalogs {
		meta.AssetSchemas = append(meta.AssetSchemas, pluginsdk.AssetSchema{DisplayName: c})
	}
	return meta
}

func sent(typesAndNames ...string) *DiscoveryResult {
	r := &DiscoveryResult{}
	kind := ""
	for i, v := range typesAndNames {
		if i%2 == 0 {
			kind = v
			continue
		}
		m := "mrn://asset/" + strings.ToLower(kind) + "/x/" + v
		r.Assets = append(r.Assets, asset.Asset{Type: kind, Name: &v, MRN: &m})
	}
	return r
}

func onByDefault(name string) pluginsdk.ConfigField {
	return pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypeBool, Default: true}
}

// A healthy run that read everything there is must not be told to check its login.
func TestTesterHealthyRunsGetNoSentence(t *testing.T) {
	for name, c := range map[string]struct {
		id     string
		config RawPluginConfig
		result *DiscoveryResult
	}{
		// include_database_rows is off by default, so a shared database never has anything "inside".
		"notion, databases shared alone": {id: "notion", result: sent("Database", "Roadmap", "Database", "Customers")},
		// A Realtime Database is JSON the plugin never looks into.
		"firebase, a realtime database alone": {id: "firebase", result: sent("Database", "rtdb/shop-default")},
		// The filter in the plugin's README: narrow Iglu Central to your own vendor.
		"iglu, the README's filter": {id: "iglu", config: RawPluginConfig{"filter": map[string]any{"include": []any{`^com\.acme/`}}}, result: sent("Vendor", "com.acme", "Schema", "com.acme/checkout", "Schema", "com.acme/refund")},
		// include_closed_issues is off by default.
		"jira, every issue closed": {id: "atlassian", result: sent("Project", "Migration 2025")},
		"redis":                    {id: "redis", result: sent("Database", "db0")},
	} {
		t.Run(name, func(t *testing.T) {
			leftOut := FilterDiscoveryResult(c.result, c.config)
			assert.Empty(t, FoundNothing(realMeta(t, c.id), c.config, c.result, leftOut))
		})
	}
}

// A login that sees the containers and nothing in them is the case the sentence is for.
func TestTesterSpeaksWhenTheLoginSeesOnlyContainers(t *testing.T) {
	for name, c := range map[string]struct {
		meta   pluginsdk.Meta
		config RawPluginConfig
		result *DiscoveryResult
	}{
		"clickhouse without TLS":         {realMeta(t, "clickhouse", onByDefault("secure"), onByDefault("include_columns")), RawPluginConfig{"secure": false}, sent("Database", "shop")},
		"postgres without metrics":       {realMeta(t, "postgresql", onByDefault("enable_metrics")), RawPluginConfig{"enable_metrics": false}, sent("Database", "shop")},
		"bigquery, a dataset":            {realMeta(t, "bigquery"), nil, sent("Dataset", "sales")},
		"snowflake, with its warehouse":  {realMeta(t, "snowflake"), nil, sent("Database", "SHOP", "Schema", "PUBLIC", "Warehouse", "COMPUTE_WH")},
		"couchbase, a bucket":            {realMeta(t, "couchbase"), nil, sent("Bucket", "orders")},
		"athena, with its workgroup":     {realMeta(t, "athena"), nil, sent("Catalog", "AwsDataCatalog", "Database", "sales", "Work Group", "primary")},
		"clickhouse with TLS (baseline)": {realMeta(t, "clickhouse", onByDefault("secure")), nil, sent("Database", "shop")},
	} {
		t.Run(name, func(t *testing.T) {
			assert.NotEmpty(t, FoundNothing(c.meta, c.config, c.result, 0))
		})
	}
}

func TestTesterOtherResults(t *testing.T) {
	meta := realMeta(t, "postgresql")
	t.Run("run history or statistics alone", func(t *testing.T) {
		assert.Empty(t, FoundNothing(meta, nil, &DiscoveryResult{RunHistory: []AssetRunHistory{{}}}, 0))
		assert.Empty(t, FoundNothing(meta, nil, &DiscoveryResult{Statistics: []Statistic{{}}}, 0))
	})
	t.Run("zone bindings alone are not something to catalog", func(t *testing.T) {
		assert.NotEmpty(t, FoundNothing(meta, nil, &DiscoveryResult{ZoneBindings: []asset.ZoneBinding{{}}}, 0))
	})
	t.Run("the filter takes every asset and terms are left", func(t *testing.T) {
		r := sent("Table", "orders")
		r.GlossaryTerms = []GlossaryTerm{{Name: "Order"}}
		config := RawPluginConfig{"filter": map[string]any{"exclude": []any{".*"}}}
		got := FoundNothing(meta, config, r, FilterDiscoveryResult(r, config))
		assert.NotContains(t, got, "everything", "the glossary terms were cataloged")
	})
	t.Run("a holder with glossary terms or links to elsewhere", func(t *testing.T) {
		r := sent("Database", "shop")
		r.GlossaryTerms = []GlossaryTerm{{Name: "Order"}}
		r.Lineage = []lineage.LineageEdge{{Source: "a", Target: "b"}}
		t.Log(FoundNothing(meta, nil, r, 0))
	})
	t.Run("a long or odd name stays short and on one line", func(t *testing.T) {
		got := FoundNothing(meta, nil, sent("Database", strings.Repeat("x", 5000)+"\nDROP"), 0)
		assert.Less(t, len(got), 500)
		assert.NotContains(t, got, "\n")
	})
	t.Run("an empty name", func(t *testing.T) {
		assert.NotContains(t, FoundNothing(meta, nil, sent("Database", ""), 0), "database ,")
	})
}
