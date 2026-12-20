package dataform

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// The bigquery plugin names a table s.config.AssetMRN(assetType, "BigQuery", project, dataset, table) (plugins/bigquery/bigquery/source.go tableMRN), and its mrn_test.go pins the results below. Dataform must produce exactly the same strings, so it enriches the BigQuery assets rather than duplicating them.
func TestTableMRNEqualsBigQuery(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/bigquery/proj.prod.orders", bigQueryTableMRN("Table", "", "proj", "prod", "orders"))
	assert.Equal(t, "mrn://asset/table/bigquery@eu/proj.prod.orders", bigQueryTableMRN("Table", "eu", "proj", "prod", "orders"))

	// And it is built the same way the bigquery plugin builds it, for every type BigQuery reports for what Dataform builds.
	for _, assetType := range []string{"Table", "View"} {
		bq := pluginsdk.BaseConfig{Zone: "eu"}
		assert.Equal(t, bq.AssetMRN(assetType, "BigQuery", "proj", "prod", "orders"), bigQueryTableMRN(assetType, "eu", "proj", "prod", "orders"))
	}
}

func TestBigQueryAssetType(t *testing.T) {
	for relationType, want := range map[string]string{
		"TABLE":             "Table",
		"INCREMENTAL_TABLE": "Table",
		"MATERIALIZED_VIEW": "Table",
		"VIEW":              "View",
		"OPERATIONS":        "Table",
	} {
		assert.Equal(t, want, bigQueryAssetType(relationType), relationType)
	}
}

func TestParseBigQueryFQN(t *testing.T) {
	for fqn, want := range map[string][3]string{
		"bigquery:proj.ds.tbl":             {"proj", "ds", "tbl"},
		"bigquery:example.com:proj.ds.tbl": {"example.com:proj", "ds", "tbl"},
	} {
		p, d, tb, ok := parseBigQueryFQN(fqn)
		assert.True(t, ok, fqn)
		assert.Equal(t, want, [3]string{p, d, tb})
	}
	for _, fqn := range []string{"gcs:bucket.path", "bigquery:ds.tbl", "bigquery:proj..tbl", "bigquery:proj.ds.tbl$20240101", "bigquery:.ds.tbl"} {
		_, _, _, ok := parseBigQueryFQN(fqn)
		assert.False(t, ok, fqn)
	}
	assert.Equal(t, "bigquery:proj.ds.tbl", bigQueryFQN(target{Database: "proj", Schema: "ds", Name: "tbl"}))
}
