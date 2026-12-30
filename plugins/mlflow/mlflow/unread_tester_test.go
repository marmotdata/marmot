package mlflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTester_ARunThatCannotBeReadLosesNoDataset(t *testing.T) {
	require.NotNil(t, findAsset(discover(t, seeded(), nil), "Dataset", "customers"))
	f := seeded()
	delete(f.runs, churnRunID)
	result := discover(t, f, nil)
	kinds := map[string]bool{}
	for _, n := range result.NotRead {
		kinds[n.Type] = true
	}
	assert.True(t, findAsset(result, "Dataset", "customers") != nil || kinds["Dataset"], "the dataset is gone from the run and nothing says why")
}

func TestTester_ExperimentsRefused(t *testing.T) {
	f := seeded()
	f.experimentSearchFails = true
	result := discover(t, f, nil)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, "Experiment", result.NotRead[0].Type)
}
