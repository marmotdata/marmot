package telemetry

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCountConnectorNeverReportsACommunityPluginName(t *testing.T) {
	counts := map[string]int{}
	countConnector(counts, "postgresql", 3)
	countConnector(counts, "kelp-data/snowflake", 2)
	countConnector(counts, "someone/internal-billing", 1)
	countConnector(counts, "postgresql", 1)

	assert.Equal(t, map[string]int{"postgresql": 4, communityOther: 3}, counts)
	for name := range counts {
		assert.NotContains(t, name, "/")
	}
}
