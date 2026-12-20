package datahub

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each test pins the MRN the platform's native Marmot plugin gives the same object, so an import merges with that plugin's assets. The form each plugin uses is quoted from its source in mrn.go.

// ds builds a dataset ref from a DataHub dataset URN the way the importer does.
func ds(urn string, subTypes ...string) entityRef {
	platform, name, _, _ := datasetKey(urn)
	return entityRef{Kind: kindDataset, Platform: platform, Name: name, SubTypes: subTypes}
}

func mrnOf(e entityRef, zone string) string { return nativeTarget(e).mrn(zone) }

func TestMRNSnowflake(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/snowflake/analytics.public.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:snowflake,analytics.public.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/view/snowflake@prod/analytics.public.v", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:snowflake,ANALYTICS.PUBLIC.V,PROD)", "View"), "prod"))
	assert.Equal(t, "mrn://asset/database/snowflake/analytics", mrnOf(entityRef{Kind: kindContainer, Platform: "snowflake", SubTypes: []string{"Database"}, DisplayName: "ANALYTICS"}, ""))
	assert.Equal(t, "mrn://asset/schema/snowflake/analytics.public", mrnOf(entityRef{Kind: kindContainer, Platform: "snowflake", SubTypes: []string{"Schema"}, DisplayName: "PUBLIC", Containers: []string{"ANALYTICS"}}, ""))
}

func TestMRNBigQuery(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/bigquery/acme.sales.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:bigquery,acme.sales.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/externaltable/bigquery/acme.sales.ext", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:bigquery,acme.sales.ext,PROD)", "External Table"), ""))
	assert.Equal(t, "mrn://asset/dataset/bigquery/acme.sales", mrnOf(entityRef{Kind: kindContainer, Platform: "bigquery", SubTypes: []string{"Dataset"}, DisplayName: "sales", Containers: []string{"acme"}}, ""))
	// A project has no asset in plugins/bigquery.
	assert.Equal(t, "mrn://asset/project/datahub/bigquery.acme", mrnOf(entityRef{Kind: kindContainer, Platform: "bigquery", SubTypes: []string{"Project"}, DisplayName: "acme"}, ""))
}

func TestMRNPostgres(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/postgresql/shop.public.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:postgres,shop.public.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/view/postgresql/shop.public.v", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:postgres,shop.public.v,PROD)", "View"), ""))
	assert.Equal(t, "mrn://asset/database/postgresql/shop", mrnOf(entityRef{Kind: kindContainer, Platform: "postgres", SubTypes: []string{"Database"}, DisplayName: "shop"}, ""))
}

func TestMRNMySQL(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/mysql/shop.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:mysql,shop.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/database/mysql/shop", mrnOf(entityRef{Kind: kindContainer, Platform: "mysql", SubTypes: []string{"Database"}, DisplayName: "shop"}, ""))
}

func TestMRNRedshift(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/redshift/dev.public.sales", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:redshift,dev.public.sales,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/view/redshift/dev.public.v", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:redshift,dev.public.v,PROD)", "View"), ""))
	assert.Equal(t, "mrn://asset/database/redshift/dev", mrnOf(entityRef{Kind: kindContainer, Platform: "redshift", SubTypes: []string{"Database"}, DisplayName: "dev"}, ""))
}

func TestMRNDatabricksUnityCatalog(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/unity-catalog/main.sales.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:databricks,main.sales.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/view/unity-catalog/main.sales.v", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:databricks,main.sales.v,PROD)", "View"), ""))
	assert.Equal(t, "mrn://asset/catalog/unity-catalog/main", mrnOf(entityRef{Kind: kindContainer, Platform: "databricks", SubTypes: []string{"Catalog"}, DisplayName: "main"}, ""))
}

func TestMRNKafka(t *testing.T) {
	assert.Equal(t, "mrn://asset/topic/kafka/orders.v1", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:kafka,orders.v1,PROD)", "Topic"), ""))
	// A platform instance is a prefix of the name in the URN; it is not part of the topic.
	platform, name, _, _ := datasetKey("urn:li:dataset:(urn:li:dataPlatform:kafka,eu.orders.v1,PROD)")
	e := entityRef{Kind: kindDataset, Platform: platform, Name: stripInstance(name, instanceID("urn:li:dataPlatformInstance:(urn:li:dataPlatform:kafka,eu)"))}
	assert.Equal(t, "mrn://asset/topic/kafka/orders.v1", mrnOf(e, ""))
}

