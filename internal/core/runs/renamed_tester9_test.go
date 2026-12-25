package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// This test is by someone who did not build the order of sources. It held a fault at 2d2d26e7e.

// A pipeline that is renamed, or deleted and made again under another name, writes as someone new, and what it wrote under the old name stays. It is the only one that still reads the table, so the page shows what it reads now and not what the old name last read.
func TestARenamedPipelineShowsWhatItReadsNow(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	reads := func(comment, columns string) []CreateAssetInput {
		in := warehouseTable(comment)
		in.Schema = map[string]any{"columns": columns}
		in.Metadata["owner"] = comment
		return []CreateAssetInput{in}
	}
	env.run(t, "warehouse", reads("old", `[{"name":"id"},{"name":"amount"}]`), nil)
	env.run(t, "warehouse-prod", reads("old", `[{"name":"id"},{"name":"amount"}]`), nil)
	env.run(t, "warehouse-prod", reads("new", `[{"name":"id"},{"name":"total"}]`), nil)

	now := env.find(t, warehouseOrders)
	assert.Contains(t, now.Schema["columns"], "total", "a column added since the pipeline was renamed")
	assert.NotContains(t, now.Schema["columns"], "amount", "a column dropped since the pipeline was renamed")
	assert.Equal(t, "new", *now.Description)
	assert.Equal(t, "new", now.Metadata["owner"])
}
