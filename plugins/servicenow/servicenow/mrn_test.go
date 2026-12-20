package servicenow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDatabaseMRN(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		catalogClass, dbName, instClass, host, port string
		want                                        string
	}{
		{"postgresql", "cmdb_ci_postgresql_schema", "orders", "cmdb_ci_db_postgresql_instance", "Orders-DB.example.com", "6432", "mrn://asset/database/postgresql@host=orders-db.example.com:6432/orders"},
		{"postgresql default port", "cmdb_ci_postgresql_schema", "orders", "cmdb_ci_db_postgresql_instance", "192.0.2.10", "", "mrn://asset/database/postgresql@host=192.0.2.10:5432/orders"},
		{"mysql", "cmdb_ci_db_mysql_catalog", "shop", "cmdb_ci_db_mysql_instance", "mysql.example.com", "", "mrn://asset/database/mysql@host=mysql.example.com:3306/shop"},
		{"sql server", "cmdb_ci_db_mssql_database", "billing", "cmdb_ci_db_mssql_instance", "sql.example.com", "1434", "mrn://asset/database/sql-server@host=sql.example.com:1434/billing"},
		{"engine mismatch", "cmdb_ci_db_mysql_catalog", "shop", "cmdb_ci_db_postgresql_instance", "db.example.com", "", ""},
		{"no host", "cmdb_ci_postgresql_schema", "orders", "cmdb_ci_db_postgresql_instance", "", "5432", ""},
		{"no name", "cmdb_ci_postgresql_schema", " ", "cmdb_ci_db_postgresql_instance", "db.example.com", "5432", ""},
		{"oracle is not matched", "cmdb_ci_db_ora_catalog", "ORCL", "cmdb_ci_db_ora_instance", "ora.example.com", "1521", ""},
		{"bad port falls back", "cmdb_ci_db_mysql_catalog", "shop", "cmdb_ci_db_mysql_instance", "mysql.example.com", "99999", "mrn://asset/database/mysql@host=mysql.example.com:3306/shop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := databaseMRN(tc.catalogClass, tc.dbName, tc.instClass, tc.host, tc.port)
			assert.Equal(t, tc.want != "", ok)
			assert.Equal(t, tc.want, got)
		})
	}
	assert.True(t, isCatalogClass("cmdb_ci_db_ora_catalog"))
	assert.True(t, isCatalogClass("cmdb_ci_db_mssql_database"))
	assert.False(t, isCatalogClass("cmdb_ci_db_mssql_instance"))
}
