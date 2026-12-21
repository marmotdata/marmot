package ga4

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The dataset a BigQuery link exports to is named the way plugins/bigquery names a dataset. Its e2e expectation is the reference: every Dataset there must come out of bigQueryDatasetMRN unchanged, zone included.
func TestBigQueryDatasetMRNMatchesTheBigQueryPlugin(t *testing.T) {
	raw, err := os.ReadFile("../../../test/e2e/plugins/bigquery/expected.json")
	require.NoError(t, err)
	var expected struct {
		Assets []struct {
			MRN      string         `json:"mrn"`
			Type     string         `json:"type"`
			Metadata map[string]any `json:"metadata"`
		} `json:"assets"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.ReplaceAll(string(raw), "${ZONE}", "warehouse")), &expected))
	checked := 0
	for _, a := range expected.Assets {
		if a.Type != "Dataset" {
			continue
		}
		project, _ := a.Metadata["project_id"].(string)
		dataset, _ := a.Metadata["dataset_id"].(string)
		require.NotEmpty(t, project)
		require.NotEmpty(t, dataset)
		assert.Equal(t, a.MRN, bigQueryDatasetMRN(project, dataset, "warehouse"))
		checked++
	}
	require.NotZero(t, checked, "bigquery's expected.json has no Dataset to compare with")
}

func TestExportDatasetMRN(t *testing.T) {
	assert.Equal(t, "analytics_2001", exportDataset("2001"))
	assert.Equal(t, "mrn://asset/dataset/bigquery/kelp-analytics.analytics_2001", bigQueryDatasetMRN("kelp-analytics", exportDataset("2001"), ""))
	assert.Equal(t, "mrn://asset/dataset/bigquery@eu/kelp-analytics.analytics_2001", bigQueryDatasetMRN("kelp-analytics", exportDataset("2001"), "eu"))
}
