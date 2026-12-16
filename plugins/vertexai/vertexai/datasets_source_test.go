package vertexai

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Google's SDK writes a tabular or time series dataset's BigQuery source as inputConfig.bigquerySource.uri, one string (google-cloud-aiplatform datasets/_datasources.py).
func TestDatasetSources_ReadsTheBigQuerySourceGoogleWrites(t *testing.T) {
	input := datasetSources(map[string]any{
		"inputConfig": map[string]any{
			"bigquerySource": map[string]any{"uri": "bq://acme.analytics.events"},
		},
	})

	assert.Equal(t, []string{"bq://acme.analytics.events"}, input.bigQueryURIs)
	assert.Empty(t, input.gcsURIs)
}

// Google's SDK writes a Cloud Storage source as inputConfig.gcsSource.uri, a list of URIs.
func TestDatasetSources_ReadsTheCloudStorageSourceGoogleWrites(t *testing.T) {
	input := datasetSources(map[string]any{
		"inputConfig": map[string]any{
			"gcsSource": map[string]any{"uri": []any{"gs://acme-data/train.csv", "gs://acme-data/test.csv"}},
		},
	})

	assert.Equal(t, []string{"gs://acme-data/train.csv", "gs://acme-data/test.csv"}, input.gcsURIs)
	assert.Empty(t, input.bigQueryURIs)
}
