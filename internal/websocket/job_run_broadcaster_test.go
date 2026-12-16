package websocket

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/runs"
)

// Every ingestion viewer subscribes to the same channel, so its events carry the run as a viewer may see it, and managers read the full error over the REST API.
func TestJobRunToMap_SendsTheErrorAsAViewerMaySeeIt(t *testing.T) {
	msg := "Plugin discovery failed: connecting to warehouse as etl_reader: dial tcp 192.0.2.10:5432: i/o timeout"
	run := &runs.JobRun{ID: "run-1", Status: "failed", ErrorMessage: &msg, Log: &msg, Config: map[string]interface{}{"host": "192.0.2.10", "user": "etl_reader", "database": "warehouse"}}

	payload := jobRunToMap(run)

	for _, field := range []string{"error_message", "log"} {
		text, _ := payload[field].(string)
		assert.Contains(t, text, "i/o timeout", field)
		for _, hidden := range []string{"192.0.2.10", "5432", "etl_reader", "warehouse"} {
			assert.NotContains(t, text, hidden, field)
		}
	}
	assert.NotContains(t, payload, "config")
	assert.Equal(t, msg, *run.ErrorMessage, "the caller's run is left as it was")
}