func TestMRNS3(t *testing.T) {
	assert.Equal(t, "mrn://asset/bucket/s3/landing", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:s3,landing/orders/2026,PROD)", "Folder"), ""))
	assert.Equal(t, "mrn://asset/bucket/s3/landing", mrnOf(entityRef{Kind: kindContainer, Platform: "s3", SubTypes: []string{"S3 bucket"}, DisplayName: "landing"}, ""))
	ot, ok := objectTarget(ds("urn:li:dataset:(urn:li:dataPlatform:s3,landing/orders/2026,PROD)"))
	assert.True(t, ok)
	assert.Equal(t, "mrn://asset/object/s3/landing.orders.2026", ot.mrn(""))
	_, ok = objectTarget(ds("urn:li:dataset:(urn:li:dataPlatform:s3,landing,PROD)"))
	assert.False(t, ok)
}

func TestMRNHive(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/hive/sales.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:hive,sales.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/view/hive/sales.v", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:hive,sales.v,PROD)", "View"), ""))
	assert.Equal(t, "mrn://asset/database/hive/sales", mrnOf(entityRef{Kind: kindContainer, Platform: "hive", SubTypes: []string{"Database"}, DisplayName: "sales"}, ""))
}

func TestMRNGlue(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/glue/sales.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:glue,sales.orders,PROD)", "Table"), ""))
	assert.Equal(t, "mrn://asset/database/glue/sales", mrnOf(entityRef{Kind: kindContainer, Platform: "glue", SubTypes: []string{"Database"}, DisplayName: "sales"}, ""))
	assert.Equal(t, "mrn://asset/job/glue/nightly", mrnOf(entityRef{Kind: kindDataFlow, Platform: "glue", Name: "nightly"}, ""))
}

func TestMRNLooker(t *testing.T) {
	assert.Equal(t, "mrn://asset/lookml-view/looker/shop.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:looker,shop.view.orders,PROD)", "View"), ""))
	assert.Equal(t, "mrn://asset/lookml-view/looker/shop.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:looker,shop.ecommerce.view.orders,PROD)", "View"), ""))
	assert.Equal(t, "mrn://asset/explore/looker/ecommerce.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:looker,ecommerce.explore.orders,PROD)", "Explore"), ""))
	assert.Equal(t, "mrn://asset/dashboard/looker/7", mrnOf(entityRef{Kind: kindDashboard, Platform: "looker", Name: "dashboards.7"}, ""))
	assert.Equal(t, "mrn://asset/chart/looker/7.42", mrnOf(entityRef{Kind: kindChart, Platform: "looker", Name: "dashboard_elements.42", Dashboard: "dashboards.7"}, ""))
	assert.Equal(t, "mrn://asset/look/looker/5", mrnOf(entityRef{Kind: kindChart, Platform: "looker", Name: "looks.5"}, ""))
	assert.Equal(t, "mrn://asset/lookml-project/looker/shop", mrnOf(entityRef{Kind: kindContainer, Platform: "looker", SubTypes: []string{"LookML Project"}, DisplayName: "shop"}, ""))
	// A tile on no known dashboard cannot be named the way plugins/looker names it.
	assert.Equal(t, `mrn://asset/chart/datahub/looker."dashboard_elements.42"`, mrnOf(entityRef{Kind: kindChart, Platform: "looker", Name: "dashboard_elements.42"}, ""))
}

func TestMRNTableau(t *testing.T) {
	assert.Equal(t, "mrn://asset/data-source/tableau/finance.revenue.orders", mrnOf(entityRef{Kind: kindDataset, Platform: "tableau", Name: "6f1e2a", DisplayName: "orders", Containers: []string{"finance", "revenue"}}, ""))
	assert.Equal(t, "mrn://asset/workbook/tableau/finance.revenue", mrnOf(entityRef{Kind: kindContainer, Platform: "tableau", SubTypes: []string{"Workbook"}, DisplayName: "revenue", Containers: []string{"finance"}}, ""))
	assert.Equal(t, "mrn://asset/dashboard/tableau/finance.revenue.overview", mrnOf(entityRef{Kind: kindDashboard, Platform: "tableau", Name: "a1", DisplayName: "overview", Containers: []string{"finance", "revenue"}}, ""))
	assert.Equal(t, "mrn://asset/chart/tableau/finance.revenue.by-region", mrnOf(entityRef{Kind: kindChart, Platform: "tableau", Name: "b2", DisplayName: "by region", Containers: []string{"finance", "revenue"}}, ""))
}

