package azuredatafactory

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkedService(t *testing.T, raw string) linkedServiceResource {
	t.Helper()
	var ls linkedServiceResource
	require.NoError(t, json.Unmarshal([]byte(raw), &ls))
	return ls
}

func dataset(t *testing.T, raw string) datasetResource {
	t.Helper()
	var ds datasetResource
	require.NoError(t, json.Unmarshal([]byte(raw), &ds))
	return ds
}

// One case per linked service type: each names the data the way that system's own Marmot plugin does.
func TestResolveDataset(t *testing.T) {
	for _, tc := range []struct {
		name, ls, ds string
		refParams    map[string]any
		zone         string
		want         string
	}{
		{
			name: "Azure SQL Database",
			ls:   `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"server":"sales.database.windows.net","database":"sales"}}}`,
			ds:   `{"properties":{"type":"AzureSqlTable","typeProperties":{"schema":"dbo","table":"Orders"}}}`,
			want: "mrn://asset/table/sql-server@host=sales.database.windows.net:1433/sales.dbo.orders",
		},
		{
			name: "Azure SQL Database through a connection string",
			ls:   `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"connectionString":"Server=tcp:sales.database.windows.net,1433;Database=sales;Encrypt=True;"}}}`,
			ds:   `{"properties":{"type":"AzureSqlTable","typeProperties":{"tableName":"[dbo].[orders]"}}}`,
			want: "mrn://asset/table/sql-server@host=sales.database.windows.net:1433/sales.dbo.orders",
		},
		{
			name: "SQL Server named instance",
			ls:   `{"properties":{"type":"SqlServer","typeProperties":{"connectionString":"Data Source=dw01\\SQLEXPRESS;Initial Catalog=dw"}}}`,
			ds:   `{"properties":{"type":"SqlServerTable","typeProperties":{"schema":"mart","table":"orders"}}}`,
			want: "mrn://asset/table/sql-server/dw.mart.orders",
		},
		{
			name: "Azure SQL Managed Instance",
			ls:   `{"properties":{"type":"AzureSqlMI","typeProperties":{"server":"mi.public.abc.database.windows.net,3342","database":"ops"}}}`,
			ds:   `{"properties":{"type":"AzureSqlMITable","typeProperties":{"schema":"dbo","table":"jobs"}}}`,
			want: "mrn://asset/table/sql-server@host=mi.public.abc.database.windows.net:3342/ops.dbo.jobs",
		},
		{
			name: "Azure Synapse dedicated SQL pool",
			ls:   `{"properties":{"type":"AzureSqlDW","typeProperties":{"server":"ws.sql.azuresynapse.net","database":"dwpool"}}}`,
			ds:   `{"properties":{"type":"AzureSqlDWTable","typeProperties":{"schema":"dbo","table":"fact_sales"}}}`,
			want: "mrn://asset/table/sql-server@host=ws.sql.azuresynapse.net:1433/dwpool.dbo.fact_sales",
		},
		{
			name: "Snowflake V2",
			ls:   `{"properties":{"type":"SnowflakeV2","typeProperties":{"accountIdentifier":"xy12345","database":"ANALYTICS"}}}`,
			ds:   `{"properties":{"type":"SnowflakeV2Table","typeProperties":{"schema":"RAW","table":"ORDERS"}}}`,
			want: "mrn://asset/table/snowflake/analytics.raw.orders",
		},
		{
			name: "Snowflake legacy connection string",
			ls:   `{"properties":{"type":"Snowflake","typeProperties":{"connectionString":"jdbc:snowflake://xy12345.snowflakecomputing.com/?user=adf&db=ANALYTICS&warehouse=WH"}}}`,
			ds:   `{"properties":{"type":"SnowflakeTable","typeProperties":{"schema":"RAW","table":"ORDERS"}}}`,
			want: "mrn://asset/table/snowflake/analytics.raw.orders",
		},
		{
			name: "Azure Databricks Delta Lake with a Unity Catalog catalog",
			ls:   `{"properties":{"type":"AzureDatabricksDeltaLake","typeProperties":{"domain":"https://adb-1.azuredatabricks.net"}}}`,
			ds:   `{"properties":{"type":"AzureDatabricksDeltaLakeDataset","typeProperties":{"database":"main.sales","table":"customers"}}}`,
			want: "mrn://asset/table/unity-catalog/main.sales.customers",
		},
		{
			name: "Azure Databricks Delta Lake in the Hive metastore",
			ls:   `{"properties":{"type":"AzureDatabricksDeltaLake","typeProperties":{"domain":"https://adb-1.azuredatabricks.net"}}}`,
			ds:   `{"properties":{"type":"AzureDatabricksDeltaLakeDataset","typeProperties":{"database":"sales","table":"customers"}}}`,
			want: "mrn://asset/table/unity-catalog/hive_metastore.sales.customers",
		},
		{
			name: "Azure Database for PostgreSQL",
			ls:   `{"properties":{"type":"AzurePostgreSql","typeProperties":{"server":"crm.postgres.database.azure.com","port":5432,"database":"crm"}}}`,
			ds:   `{"properties":{"type":"AzurePostgreSqlTable","typeProperties":{"schema":"public","table":"customers"}}}`,
			want: "mrn://asset/table/postgresql@host=crm.postgres.database.azure.com:5432/crm.public.customers",
		},
		{
			name: "PostgreSQL legacy connection string",
			ls:   `{"properties":{"type":"PostgreSql","typeProperties":{"connectionString":"host=pg.example.com;port=6432;database=crm;uid=adf"}}}`,
			ds:   `{"properties":{"type":"PostgreSqlTable","typeProperties":{"tableName":"public.customers"}}}`,
			want: "mrn://asset/table/postgresql@host=pg.example.com:6432/crm.public.customers",
		},
		{
			name: "PostgreSQL V2",
			ls:   `{"properties":{"type":"PostgreSqlV2","typeProperties":{"server":"pg.example.com","database":"crm"}}}`,
			ds:   `{"properties":{"type":"PostgreSqlV2Table","typeProperties":{"schema":"public","table":"customers"}}}`,
			want: "mrn://asset/table/postgresql@host=pg.example.com:5432/crm.public.customers",
		},
		{
			name: "Azure Database for MySQL",
			ls:   `{"properties":{"type":"AzureMySql","typeProperties":{"connectionString":"server=shop.mysql.database.azure.com;port=3306;database=shop;user=adf"}}}`,
			ds:   `{"properties":{"type":"AzureMySqlTable","typeProperties":{"table":"orders"}}}`,
			want: "mrn://asset/table/mysql@host=shop.mysql.database.azure.com:3306/shop.orders",
		},
		{
			name: "MySQL with the database in the table name",
			ls:   `{"properties":{"type":"MySql","typeProperties":{"server":"mysql.example.com","database":"shop"}}}`,
			ds:   `{"properties":{"type":"MySqlTable","typeProperties":{"tableName":"archive.orders"}}}`,
			want: "mrn://asset/table/mysql@host=mysql.example.com:3306/archive.orders",
		},
		{
			name: "Blob Storage file dataset",
			ls:   `{"properties":{"type":"AzureBlobStorage","typeProperties":{"serviceEndpoint":"https://landing.blob.core.windows.net/"}}}`,
			ds:   `{"properties":{"type":"Parquet","typeProperties":{"location":{"type":"AzureBlobStorageLocation","container":"raw","folderPath":"orders"}}}}`,
			want: "mrn://asset/container/azureblob@host=landing.blob.core.windows.net:443/raw",
		},
		{
			name: "legacy Blob Storage dataset on an account key connection string",
			ls:   `{"properties":{"type":"AzureStorage","typeProperties":{"connectionString":"DefaultEndpointsProtocol=https;AccountName=landing;AccountKey=abc=="}}}`,
			ds:   `{"properties":{"type":"AzureBlob","typeProperties":{"folderPath":"raw/orders","fileName":"orders.csv"}}}`,
			want: "mrn://asset/container/azureblob@host=landing.blob.core.windows.net:443/raw",
		},
		{
			name: "Data Lake Storage Gen2",
			ls:   `{"properties":{"type":"AzureBlobFS","typeProperties":{"url":"https://lake.dfs.core.windows.net"}}}`,
			ds:   `{"properties":{"type":"DelimitedText","typeProperties":{"location":{"type":"AzureBlobFSLocation","fileSystem":"bronze","folderPath":"orders"}}}}`,
			want: "mrn://asset/container/azureblob@host=lake.blob.core.windows.net:443/bronze",
		},
		{
			name: "Amazon S3",
			ls:   `{"properties":{"type":"AmazonS3","typeProperties":{"authenticationType":"AccessKey"}}}`,
			ds:   `{"properties":{"type":"Json","typeProperties":{"location":{"type":"AmazonS3Location","bucketName":"events","folderPath":"2026"}}}}`,
			want: "mrn://asset/bucket/s3/events",
		},
		{
			name: "Google Cloud Storage",
			ls:   `{"properties":{"type":"GoogleCloudStorage","typeProperties":{}}}`,
			ds:   `{"properties":{"type":"Avro","typeProperties":{"location":{"type":"GoogleCloudStorageLocation","bucketName":"exports"}}}}`,
			want: "mrn://asset/bucket/gcs/exports",
		},
		{
			name: "BigQuery",
			ls:   `{"properties":{"type":"GoogleBigQueryV2","typeProperties":{"projectId":"analytics-prod"}}}`,
			ds:   `{"properties":{"type":"GoogleBigQueryV2Object","typeProperties":{"dataset":"marts","table":"orders"}}}`,
			want: "mrn://asset/table/bigquery/analytics-prod.marts.orders",
		},
		{
			name:      "a parameterised table resolved from the reference",
			ls:        `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"server":"sales.database.windows.net","database":"sales"}}}`,
			ds:        `{"properties":{"type":"AzureSqlTable","parameters":{"t":{"type":"String","defaultValue":"orders"}},"typeProperties":{"schema":"dbo","table":{"type":"Expression","value":"@dataset().t"}}}}`,
			refParams: map[string]any{"T": "refunds"},
			want:      "mrn://asset/table/sql-server@host=sales.database.windows.net:1433/sales.dbo.refunds",
		},
		{
			name: "a parameterised table resolved from its default",
			ls:   `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"server":"sales.database.windows.net","database":"sales"}}}`,
			ds:   `{"properties":{"type":"AzureSqlTable","parameters":{"t":{"type":"String","defaultValue":"orders"}},"typeProperties":{"schema":"dbo","table":"@dataset().t"}}}`,
			want: "mrn://asset/table/sql-server@host=sales.database.windows.net:1433/sales.dbo.orders",
		},
		{
			name: "a zone mapping in place of the host hint",
			ls:   `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"server":"sales.database.windows.net","database":"sales"}}}`,
			ds:   `{"properties":{"type":"AzureSqlTable","typeProperties":{"schema":"dbo","table":"orders"}}}`,
			zone: "sql-prod",
			want: "mrn://asset/table/sql-server@sql-prod/sales.dbo.orders",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolveDataset(linkedService(t, tc.ls), dataset(t, tc.ds), tc.refParams)
			require.True(t, ok)
			assert.Equal(t, tc.want, targetMRN(got, tc.zone))
		})
	}
}

