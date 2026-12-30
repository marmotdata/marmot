package trino

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The SQL of a view says nothing of a table whose columns are not known, so the tables are named and Marmot keeps the links they had.
func TestTablesWhoseColumnsCannotBeReadAreNamed(t *testing.T) {
	answers := map[string][][]any{
		"SELECT 1":                           {{"1"}},
		"system.metadata.catalogs":           {{"lake", "hive"}},
		`"lake".information_schema.schemata`: {{"sales"}},
		`"lake".information_schema.tables`:   {{"orders", "BASE TABLE"}, {"recent", "VIEW"}},
		`"lake".information_schema.views`:    {{"recent", "SELECT id FROM orders"}},
	}
	discover := func() *pluginsdk.DiscoveryResult {
		config := cluster(t, answers)
		config["include_columns"] = true
		result, err := (&Source{}).Discover(t.Context(), config)
		require.NoError(t, err)
		return result
	}
	reason := "The columns of the schema lake.sales could not be read, so the links they give stay as they were."
	assert.Equal(t, []pluginsdk.NotRead{{Under: "mrn://asset/table/trino/lake.sales.orders", Reason: reason}, {Under: "mrn://asset/view/trino/lake.sales.recent", Reason: reason}}, discover().NotRead)

	delete(answers, `"lake".information_schema.views`)
	answers[`"lake".information_schema.tables`] = [][]any{{"orders", "BASE TABLE"}}
	assert.Empty(t, discover().NotRead, "without views no link is lost")
}
