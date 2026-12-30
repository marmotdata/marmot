package bigquery

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// datasets.list leaves out, without an error, the datasets the account may not read. An account that lost its roles sees an empty project, which has to reach Marmot as a run with nothing in it, as that is what makes Marmot keep everything.
func TestTester_AnAccountThatMayReadNoDatasetSendsNothing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"bigquery#datasetList"}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("BIGQUERY_EMULATOR_HOST", server.URL)
	result, err := discoverProject(t.Context())
	if err == nil {
		assert.Empty(t, result.Assets, "a project asset on its own would make the run look read")
	}
}
