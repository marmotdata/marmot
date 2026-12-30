package trino

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinksNotReadNameEveryAssetThatHadThem(t *testing.T) {
	table, view := "mrn://table", "mrn://view"
	assets := []pluginsdk.Asset{{MRN: &table, Type: "Table"}, {MRN: &view, Type: "View"}, {Type: "View"}}
	assert.Equal(t, []pluginsdk.NotRead{{Under: view, Reason: "The views of the database shop could not be read, so the links they give stay as they were."}}, linksNotRead(assets, "View", "views of the database shop"))
	assert.Empty(t, linksNotRead(nil, "View", "views"))
}

func TestViewsWhoseSQLCannotBeReadAreNamed(t *testing.T) {
	s := &Source{}
	result, err := s.Discover(t.Context(), cluster(t, map[string][][]any{
		"SELECT 1":                           {{"1"}},
		"system.metadata.catalogs":           {{"lake", "hive"}},
		`"lake".information_schema.schemata`: {{"sales"}},
		`"lake".information_schema.tables WHERE table_schema = 'sales'`: {{"orders", "BASE TABLE"}, {"recent", "VIEW"}},
	}))
	require.NoError(t, err)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, "The views of the schema lake.sales could not be read, so the links they give stay as they were.", result.NotRead[0].Reason)
	assert.Contains(t, result.NotRead[0].Under, "lake.sales.recent")
}
