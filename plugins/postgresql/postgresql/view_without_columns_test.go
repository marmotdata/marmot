package postgresql

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A view's links must not depend on whether the columns of what it reads are among the assets, which they are not when reading them failed.
func TestAViewKeepsItsLinksWithoutColumns(t *testing.T) {
	const schema = "marmot_test_no_columns"
	conn, raw, db := testDB(t, schema)
	_, err := conn.Exec(t.Context(), `SET search_path = `+schema+`; CREATE TABLE orders (id int, customer int); CREATE TABLE customers (id int, name text);
		CREATE VIEW recent AS SELECT id FROM orders; CREATE VIEW named AS SELECT o.id, c.name FROM orders o JOIN customers c ON c.id = o.customer`)
	require.NoError(t, err)

	links := func(columns bool) map[[2]string][]pluginsdk.ColumnEdge {
		raw["include_columns"] = columns
		s := &Source{}
		result, err := s.Discover(t.Context(), raw)
		require.NoError(t, err)
		found := map[[2]string][]pluginsdk.ColumnEdge{}
		for _, e := range result.Lineage {
			if e.Type == "DEPENDS_ON" && strings.HasPrefix(e.Target, assetMRN(s.config, "View", db, schema, "")) {
				found[[2]string{e.Source, e.Target}] = e.ColumnLineage
			}
		}
		return found
	}
	want := links(true)
	require.Len(t, want, 3)
	assert.Equal(t, want, links(false))
}
