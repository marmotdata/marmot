package atlas

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func attrs(typeName string, a map[string]any) *entity {
	e := &entity{TypeName: typeName, Attributes: map[string]json.RawMessage{}, RelationshipAttributes: map[string]json.RawMessage{}}
	for k, v := range a {
		raw, _ := json.Marshal(v)
		if k == "db" || k == "instance" {
			e.RelationshipAttributes[k] = raw
			continue
		}
		e.Attributes[k] = raw
	}
	return e
}

// TestPlace_LandsOnTheNativePluginsMRNs checks, for every type with a native Marmot plugin, that the entity lands on the MRN that plugin gives the same object, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z, the zone system_zones maps the entity's cluster or server onto.
func TestPlace_LandsOnTheNativePluginsMRNs(t *testing.T) {
	mysqlInstance := attrs("rdbms_instance", map[string]any{"rdbms_type": "mysql", "hostname": "MySQL.internal", "port": "3306", "name": "mysql"})
	pgInstance := attrs("rdbms_instance", map[string]any{"rdbms_type": "postgres", "hostname": "pg.internal", "port": "5432"})
	entities := map[string]*entity{
		"mysql-i": mysqlInstance, "pg-i": pgInstance,
		"mysql-db": attrs("rdbms_db", map[string]any{"name": "shop", "instance": map[string]any{"guid": "mysql-i"}}),
		"pg-db":    attrs("rdbms_db", map[string]any{"name": "pgshop", "instance": map[string]any{"guid": "pg-i"}}),
	}
	lookup := func(g string) *entity { return entities[g] }

	cases := []struct {
		name, flavor, typeName, qn string
		e                          *entity
		want                       string
		zoneKey                    string
	}{
		// test/e2e/plugins/hive/expected.json
		{"hive table", flavorAtlas, "hive_table", "shop.orders@primary", attrs("hive_table", map[string]any{"tableType": "MANAGED_TABLE"}), "mrn://asset/table/hive@z/shop.orders", "primary"},
		{"hive view", flavorAtlas, "hive_table", "shop.customer_orders@primary", attrs("hive_table", map[string]any{"tableType": "VIRTUAL_VIEW"}), "mrn://asset/view/hive@z/shop.customer_orders", "primary"},
		{"hive table from a reference", flavorAtlas, "hive_table", "shop.orders@primary", nil, "mrn://asset/table/hive@z/shop.orders", "primary"},
		{"hive database", flavorAtlas, "hive_db", "shop@primary", nil, "mrn://asset/database/hive@z/shop", "primary"},
		// test/e2e/plugins/kafka/expected.json
		{"kafka topic", flavorAtlas, "kafka_topic", "payments.v1@primary", nil, "mrn://asset/topic/kafka@z/payments.v1", "primary"},
		// test/e2e/plugins/s3/expected.json
		{"s3 bucket", flavorAtlas, "aws_s3_v2_bucket", "s3://e2e-landing@primary", nil, "mrn://asset/bucket/s3@z/e2e-landing", "primary"},
		{"s3 bucket by name", flavorAtlas, "aws_s3_bucket", "s3://ignored@primary", attrs("aws_s3_bucket", map[string]any{"name": "e2e-logs"}), "mrn://asset/bucket/s3@z/e2e-logs", "primary"},
		// test/e2e/plugins/mysql/expected.json, from the table's database and instance
		{"rdbms mysql table", flavorAtlas, "rdbms_table", "anything", attrs("rdbms_table", map[string]any{"name": "customers", "db": map[string]any{"guid": "mysql-db"}}), "mrn://asset/table/mysql@z/shop.customers", "mysql.internal"},
		{"rdbms mysql database", flavorAtlas, "rdbms_db", "anything", entities["mysql-db"], "mrn://asset/database/mysql@z/shop", "mysql.internal"},
		// test/e2e/plugins/postgresql/expected.json; the rdbms model has no schema level, so only a table named schema.table is mapped
		{"rdbms postgres table", flavorAtlas, "rdbms_table", "anything", attrs("rdbms_table", map[string]any{"name": "sales.customers", "db": map[string]any{"guid": "pg-db"}}), "mrn://asset/table/postgresql@z/pgshop.sales.customers", "pg.internal"},
		// test/e2e/plugins/mssql/expected.json
		{"purview sql table", flavorPurview, "azure_sql_table", "mssql://sqlsrv01.database.windows.net/shop/sales/orders", nil, "mrn://asset/table/sql-server@z/shop.sales.orders", "sqlsrv01.database.windows.net"},
		{"purview sql view", flavorPurview, "mssql_view", "mssql://SQL01:1444/shop/sales/order_summary", nil, "mrn://asset/view/sql-server@z/shop.sales.order_summary", "sql01"},
		{"purview sql database", flavorPurview, "azure_sql_db", "mssql://sqlsrv01.database.windows.net/shop", nil, "mrn://asset/database/sql-server@z/shop", "sqlsrv01.database.windows.net"},
		// test/e2e/plugins/azureblob/expected.json
		{"purview blob container", flavorPurview, "azure_blob_container", "https://acct.blob.core.windows.net/landing", nil, "mrn://asset/container/azureblob@z/landing", "acct.blob.core.windows.net"},
		{"purview data lake file system", flavorPurview, "azure_datalake_gen2_filesystem", "https://acct.dfs.core.windows.net/landing/", nil, "mrn://asset/container/azureblob@z/landing", "acct.dfs.core.windows.net"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := place(tc.flavor, tc.typeName, tc.qn, tc.e, lookup)
			assert.True(t, p.native)
			assert.Equal(t, tc.want, p.mrn.WithZone("z").String())
			assert.Equal(t, tc.zoneKey, p.zoneKey)
		})
	}
}

