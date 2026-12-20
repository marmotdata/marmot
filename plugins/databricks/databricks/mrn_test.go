package databricks

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The Unity Catalog objects this plugin finds must carry the MRNs plugins/unitycatalog gives the same objects, so a workspace scanned by both, in the same zone, yields one asset per object. The expected strings are the forms plugins/unitycatalog/unitycatalog/mrn_test.go pins.
func TestUnityCatalogMRNsMatchTheUnityCatalogPlugin(t *testing.T) {
	cfg := &Config{}
	d := newDiscovery(cfg, nil)
	assert.Equal(t, "mrn://asset/catalog/unity-catalog/unity", *d.catalogAsset(catalogInfo{Name: "unity"}, 0, 0).MRN)
	assert.Equal(t, "mrn://asset/table/unity-catalog/unity.default.numbers", *d.tableAsset(tableInfo{CatalogName: "unity", SchemaName: "default", Name: "numbers", TableType: "EXTERNAL"}).MRN)
	assert.Equal(t, "mrn://asset/view/unity-catalog/shop.sales.big_orders", *d.tableAsset(tableInfo{CatalogName: "shop", SchemaName: "sales", Name: "big_orders", TableType: "VIEW"}).MRN)
	assert.Equal(t, "mrn://asset/view/unity-catalog/shop.sales.daily", *d.tableAsset(tableInfo{CatalogName: "shop", SchemaName: "sales", Name: "daily", TableType: "MATERIALIZED_VIEW"}).MRN)
	assert.Equal(t, "mrn://asset/volume/unity-catalog/unity.default.txt_files", *d.volumeAsset(volumeInfo{CatalogName: "unity", SchemaName: "default", Name: "txt_files"}).MRN)
	assert.Equal(t, "mrn://asset/function/unity-catalog/unity.default.sum", *d.functionAsset(functionInfo{CatalogName: "unity", SchemaName: "default", Name: "sum"}).MRN)
	assert.Equal(t, "mrn://asset/model/unity-catalog/ml.models.churn", *d.modelAsset(registeredModelInfo{CatalogName: "ml", SchemaName: "models", Name: "churn"}, nil).MRN)

	zoned := &Config{}
	zoned.Zone = "prod-eu"
	d = newDiscovery(zoned, nil)
	assert.Equal(t, "mrn://asset/table/unity-catalog@prod-eu/shop.sales.orders", *d.tableAsset(tableInfo{CatalogName: "shop", SchemaName: "sales", Name: "orders"}).MRN)
}

func TestWorkspaceMRNs(t *testing.T) {
	d := newDiscovery(&Config{}, nil)
	assert.Equal(t, "mrn://asset/job/databricks/1001", d.workspaceMRN("Job", "1001"))
	assert.Equal(t, "mrn://asset/warehouse/databricks/4b9b953939869799", d.workspaceMRN("Warehouse", "4b9b953939869799"))
}

func TestStorageEdgeMRNsMatchTheStoragePlugins(t *testing.T) {
	assert.Equal(t, "mrn://asset/bucket/s3/marmot-lake", storageContainerMRN("s3://marmot-lake/tables/x"))
	assert.Equal(t, "mrn://asset/bucket/gcs/marmot-gcs-lake", storageContainerMRN("gs://marmot-gcs-lake/x"))
	assert.Equal(t, "mrn://asset/container/azureblob/lake", storageContainerMRN("abfss://lake@acct.dfs.core.windows.net/x"))
}