func TestResolveDatasetRefusesWhatItCannotName(t *testing.T) {
	for _, tc := range []struct{ name, ls, ds string }{
		{"a linked service type with no plugin", `{"properties":{"type":"RestService","typeProperties":{"url":"https://api.example.com"}}}`, `{"properties":{"type":"RestResource","typeProperties":{"relativeUrl":"/x"}}}`},
		{"a table only known at run time", `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"server":"s","database":"d"}}}`, `{"properties":{"type":"AzureSqlTable","typeProperties":{"schema":"dbo","table":{"type":"Expression","value":"@pipeline().parameters.table"}}}}`},
		{"a parameter with no default and no value", `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"server":"s","database":"d"}}}`, `{"properties":{"type":"AzureSqlTable","parameters":{"t":{"type":"String"}},"typeProperties":{"schema":"dbo","table":"@dataset().t"}}}`},
		{"a database behind a secure string", `{"properties":{"type":"AzureSqlDatabase","typeProperties":{"connectionString":{"type":"SecureString","value":"**********"}}}}`, `{"properties":{"type":"AzureSqlTable","typeProperties":{"schema":"dbo","table":"orders"}}}`},
		{"a linked service parameter", `{"properties":{"type":"SnowflakeV2","typeProperties":{"database":"@{linkedService().db}"}}}`, `{"properties":{"type":"SnowflakeV2Table","typeProperties":{"schema":"RAW","table":"ORDERS"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := resolveDataset(linkedService(t, tc.ls), dataset(t, tc.ds), nil)
			assert.False(t, ok)
		})
	}
}

func TestSplitNameAndLiteral(t *testing.T) {
	assert.Equal(t, []string{"my.schema", "orders"}, splitName(`[my.schema].[orders]`))
	assert.Equal(t, []string{"public", "Orders"}, splitName(`"public"."Orders"`))
	assert.Equal(t, "@home", literal("@@home"), "@@ escapes a literal @")
	assert.Empty(t, literal("@concat('a','b')"))
	assert.Equal(t, "5432", scalar(float64(5432)))
}
