package onetrust

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeTable(t *testing.T) {
	for name, tc := range map[string]struct {
		levels tableLevels
		want   string
		typ    string
		prov   string
	}{
		"postgresql": {tableLevels{systemType: "PostgreSQL", database: "shop", schema: "public", table: "customers"}, "mrn://asset/table/postgresql/shop.public.customers", "Table", "PostgreSQL"},
		"snowflake":  {tableLevels{systemType: "Snowflake", database: "ANALYTICS", schema: "CRM", table: "ACCOUNTS"}, "mrn://asset/table/snowflake/analytics.crm.accounts", "Table", "Snowflake"},
		"view":       {tableLevels{systemType: "Snowflake", database: "A", schema: "B", table: "V", view: true}, "mrn://asset/view/snowflake/a.b.v", "View", "Snowflake"},
		"mysql db":   {tableLevels{systemType: "MySQL", database: "shop", table: "orders"}, "mrn://asset/table/mysql/shop.orders", "Table", "MySQL"},
		"mysql":      {tableLevels{systemType: "MySQL", database: "def", schema: "shop", table: "orders"}, "mrn://asset/table/mysql/shop.orders", "Table", "MySQL"},
		"sql server": {tableLevels{systemType: "AzureSQLServer", database: "crm", schema: "dbo", table: "leads"}, "mrn://asset/table/sql-server/crm.dbo.leads", "Table", "SQL Server"},
		"oracle":     {tableLevels{systemType: "OracleRDBMS", database: "orclpdb", schema: "hr", table: "employees"}, "mrn://asset/table/oracle/orclpdb.hr.employees", "Table", "Oracle"},
		"redshift":   {tableLevels{systemType: "Redshift", database: "dev", schema: "public", table: "events"}, "mrn://asset/table/redshift/dev.public.events", "Table", "Redshift"},
	} {
		n, ok := nativeTable(tc.levels)
		require.True(t, ok, name)
		assert.Equal(t, tc.want, n.mrn.String(), name)
		assert.Equal(t, tc.typ, n.assetType, name)
		assert.Equal(t, tc.prov, n.provider, name)
	}
	for name, l := range map[string]tableLevels{
		"unknown system": {systemType: "Workday", database: "a", schema: "b", table: "c"},
		"no schema":      {systemType: "PostgreSQL", database: "a", table: "c"},
		"no table":       {systemType: "PostgreSQL", database: "a", schema: "b"},
	} {
		_, ok := nativeTable(l)
		assert.False(t, ok, name)
	}
}

func TestNativeDatabase(t *testing.T) {
	for sys, want := range map[string]string{
		"PostgreSQL": "mrn://asset/database/postgresql/shop",
		"Snowflake":  "mrn://asset/database/snowflake/shop",
		"MySQL":      "mrn://asset/database/mysql/shop",
	} {
		n, ok := nativeDatabase(sys, "shop")
		require.True(t, ok, sys)
		assert.Equal(t, want, n.mrn.String(), sys)
	}
	_, ok := nativeDatabase("OracleRDBMS", "orclpdb")
	assert.False(t, ok, "Oracle groups by schema")
}

func TestMappedNative(t *testing.T) {
	n, err := mappedNative("mrn://asset/database/postgresql@prod/shop")
	require.NoError(t, err)
	assert.Equal(t, "Database", n.assetType)
	assert.Equal(t, "PostgreSQL", n.provider)
	assert.Equal(t, "prod", n.mrn.Zone)
	n, err = mappedNative("mrn://asset/table/unity-catalog/main.sales.orders")
	require.NoError(t, err)
	assert.Equal(t, "Table", n.assetType)
	n, err = mappedNative("mrn://asset/materialized-view/snowflake/a.b.c")
	require.NoError(t, err)
	assert.Equal(t, "Materialized View", n.assetType)
	assert.Equal(t, "Snowflake", n.provider)
	_, err = mappedNative("postgresql://shop")
	assert.Error(t, err)
}

// A column Data Discovery classified lands as a tag on the table the PostgreSQL plugin catalogues, in the zone system_zones gives its data source, attach-only by default.
func TestClassifiedColumnTagOnNativePostgresTable(t *testing.T) {
	f := newFake(t)
	cfg := f.config(map[string]any{"system_zones": map[string]any{"Prod Postgres": "prod"}})
	delete(cfg, "attach_only")
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	tbl, ok := byMRN(res)["mrn://asset/table/postgresql@prod/shop.public.customers"]
	require.True(t, ok)
	assert.True(t, tbl.AttachOnly)
	assert.Contains(t, tbl.Tags, "pii:email-address")
}

func TestClassificationTag(t *testing.T) {
	assert.Equal(t, "pii:email", classificationTag("Email", true))
	assert.Equal(t, "pii:us-social-security-number", classificationTag("US Social Security Number", true))
	assert.Equal(t, "classification:confidential", classificationTag("Confidential", false))
	assert.Equal(t, "", classificationTag(" ", true))
}
