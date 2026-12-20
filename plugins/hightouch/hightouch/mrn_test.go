package hightouch

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSourceTable checks the table MRN form for each source type against the form the warehouse's own plugin produces.
func TestSourceTable(t *testing.T) {
	cases := []struct {
		name       string
		sourceType string
		cfg        map[string]any
		table      string
		zone       string
		want       string
	}{
		{"snowflake schema.table", "snowflake", map[string]any{"account": "kelp", "database": "ANALYTICS"}, "CRM.CONTACTS", "", "mrn://asset/table/snowflake/analytics.crm.contacts"},
		{"snowflake bare table defaults to PUBLIC", "snowflake", map[string]any{"database": "ANALYTICS"}, "CONTACTS", "", "mrn://asset/table/snowflake/analytics.public.contacts"},
		{"snowflake quoted three parts", "snowflake", map[string]any{"database": "ANALYTICS"}, `"RAW"."CRM"."My.Table"`, "sf", `mrn://asset/table/snowflake@sf/raw.crm."my.table"`},
		{"bigquery dataset.table", "bigquery", map[string]any{"project": "kelp-prod"}, "crm.contacts", "", "mrn://asset/table/bigquery/kelp-prod.crm.contacts"},
		{"bigquery backticks", "bigquery", map[string]any{"project": "kelp-prod"}, "`other-proj.crm.contacts`", "", "mrn://asset/table/bigquery/other-proj.crm.contacts"},
		{"databricks is the unity catalog form", "databricks", map[string]any{"catalog": "main", "host": "dbc-1.cloud.databricks.com"}, "crm.contacts", "", "mrn://asset/table/unity-catalog/main.crm.contacts"},
		{"databricks bare table defaults to default", "databricks", map[string]any{"catalog": "main"}, "contacts", "", "mrn://asset/table/unity-catalog/main.default.contacts"},
		{"redshift with host hint on 5439", "redshift", map[string]any{"host": "Kelp.abc.eu-west-1.redshift.amazonaws.com", "database": "dev"}, "crm.contacts", "", "mrn://asset/table/redshift@host=kelp.abc.eu-west-1.redshift.amazonaws.com:5439/dev.crm.contacts"},
		{"redshift zone wins over host", "redshift", map[string]any{"host": "kelp", "database": "dev"}, "contacts", "rs", "mrn://asset/table/redshift@rs/dev.public.contacts"},
		{"postgres string port", "postgres", map[string]any{"host": "PG.internal", "port": "6432", "database": "shop"}, "public.orders", "", "mrn://asset/table/postgresql@host=pg.internal:6432/shop.public.orders"},
		{"mysql database.table", "mysql", map[string]any{"host": "db", "database": "shop"}, "orders", "", "mrn://asset/table/mysql@host=db:3306/shop.orders"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wt, ok := sourceTable(tc.sourceType, tc.cfg, tc.table)
			if assert.True(t, ok) {
				assert.Equal(t, tc.want, tableMRN(wt, tc.zone))
			}
		})
	}
}

func TestSourceTableRefusesWhatCannotBeNamed(t *testing.T) {
	for _, tc := range []struct {
		sourceType string
		cfg        map[string]any
		table      string
	}{
		{"googlesheet", map[string]any{}, "Sheet1"},
		{"snowflake", map[string]any{}, "CRM.CONTACTS"},
		{"bigquery", map[string]any{}, "crm.contacts"},
		{"databricks", map[string]any{}, "crm.contacts"},
		{"snowflake", map[string]any{"database": "A"}, "a.b.c.d"},
		{"snowflake", map[string]any{"database": "A"}, "a..b"},
		{"mysql", map[string]any{"database": "A"}, "a.b.c"},
	} {
		_, ok := sourceTable(tc.sourceType, tc.cfg, tc.table)
		assert.False(t, ok, "%s %q", tc.sourceType, tc.table)
	}
}

func TestDbtModelMRN(t *testing.T) {
	assert.Equal(t, "mrn://asset/model/dbt@prod/analytics.marts.dim_accounts", dbtModelMRN(&dbtRef{Database: "ANALYTICS", Schema: "MARTS", Name: "dim_accounts"}, "prod"))
	assert.Equal(t, "mrn://asset/model/dbt/dim_accounts", dbtModelMRN(&dbtRef{Name: "dim_accounts"}, ""))
	assert.Equal(t, "", dbtModelMRN(&dbtRef{}, ""))
	assert.Equal(t, "", dbtModelMRN(nil, ""))
}

func TestDestinationObjectAndMappings(t *testing.T) {
	assert.Equal(t, "Contact", destinationObject(map[string]any{"object": "Contact"}))
	assert.Equal(t, "users", destinationObject(map[string]any{"tableName": "users"}))
	assert.Equal(t, "Order Completed", destinationObject(map[string]any{"type": "event", "eventName": "Order Completed", "object": "x"}))
	assert.Equal(t, "leads", destinationObject(map[string]any{"object": map[string]any{"name": "leads"}}))
	assert.Equal(t, "", destinationObject(map[string]any{"audienceName": "x"}))

	got := fieldMappings(map[string]any{
		"externalIdMapping": map[string]any{"from": "ID", "to": "ext_id"},
		"mappings": []any{
			map[string]any{"from": "EMAIL", "to": "email", "type": "standard"},
			map[string]any{"from": map[string]any{"template": "x"}, "to": "tpl", "type": "template"},
			map[string]any{"from": "EMAIL", "to": "email"},
			"bad",
		},
		"fieldMappings": []any{map[string]any{"sourceField": "PHONE", "destinationField": "phone"}},
	})
	assert.Equal(t, []fieldMapping{{"ID", "ext_id"}, {"EMAIL", "email"}, {"PHONE", "phone"}}, got)
}

func TestSplitName(t *testing.T) {
	assert.Equal(t, []string{"a", "b.c"}, splitName(`a."b.c"`))
	assert.Equal(t, []string{"dbo", "t"}, splitName(`[dbo].[t]`))
	assert.Nil(t, splitName(""))
}
