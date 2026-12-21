package atlan

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestPlace_LandsOnTheNativePluginsMRNs checks, for every type and connector with a native Marmot plugin, that the Atlan asset lands on the MRN that plugin gives the same object, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z.
func TestPlace_LandsOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name, typeName, qn, objectName string
		want                           string
	}{
		// test/e2e/plugins/snowflake/expected.json: mrn://asset/table/snowflake@${ZONE}/analytics.raw.orders
		{"snowflake table", "Table", "default/snowflake/1700000000/ANALYTICS/RAW/ORDERS", "ORDERS", "mrn://asset/table/snowflake@z/analytics.raw.orders"},
		{"snowflake table from a reference", "Table", "default/snowflake/1700000000/ANALYTICS/RAW/ORDERS", "", "mrn://asset/table/snowflake@z/analytics.raw.orders"},
		{"snowflake view", "View", "default/snowflake/1700000000/ANALYTICS/MART/ORDER_SUMMARY", "", "mrn://asset/view/snowflake@z/analytics.mart.order_summary"},
		{"snowflake materialised view", "MaterialisedView", "default/snowflake/1700000000/ANALYTICS/MART/DAILY", "", "mrn://asset/view/snowflake@z/analytics.mart.daily"},
		{"snowflake schema", "Schema", "default/snowflake/1700000000/ANALYTICS/RAW", "", "mrn://asset/schema/snowflake@z/analytics.raw"},
		{"snowflake database", "Database", "default/snowflake/1700000000/ANALYTICS", "", "mrn://asset/database/snowflake@z/analytics"},
		// test/e2e/plugins/databricks/expected.json: Unity Catalog names
		{"databricks table", "Table", "default/databricks/1700000001/shop/sales/orders", "", "mrn://asset/table/unity-catalog@z/shop.sales.orders"},
		{"databricks catalog", "Database", "default/databricks/1700000001/shop", "", "mrn://asset/catalog/unity-catalog@z/shop"},
		// test/e2e/plugins/redshift/expected.json
		{"redshift table", "Table", "default/redshift/1700000002/analytics/public/orders", "", "mrn://asset/table/redshift@z/analytics.public.orders"},
		{"redshift database", "Database", "default/redshift/1700000002/analytics", "", "mrn://asset/database/redshift@z/analytics"},
		// test/e2e/plugins/postgresql/expected.json
		{"postgres table", "Table", "default/postgres/1700000003/pgshop/inventory/bins", "", "mrn://asset/table/postgresql@z/pgshop.inventory.bins"},
		{"postgres database", "Database", "default/postgres/1700000003/pgshop", "", "mrn://asset/database/postgresql@z/pgshop"},
		// test/e2e/plugins/bigquery/expected.json: the dataset is Atlan's schema
		{"bigquery table", "Table", "default/bigquery/1700000004/e2e-project/sales/orders", "", "mrn://asset/table/bigquery@z/e2e-project.sales.orders"},
		{"bigquery dataset", "Schema", "default/bigquery/1700000004/e2e-project/sales", "", "mrn://asset/dataset/bigquery@z/e2e-project.sales"},
		// test/e2e/plugins/mssql/expected.json
		{"sql server table", "Table", "default/mssql/1700000005/shop/sales/orders", "", "mrn://asset/table/sql-server@z/shop.sales.orders"},
		// test/e2e/plugins/kafka/expected.json
		{"kafka topic", "KafkaTopic", "default/kafka/1700000006/topic/payments.v1", "payments.v1", "mrn://asset/topic/kafka@z/payments.v1"},
		{"kafka topic from a reference", "KafkaTopic", "default/kafka/1700000006/topic/orders", "", "mrn://asset/topic/kafka@z/orders"},
		// test/e2e/plugins/s3/expected.json
		{"s3 bucket", "S3Bucket", "default/s3/1700000007/arn:aws:s3:::e2e-landing", "e2e-landing", "mrn://asset/bucket/s3@z/e2e-landing"},
		{"s3 bucket from its ARN", "S3Bucket", "default/s3/1700000007/arn:aws:s3:::e2e-logs", "", "mrn://asset/bucket/s3@z/e2e-logs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := place(tc.typeName, tc.qn, tc.objectName)
			assert.True(t, p.native)
			assert.Equal(t, tc.want, p.mrn.WithZone("z").String())
			assert.NotEmpty(t, p.connection)
		})
	}
}

// What has no native plugin, or does not parse, stays under Atlan, named by its type and qualified name.
func TestPlace_FallsBackToAtlansOwnNaming(t *testing.T) {
	cases := []struct {
		name, typeName, qn string
		want               string
	}{
		{"connection", "Connection", "default/snowflake/1700000000", "mrn://asset/connection/atlan/default-snowflake-1700000000"},
		{"dbt model", "DbtModel", "default/dbt/1700000010/account/1/project/2/model/shop.stg_orders", "mrn://asset/model/atlan/default-dbt-1700000010-account-1-project-2-model-shop.stg_orders"},
		{"process", "Process", "default/dbt/1700000010/process/abc", "mrn://asset/process/atlan/default-dbt-1700000010-process-abc"},
		{"looker dashboard", "LookerDashboard", "default/looker/1700000011/dashboard/7", "mrn://asset/dashboard/atlan/default-looker-1700000011-dashboard-7"},
		{"power bi report", "PowerBIReport", "default/powerbi/1700000012/workspace/w/report/r", "mrn://asset/report/atlan/default-powerbi-1700000012-workspace-w-report-r"},
		{"table of a connector without a native mapping", "Table", "default/mysql/1700000013/def/shop/orders", "mrn://asset/table/atlan/default-mysql-1700000013-def-shop-orders"},
		{"bigquery project", "Database", "default/bigquery/1700000004/e2e-project", "mrn://asset/database/atlan/default-bigquery-1700000004-e2e-project"},
		{"postgres schema", "Schema", "default/postgres/1700000003/pgshop/inventory", "mrn://asset/schema/atlan/default-postgres-1700000003-pgshop-inventory"},
		{"snowflake table with a short name", "Table", "default/snowflake/1700000000/ANALYTICS/ORDERS", "mrn://asset/table/atlan/default-snowflake-1700000000-analytics-orders"},
		{"unparseable name", "Table", "orders", "mrn://asset/table/atlan/orders"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := place(tc.typeName, tc.qn, "")
			assert.False(t, p.native)
			assert.Equal(t, tc.want, p.mrn.String())
		})
	}
}

func TestAssetTypeOf(t *testing.T) {
	for in, want := range map[string]string{
		"DbtModel": "Model", "LookerDashboard": "Dashboard", "PowerBIReport": "Report", "TableauWorkbook": "Workbook",
		"MaterialisedView": "View", "S3Bucket": "Bucket", "Table": "Table", "Process": "Process", "SnowflakeDB": "DB", "custom": "Custom", "": "Asset",
	} {
		assert.Equal(t, want, assetTypeOf(in), in)
	}
}