// What has no native plugin, or does not parse, stays under Atlas or Purview, named by its type and qualifiedName.
func TestPlace_FallsBackToTheCatalogsOwnNaming(t *testing.T) {
	pgOnly := map[string]*entity{
		"pg-i":  attrs("rdbms_instance", map[string]any{"rdbms_type": "postgres"}),
		"pg-db": attrs("rdbms_db", map[string]any{"name": "pgshop", "instance": map[string]any{"guid": "pg-i"}}),
	}
	cases := []struct {
		name, flavor, typeName, qn string
		e                          *entity
		want                       string
	}{
		{"hbase table", flavorAtlas, "hbase_table", "default:events@primary", nil, "mrn://asset/table/atlas/default:events@primary"},
		{"hdfs path", flavorAtlas, "hdfs_path", "hdfs://nn:8020/data@primary", nil, "mrn://asset/path/atlas/hdfs:--nn:8020-data@primary"},
		{"hive table without a database", flavorAtlas, "hive_table", "orders@primary", nil, "mrn://asset/table/atlas/orders@primary"},
		{"rdbms table without its relationships", flavorAtlas, "rdbms_table", "shop.customers@mysql", nil, "mrn://asset/table/atlas/shop.customers@mysql"},
		{"postgres table without a schema", flavorAtlas, "rdbms_table", "pgshop.customers", attrs("rdbms_table", map[string]any{"name": "customers", "db": map[string]any{"guid": "pg-db"}}), "mrn://asset/table/atlas/pgshop.customers"},
		{"purview file", flavorPurview, "azure_datalake_gen2_path", "https://acct.dfs.core.windows.net/raw/a.csv", nil, "mrn://asset/path/purview/https:--acct.dfs.core.windows.net-raw-a.csv"},
		{"purview sql table with a short path", flavorPurview, "azure_sql_table", "mssql://srv/shop/orders", nil, "mrn://asset/table/purview/mssql:--srv-shop-orders"},
		{"process", flavorAtlas, "spark_process", "app-1", attrs("spark_process", map[string]any{"inputs": []any{}}), "mrn://asset/process/atlas/app-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := place(tc.flavor, tc.typeName, tc.qn, tc.e, func(g string) *entity { return pgOnly[g] })
			assert.False(t, p.native)
			assert.Equal(t, tc.want, p.mrn.String())
		})
	}
}

func TestPlace_HostHints(t *testing.T) {
	p := place(flavorPurview, "azure_sql_table", "mssql://SqlSrv01.database.windows.net/shop/sales/orders", nil, nil)
	assert.Equal(t, "sqlsrv01.database.windows.net:1433", p.host)
	p = place(flavorPurview, "mssql_table", "mssql://sql01:1444/shop/sales/orders", nil, nil)
	assert.Equal(t, "sql01:1444", p.host)
	p = place(flavorAtlas, "hive_table", "shop.orders@primary", nil, nil)
	assert.Empty(t, p.host, "a Hive cluster name is not an address")
}
