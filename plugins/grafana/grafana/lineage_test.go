package grafana

import (
	"fmt"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each expectation below is an MRN the native plugin's E2E test asserts in
// test/e2e/plugins/<plugin>/expected.json, with the zone left out: a
// Grafana data source with no host binding names the table without one.

func dsOf(dsType string, jsonData map[string]string) *datasource {
	ds := &datasource{Type: dsType}
	ds.JSONData.Database = jsonData["database"]
	ds.JSONData.Schema = jsonData["schema"]
	ds.JSONData.DefaultProject = jsonData["defaultProject"]
	ds.JSONData.Index = jsonData["index"]
	return ds
}

func TestReadTables_LandOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name, dsType string
		jsonData     map[string]string
		t            target
		sql          string
		want         string
	}{
		// test/e2e/plugins/postgresql/expected.json
		{"postgresql", "grafana-postgresql-datasource", map[string]string{"database": "pgshop"}, target{}, "SELECT * FROM sales.customers", "mrn://asset/table/postgresql/pgshop.sales.customers"},
		// test/e2e/plugins/mysql/expected.json
		{"mysql", "mysql", map[string]string{"database": "shop"}, target{}, "SELECT * FROM orders", "mrn://asset/table/mysql/shop.orders"},
		// test/e2e/plugins/mssql/expected.json
		{"sql server default schema", "mssql", map[string]string{"database": "shop"}, target{}, "SELECT * FROM customers", "mrn://asset/table/sql-server/shop.dbo.customers"},
		{"sql server schema", "mssql", map[string]string{"database": "shop"}, target{}, "SELECT * FROM sales.orders", "mrn://asset/table/sql-server/shop.sales.orders"},
		// test/e2e/plugins/clickhouse/expected.json
		{"clickhouse", "grafana-clickhouse-datasource", map[string]string{"database": "shop"}, target{}, "SELECT count() FROM orders", "mrn://asset/table/clickhouse/shop.orders"},
		// test/e2e/plugins/bigquery/expected.json
		{"bigquery quoted path", "grafana-bigquery-datasource", nil, target{}, "SELECT * FROM `e2e-project.sales.orders`", "mrn://asset/table/bigquery/e2e-project.sales.orders"},
		{"bigquery default project", "grafana-bigquery-datasource", map[string]string{"defaultProject": "e2e-project"}, target{}, "SELECT * FROM sales.customers", "mrn://asset/table/bigquery/e2e-project.sales.customers"},
		{"bigquery builder", "grafana-bigquery-datasource", map[string]string{"defaultProject": "e2e-project"}, target{Dataset: "sales", Table: "orders"}, "", "mrn://asset/table/bigquery/e2e-project.sales.orders"},
		// test/e2e/plugins/snowflake/expected.json
		{"snowflake configured schema", "grafana-snowflake-datasource", map[string]string{"database": "ANALYTICS", "schema": "RAW"}, target{}, "SELECT * FROM customers", "mrn://asset/table/snowflake/analytics.raw.customers"},
		{"snowflake qualified", "michelin-snowflake-datasource", map[string]string{"database": "ANALYTICS"}, target{}, "SELECT * FROM raw.orders", "mrn://asset/table/snowflake/analytics.raw.orders"},
		// test/e2e/plugins/elasticsearch/expected.json and opensearch/expected.json
		{"elasticsearch index", "elasticsearch", map[string]string{"index": "products"}, target{}, "", "mrn://asset/table/elasticsearch/products"},
		{"opensearch index", "grafana-opensearch-datasource", map[string]string{"index": "products"}, target{}, "", "mrn://asset/table/opensearch/products"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, []string{c.want}, readTables(c.dsType, dsOf(c.dsType, c.jsonData), c.t, c.sql))
		})
	}
}

func TestReadTables_NamesNoTableItCannotBeSureOf(t *testing.T) {
	// PromQL and LogQL read no table.
	assert.Empty(t, readTables("prometheus", dsOf("prometheus", nil), target{Expr: "up"}, ""))
	assert.Empty(t, readTables("loki", dsOf("loki", nil), target{Expr: `{app="x"}`}, ""))
	// An index pattern or date template is not one index.
	assert.Empty(t, readTables("elasticsearch", dsOf("elasticsearch", map[string]string{"index": "logs-*"}), target{}, ""))
	assert.Empty(t, readTables("elasticsearch", dsOf("elasticsearch", map[string]string{"index": "[logs-]YYYY.MM.DD"}), target{}, ""))
	// BigQuery has no default dataset to guess.
	assert.Empty(t, readTables("grafana-bigquery-datasource", dsOf("grafana-bigquery-datasource", map[string]string{"defaultProject": "p"}), target{}, "SELECT * FROM orders"))
	// A builder table named by a template variable.
	assert.Empty(t, readTables("grafana-bigquery-datasource", dsOf("grafana-bigquery-datasource", map[string]string{"defaultProject": "p"}), target{Dataset: "sales", Table: "$table"}, ""))
	// Macros are stripped and never become names.
	assert.Equal(t, []string{"mrn://asset/table/postgresql/shop.public.orders"},
		readTables("grafana-postgresql-datasource", dsOf("postgres", map[string]string{"database": "shop"}), target{}, "SELECT $__time(created_at), count(*) FROM orders WHERE $__timeFilter(created_at) GROUP BY 1"))
}

func TestReadTables_CarriesTheDataSourceHostAsAHint(t *testing.T) {
	ds := dsOf("grafana-postgresql-datasource", map[string]string{"database": "grafshop"})
	ds.URL = "postgres:5432"
	assert.Equal(t, []string{"mrn://asset/table/postgresql@host=postgres:5432/grafshop.sales.orders"},
		readTables(ds.Type, ds, target{}, "SELECT count(*) AS value FROM sales.orders"))
}

