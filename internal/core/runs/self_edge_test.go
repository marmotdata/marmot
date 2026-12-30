package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A table can have a foreign key to its own rows, such as an employee's manager. The plugin sends it as an edge from the table to itself, which the run leaves out without calling it a failure.
func TestProcessEntities_LeavesOutAnEdgeFromAnAssetToItself(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	self := LineageInput{Source: ordersMRN, Target: "mrn://table/postgresql/orders", Type: "FOREIGN_KEY"}

	for range 2 {
		response, runID := e.run(t, e.pipeline, "", docAssets, []LineageInput{self, ordersEdge}, nil)
		require.Len(t, response.Lineage, 1, "only the edge between two tables is reported")
		assert.Equal(t, customersMRN, response.Lineage[0].Source)
		assert.NotEqual(t, StatusFailed, response.Lineage[0].Status)

		entities, _, err := e.service.ListRunEntities(context.Background(), runID, "lineage", "", 10, 0)
		require.NoError(t, err)
		assert.Len(t, entities, 1)
		assert.False(t, e.edgeExists(t, ordersMRN, ordersMRN))
		assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
	}
}
