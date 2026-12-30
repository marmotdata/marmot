package cmd

import (
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// What a run names by its MRN alone is closed, and neither a line nor a count shows how much that is.
func TestIngestDoesNotShowWhatIsClosed(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = w
	summary := &Summary{}
	processAssetResults([]AssetResult{
		{Type: "Repository", Provider: "GitHub", MRN: "mrn://asset/repository/github/secret", Status: statusSkipped},
		{Type: "Repository", Provider: "GitHub", MRN: "mrn://asset/repository/github/hidden", Status: statusSkipped},
		{Name: "orders", Type: "Table", Provider: "Snowflake", MRN: "mrn://asset/table/snowflake/orders", Status: statusSkipped},
	}, &plugin.RunSummary{}, summary)
	printSummary(summary)
	os.Stdout = stdout
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(out), "orders")
	assert.Contains(t, string(out), "1 skipped")
	assert.NotContains(t, string(out), "Repository")
	assert.NotContains(t, string(out), "3 skipped")
}
