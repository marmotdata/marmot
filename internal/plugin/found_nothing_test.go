package plugin

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

func TestFoundNothing(t *testing.T) {
	database := pluginsdk.Meta{
		AssetSchemas: []pluginsdk.AssetSchema{{DisplayName: "Database"}, {DisplayName: "Table"}},
		ConfigSpec:   []pluginsdk.ConfigField{{Name: "include_tables", Type: pluginsdk.FieldTypeBool, Default: true}, {Name: "include_system", Type: pluginsdk.FieldTypeBool, Default: false}},
	}
	redis := pluginsdk.Meta{AssetSchemas: []pluginsdk.AssetSchema{{DisplayName: "Database"}}}
	found := func(kindsAndNames ...[2]string) *DiscoveryResult {
		r := &DiscoveryResult{}
		for _, a := range kindsAndNames {
			r.Assets = append(r.Assets, asset.Asset{Type: a[0], Name: &a[1]})
		}
		return r
	}
	const nothing = "Marmot found nothing to catalog: check that the pipeline points at the right place and that its login may list what is there, unless the source is empty."
	unread := found()
	unread.NotRead = []NotRead{{Type: "Table", Reason: "The tables could not be listed."}}
	for name, c := range map[string]struct {
		meta    pluginsdk.Meta
		config  RawPluginConfig
		result  *DiscoveryResult
		leftOut int
		want    string
	}{
		"nothing at all":                          {meta: database, result: found(), want: nothing},
		"nothing at all, with a filter":           {meta: database, config: RawPluginConfig{"filter": map[string]any{"include": []any{"^sales"}}}, result: found(), want: "Marmot found nothing to catalog: check that the pipeline points at the right place, that its filter leaves something in and that its login may list what is there, unless the source is empty."},
		"the filter leaves out everything":        {meta: database, result: found(), leftOut: 12, want: "The pipeline's filter leaves out every asset Marmot found (12): check its patterns."},
		"a database with nothing in it":           {meta: database, result: found([2]string{"Database", "shop"}), want: "Marmot found the database shop, but nothing inside: check that the login may list what is there, unless it is empty."},
		"several holders":                         {meta: database, result: found([2]string{"Database", "shop"}, [2]string{"Schema", "public"}, [2]string{"Schema", "crm"}), want: "Marmot found the database shop and 2 more like it, but nothing inside: check that the login may list what is there, unless they are empty."},
		"the filter leaves out what is inside":    {meta: database, result: found([2]string{"Database", "shop"}), leftOut: 3, want: "Marmot found the database shop, and the pipeline's filter leaves out all the rest (3): check its patterns."},
		"off by default says nothing by itself":   {meta: database, config: RawPluginConfig{"include_system": false}, result: found([2]string{"Database", "shop"}), want: "Marmot found the database shop, but nothing inside: check that the login may list what is there, unless it is empty."},
		"what is inside is switched off":          {meta: database, config: RawPluginConfig{"include_tables": false}, result: found([2]string{"Database", "shop"})},
		"a table":                                 {meta: database, result: found([2]string{"Database", "shop"}, [2]string{"Table", "orders"})},
		"a plugin that catalogs databases alone":  {meta: redis, result: found([2]string{"Database", "db0"})},
		"the plugin named what it could not read": {meta: database, result: unread},
		"glossary terms alone":                    {meta: database, result: &DiscoveryResult{GlossaryTerms: []GlossaryTerm{{Name: "Order"}}}},
		"links alone":                             {meta: database, result: &DiscoveryResult{Lineage: []lineage.LineageEdge{{Source: "a", Target: "b"}}}},
		"no result":                               {meta: database},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, c.want, FoundNothing(c.meta, c.config, c.result, c.leftOut))
		})
	}
}
