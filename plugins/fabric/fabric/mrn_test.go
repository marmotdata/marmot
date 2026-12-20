package fabric

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOneLakeTable(t *testing.T) {
	cases := []struct {
		path, schema, table string
		ok                  bool
	}{
		{"Tables/orders", "dbo", "orders", true},
		{"/Tables/sales/orders/", "sales", "orders", true},
		{"tables/orders", "dbo", "orders", true},
		{"Files/orders", "", "", false},
		{"Tables", "", "", false},
		{"Tables/a/b/c", "", "", false},
	}
	for _, c := range cases {
		s, tb, ok := oneLakeTable(c.path)
		assert.Equal(t, c.ok, ok, c.path)
		assert.Equal(t, c.schema, s, c.path)
		assert.Equal(t, c.table, tb, c.path)
	}
}

func TestStorageMRN(t *testing.T) {
	cases := []struct {
		name, kind string
		target     storageTarget
		want       string
	}{
		{"adls", "AdlsGen2", storageTarget{Location: "https://acct.dfs.core.windows.net", Subpath: "/raw/x/y"}, "mrn://asset/container/azureblob@host=acct.blob.core.windows.net/raw"},
		{"blob", "AzureBlobStorage", storageTarget{Location: "https://acct.blob.core.windows.net", Subpath: "tables"}, "mrn://asset/container/azureblob@host=acct.blob.core.windows.net/tables"},
		{"s3 virtual host", "AmazonS3", storageTarget{Location: "https://my-bucket.s3.us-west-2.amazonaws.com", Subpath: "/data"}, "mrn://asset/bucket/s3/my-bucket"},
		{"s3 legacy host", "AmazonS3", storageTarget{Location: "https://my-bucket.s3.amazonaws.com"}, "mrn://asset/bucket/s3/my-bucket"},
		{"s3 path style", "AmazonS3", storageTarget{Location: "https://s3.eu-west-1.amazonaws.com", Subpath: "/other/data"}, "mrn://asset/bucket/s3/other"},
		{"gcs", "GoogleCloudStorage", storageTarget{Location: "https://gcs-bucket.storage.googleapis.com", Subpath: "dir"}, "mrn://asset/bucket/gcs/gcs-bucket"},
		{"s3 compatible", "S3Compatible", storageTarget{Location: "https://s3.contoso.com", Bucket: "b"}, ""},
		{"adls without container", "AdlsGen2", storageTarget{Location: "https://acct.dfs.core.windows.net"}, ""},
		{"bad location", "AmazonS3", storageTarget{Location: "::"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := storageMRN(c.kind, &c.target)
			assert.Equal(t, c.want != "", ok)
			assert.Equal(t, c.want, got)
		})
	}
	_, ok := storageMRN("AmazonS3", nil)
	assert.False(t, ok)
}

func TestSourceTableMRN(t *testing.T) {
	cases := []struct {
		name string
		src  mirrorSource
		want string
	}{
		{"snowflake", mirrorSource{Type: "Snowflake", Database: "SALES"}, "mrn://asset/table/snowflake/sales.public.orders"},
		{"azure sql", mirrorSource{Type: "AzureSqlDatabase", Server: "srv.database.windows.net", Database: "sales"}, "mrn://asset/table/sql-server@host=srv.database.windows.net:1433/sales.public.orders"},
		{"sql mi with port", mirrorSource{Type: "AzureSqlMI", Server: "tcp:mi.public.x.database.windows.net,3342", Database: "sales"}, "mrn://asset/table/sql-server@host=mi.public.x.database.windows.net:3342/sales.public.orders"},
		{"postgres", mirrorSource{Type: "AzurePostgreSql", Server: "pg.postgres.database.azure.com", Database: "app"}, "mrn://asset/table/postgresql@host=pg.postgres.database.azure.com:5432/app.public.orders"},
		{"sql without server", mirrorSource{Type: "MSSQL", Database: "sales"}, "mrn://asset/table/sql-server/sales.public.orders"},
		{"cosmos", mirrorSource{Type: "CosmosDb", Database: "x"}, ""},
		{"no database", mirrorSource{Type: "Snowflake"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := sourceTableMRN(c.src, "PUBLIC", "ORDERS")
			assert.Equal(t, c.want != "", ok)
			assert.Equal(t, c.want, got)
		})
	}
	assert.True(t, sourceNeedsConnection("AzureSqlDatabase"))
	assert.False(t, sourceNeedsConnection("Snowflake"))
}

func TestTablePath(t *testing.T) {
	assert.Equal(t, []string{testLake, "dbo", "orders"}, tablePath("22222222-2222-4222-8222-000000000001", "", "orders"))
	assert.Equal(t, "mrn://asset/table/power-bi@z/"+testLake+".sales.orders", mrnWithZone("z", tablePath(testLake, "sales", "orders")))
}

func mrnWithZone(zone string, path []string) string {
	c := &Config{}
	c.Zone = zone
	return c.AssetMRN(tableType, mrnProvider, path...)
}
