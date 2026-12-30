package bigquery

import (
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Marmot gives each statement it runs by itself a limit of its own, which goes to BigQuery with the job and needs no other client.
func TestEachStatementCarriesItsOwnLimit(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodPost, "/projects/p/jobs", http.StatusOK, `{"jobReference":{"projectId":"p","jobId":"dry"},"configuration":{"query":{}},"status":{"state":"DONE"},"statistics":{"totalBytesProcessed":"7","query":{"statementType":"SELECT","totalBytesProcessed":"7"}}}`)
	f.on(http.MethodPost, "/projects/p/queries", http.StatusOK, queryResponse("count1", []string{"n"}, map[string]string{"n": "INTEGER"}, [][]any{{"7"}}))
	s := &Source{}
	for _, limit := range []int{10 << 20, 20 << 20} {
		config := pluginsdk.RawConfig{"max_bytes_billed": limit}
		for k, v := range previewConfig {
			if k != "max_bytes_billed" {
				config[k] = v
			}
		}
		require.NoError(t, s.ExecuteQuery(t.Context(), config, pluginsdk.QueryRequest{Statement: "SELECT count(*) AS n FROM sales.orders", Identity: "marmot"}, func(pluginsdk.QueryResultChunk) error { return nil }))
	}
	var limits []string
	for _, c := range f.calls(http.MethodPost, "/projects/p/queries") {
		var req struct {
			MaximumBytes string `json:"maximumBytesBilled"`
		}
		require.NoError(t, json.Unmarshal(c.body, &req))
		limits = append(limits, req.MaximumBytes)
	}
	assert.Equal(t, []string{"10485760", "20971520"}, limits)
	assert.Len(t, s.query.clients, 1)
}