func TestDatasourceMap_EveryTechnologyIsOneTheProjectionKnows(t *testing.T) {
	for dsType, src := range datasourceMap {
		_, ok := projection.Lookup(src.Technology)
		assert.True(t, ok, dsType)
	}
	for dsType, technology := range indexSources {
		_, ok := projection.Lookup(technology)
		assert.True(t, ok, dsType)
	}
}

// promPanel is a panel running one PromQL expression.
func promPanel(id int, title string) map[string]any {
	return map[string]any{
		"id": id, "type": "timeseries", "title": title, "datasource": dsRef("prometheus", "prom"),
		"targets": []map[string]any{{"refId": "A", "expr": "up"}},
	}
}

func alertingFake() *fakeGrafana {
	f := newFakeGrafana().
		withDatasource(map[string]any{"id": 1, "uid": "shop", "name": "Shop", "type": "grafana-postgresql-datasource", "url": "pg:5432", "jsonData": map[string]any{"database": "shop"}}).
		withDatasource(map[string]any{"id": 2, "uid": "prom", "name": "Prom", "type": "prometheus", "url": "http://prom:9090"}).
		withDashboard(inFolder(dashboardDoc("ops", "Ops", promPanel(1, "Up"), sqlPanel(2, "stat", "Orders", dsRef("grafana-postgresql-datasource", "shop"), "SELECT count(*) FROM sales.orders")), "f-sales", "Sales"))
	f.rules = map[string]any{
		"Sales": []map[string]any{{
			"name": "orders", "interval": "10s",
			"rules": []map[string]any{
				{
					"for": "0s", "labels": map[string]string{"team": "sales"},
					"grafana_alert": map[string]any{
						"uid": "rule-orders", "title": "Orders present", "namespace_uid": "f-sales", "rule_group": "orders",
						"no_data_state": "NoData", "exec_err_state": "Error", "is_paused": false,
						"data": []map[string]any{
							{"refId": "A", "datasourceUid": "shop", "model": map[string]any{"refId": "A", "rawSql": "SELECT count(*) AS value FROM sales.orders WHERE note = 'secret'"}},
							{"refId": "B", "datasourceUid": "__expr__", "model": map[string]any{"type": "threshold", "expression": "A"}},
						},
					},
				},
				{
					"for": "5m",
					"grafana_alert": map[string]any{
						"uid": "rule-up", "title": "Target down", "namespace_uid": "f-sales", "rule_group": "orders",
						"data": []map[string]any{{"refId": "A", "datasourceUid": "prom", "model": map[string]any{"refId": "A", "expr": "up == 0"}}},
					},
				},
			},
		}},
	}
	return f
}

func TestDiscover_AlertRulesAreAssetsLinkedToWhatTheyRead(t *testing.T) {
	result := discover(t, alertingFake(), nil)

	rule := findAsset(result, "AlertRule", "Sales/Orders present")
	require.NotNil(t, rule)
	assert.Equal(t, "mrn://asset/alertrule/grafana/sales-orders-present", *rule.MRN)
	assert.Equal(t, "rule-orders", rule.Metadata["uid"])
	assert.Equal(t, "f-sales", rule.Metadata["folder_uid"])
	assert.Equal(t, "orders", rule.Metadata["rule_group"])
	assert.Equal(t, map[string]string{"team": "sales"}, rule.Metadata["labels"])
	assert.Nil(t, rule.Query, "the rule's query is never recorded")
	for _, v := range rule.Metadata {
		assert.NotContains(t, fmt.Sprint(v), "secret")
	}

	table := "mrn://asset/table/postgresql@host=pg:5432/shop.sales.orders"
	assert.True(t, hasEdge(result, table, *rule.MRN, "FEEDS"), "the SQL rule reads the table")
	assert.False(t, hasEdge(result, "mrn://asset/datasource/grafana/shop", *rule.MRN, "FEEDS"), "a rule whose table resolves does not fall back to its data source")

	up := findAsset(result, "AlertRule", "Sales/Target down")
	require.NotNil(t, up)
	assert.True(t, hasEdge(result, "mrn://asset/datasource/grafana/prom", *up.MRN, "FEEDS"), "a PromQL rule depends on its data source")
}

func TestDiscover_ADashboardDependsOnTheDataSourceOfAQueryNamingNoTable(t *testing.T) {
	result := discover(t, alertingFake(), nil)
	dash := "mrn://asset/dashboard/grafana/sales-ops"
	assert.True(t, hasEdge(result, "mrn://asset/datasource/grafana/prom", dash, "FEEDS"))
	assert.True(t, hasEdge(result, "mrn://asset/table/postgresql@host=pg:5432/shop.sales.orders", dash, "FEEDS"))
	assert.False(t, hasEdge(result, "mrn://asset/datasource/grafana/shop", dash, "FEEDS"))
}

func TestDiscover_AlertRulesCanBeLeftOut(t *testing.T) {
	f := alertingFake()
	result := discover(t, f, pluginsdk.RawConfig{"include_alert_rules": false})
	assert.Nil(t, findAsset(result, "AlertRule", "Sales/Orders present"))
	assert.Zero(t, f.countRequests(rulerPath))
}

func TestDiscover_AGrafanaWithoutAlertingHasNoRules(t *testing.T) {
	result := discover(t, seeded(), nil)
	for _, a := range result.Assets {
		assert.NotEqual(t, "AlertRule", a.Type)
	}
}

func TestDiscover_AFailedRuleListingFailsTheRun(t *testing.T) {
	f := alertingFake()
	f.rulesStatus = http.StatusForbidden
	server := f.start(t)
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": server.URL, "api_key": fakeToken})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing alert rules")
}
