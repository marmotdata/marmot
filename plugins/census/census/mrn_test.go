package census

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSourceTable checks the table MRN form for each source type against the form the warehouse's own plugin produces.
func TestSourceTable(t *testing.T) {
	cases := []struct {
		name       string
		sourceType string
		cfg        map[string]any
		ref        tableRef
		zone       string
		want       string
	}{
		{"snowflake", "snowflake", map[string]any{"account": "kelp"}, tableRef{"ANALYTICS", "CRM", "CONTACTS"}, "", "mrn://asset/table/snowflake/analytics.crm.contacts"},
		{"snowflake catalog from connection", "snowflake", map[string]any{"database": "RAW"}, tableRef{"", "CRM", "CONTACTS"}, "sf", "mrn://asset/table/snowflake@sf/raw.crm.contacts"},
		{"snowflake dotted name", "snowflake", nil, tableRef{"A", "B", "My.Table"}, "", `mrn://asset/table/snowflake/a.b."my.table"`},
		{"bigquery", "bigquery", map[string]any{"project_id": "kelp-prod"}, tableRef{"kelp-prod", "crm", "contacts"}, "", "mrn://asset/table/bigquery/kelp-prod.crm.contacts"},
		{"big_query project from connection", "big_query", map[string]any{"project_id": "kelp-prod"}, tableRef{"", "crm", "contacts"}, "", "mrn://asset/table/bigquery/kelp-prod.crm.contacts"},
		{"databricks is the unity catalog form", "databricks", map[string]any{"server_hostname": "dbc-1.cloud.databricks.com"}, tableRef{"main", "crm", "contacts"}, "", "mrn://asset/table/unity-catalog/main.crm.contacts"},
		{"redshift with host hint on 5439", "redshift", map[string]any{"host": "Kelp.abc.eu-west-1.redshift.amazonaws.com"}, tableRef{"dev", "crm", "contacts"}, "", "mrn://asset/table/redshift@host=kelp.abc.eu-west-1.redshift.amazonaws.com:5439/dev.crm.contacts"},
		{"redshift zone wins over host", "redshift", map[string]any{"host": "kelp"}, tableRef{"dev", "public", "contacts"}, "rs", "mrn://asset/table/redshift@rs/dev.public.contacts"},
		{"postgres numeric port", "postgres", map[string]any{"host": "PG.internal", "port": float64(6432)}, tableRef{"shop", "public", "orders"}, "", "mrn://asset/table/postgresql@host=pg.internal:6432/shop.public.orders"},
		{"mysql schema is the database", "mysql", map[string]any{"host": "db"}, tableRef{"def", "shop", "orders"}, "", "mrn://asset/table/mysql@host=db:3306/shop.orders"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wt, ok := sourceTable(tc.sourceType, tc.cfg, tc.ref)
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
		ref        tableRef
	}{
		{"google_sheets", nil, tableRef{"a", "b", "Sheet1"}},
		{"snowflake", nil, tableRef{"", "CRM", "CONTACTS"}},
		{"bigquery", nil, tableRef{"", "crm", "contacts"}},
		{"databricks", nil, tableRef{"main", "", "contacts"}},
		{"postgres", nil, tableRef{"shop", "public", ""}},
	} {
		_, ok := sourceTable(tc.sourceType, tc.cfg, tc.ref)
		assert.False(t, ok, "%s %v", tc.sourceType, tc.ref)
	}
}

func TestFieldMappings(t *testing.T) {
	col := func(name string) mappingFrom {
		return mappingFrom{Type: "column", Data: json.RawMessage(`"` + name + `"`)}
	}
	got := fieldMappings([]mapping{
		{From: col("EMAIL"), To: "email"},
		{From: col("ID"), To: "ext_id", IsPrimaryIdentifier: true},
		{From: mappingFrom{Type: "constant_value", Data: json.RawMessage(`{"value":"x","basic_type":"text"}`)}, To: "source"},
		{From: mappingFrom{Type: "liquid_template", Data: json.RawMessage(`{"liquid_template":"{{ x }}"}`)}, To: "tpl"},
		{From: col("EMAIL"), To: "email"},
		{From: mappingFrom{Type: "column", Data: json.RawMessage(`{"odd":1}`)}, To: "odd"},
	})
	assert.Equal(t, []fieldMapping{{"ID", "ext_id"}, {"EMAIL", "email"}}, got)
}

func TestScheduleOf(t *testing.T) {
	ten, half := 10, 30
	for _, tc := range []struct {
		mode         *syncMode
		kind, detail string
	}{
		{nil, "manual", ""},
		{&syncMode{Type: "triggered"}, "manual", ""},
		{modeWith(&schedule{Frequency: "never"}), "manual", ""},
		{modeWith(&schedule{Frequency: "hourly", Minute: &half}), "hourly", "at minute 30"},
		{modeWith(&schedule{Frequency: "daily", Hour: &ten, Minute: &half}), "daily", "at 10:30"},
		{modeWith(&schedule{Frequency: "quarter_hourly"}), "quarter_hourly", ""},
		{modeWith(&schedule{Frequency: "expression", CronExpression: "*/5 * * * *"}), "expression", "*/5 * * * *"},
	} {
		kind, detail := scheduleOf(tc.mode)
		assert.Equal(t, tc.kind, kind)
		assert.Equal(t, tc.detail, detail)
	}
}

func modeWith(s *schedule) *syncMode {
	return &syncMode{Type: "triggered", Triggers: &syncTriggers{Schedule: s}}
}