func TestMRNPowerBI(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/power-bi/0b1c.sales", mrnOf(entityRef{Kind: kindDataset, Platform: "powerbi", Name: "sales_model.sales", Properties: map[string]string{"datasetId": "0b1c"}}, ""))
	assert.Equal(t, "mrn://asset/dashboard/power-bi/d9", mrnOf(entityRef{Kind: kindDashboard, Platform: "powerbi", Name: "dashboards.d9"}, ""))
	assert.Equal(t, "mrn://asset/report/power-bi/r3", mrnOf(entityRef{Kind: kindDashboard, Platform: "powerbi", Name: "reports.r3"}, ""))
	assert.Equal(t, "mrn://asset/workspace/power-bi/w1", mrnOf(entityRef{Kind: kindContainer, Platform: "powerbi", SubTypes: []string{"Workspace"}, DisplayName: "Sales", Properties: map[string]string{"workspaceId": "w1"}}, ""))
	// Without the semantic model id the table cannot be named the way plugins/powerbi names it.
	assert.Equal(t, "mrn://asset/dataset/datahub/powerbi.sales_model.sales", mrnOf(entityRef{Kind: kindDataset, Platform: "powerbi", Name: "sales_model.sales"}, ""))
}

func TestMRNDBT(t *testing.T) {
	assert.Equal(t, "mrn://asset/model/dbt/analytics.public.customers", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:dbt,analytics.public.customers,PROD)", "Model"), ""))
	assert.Equal(t, "mrn://asset/source/dbt/raw.public.customers", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:dbt,raw.public.customers,PROD)", "Source"), ""))
}

func TestMRNAirflow(t *testing.T) {
	assert.Equal(t, "mrn://asset/pipeline/airflow@prod/load_orders", mrnOf(entityRef{Kind: kindDataFlow, Platform: "airflow", Name: "load_orders"}, "prod"))
	assert.Equal(t, "mrn://asset/task/airflow/load_orders.load", mrnOf(entityRef{Kind: kindDataJob, Platform: "airflow", Name: "load", Flow: "load_orders"}, ""))
}

func TestMRNUnknownPlatform(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/datahub/teradata.sales.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:teradata,sales.orders,DEV)", "Table"), ""))
	assert.Equal(t, "mrn://asset/dataset/datahub/teradata.sales.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:teradata,sales.orders,DEV)"), ""))
	assert.Equal(t, "mrn://asset/model/datahub/mlflow.churn", mrnOf(entityRef{Kind: kindMLModel, Platform: "mlflow", Name: "churn"}, ""))
	assert.Equal(t, "mrn://asset/task/datahub/dagster.daily.load", mrnOf(entityRef{Kind: kindDataJob, Platform: "dagster", Name: "load", Flow: "daily"}, ""))
	// A known platform with a name of the wrong shape falls back rather than guessing.
	assert.Equal(t, "mrn://asset/table/datahub/snowflake.orders", mrnOf(ds("urn:li:dataset:(urn:li:dataPlatform:snowflake,orders,PROD)", "Table"), ""))
}

func TestURNParts(t *testing.T) {
	typ, parts := urnParts("urn:li:dataJob:(urn:li:dataFlow:(airflow,load_orders,prod),load)")
	assert.Equal(t, "dataJob", typ)
	assert.Equal(t, []string{"urn:li:dataFlow:(airflow,load_orders,prod)", "load"}, parts)

	platform, name, env, ok := datasetKey("urn:li:dataset:(urn:li:dataPlatform:s3,my%2Cbucket/a,PROD)")
	assert.True(t, ok)
	assert.Equal(t, []string{"s3", "my,bucket/a", "PROD"}, []string{platform, name, env})

	_, _, _, ok = datasetKey("urn:li:chart:(looker,looks.5)")
	assert.False(t, ok)
}

func TestFieldName(t *testing.T) {
	assert.Equal(t, "order_id", fieldName("order_id"))
	assert.Equal(t, "address.city", fieldName("[version=2.0].[type=Order].[type=Address].address.[type=string].city"))
}
