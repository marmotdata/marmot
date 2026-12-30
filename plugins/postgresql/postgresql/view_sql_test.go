package postgresql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscover_ViewsCarryTheirSQL(t *testing.T) {
	const schema = "marmot_test_view_sql"
	conn, raw, database := testDB(t, schema)
	_, err := conn.Exec(t.Context(), `
		CREATE TABLE `+schema+`.customers (id int, name text);
		CREATE TABLE `+schema+`.orders (id int, customer_id int);
		CREATE VIEW `+schema+`.named AS SELECT o.id, c.name FROM `+schema+`.orders o JOIN `+schema+`.customers c ON c.id = o.customer_id;
		CREATE MATERIALIZED VIEW `+schema+`.counted AS SELECT customer_id, count(*) AS orders FROM `+schema+`.orders GROUP BY customer_id;
		CREATE VIEW `+schema+`.remote AS SELECT 'host=erp user=reader password=hunter2'::text AS server;
		CREATE VIEW `+schema+`.remote_url AS SELECT 'postgres://reader:hunter2@erp/shop'::text AS server;`)
	require.NoError(t, err)

	result, err := (&Source{}).Discover(t.Context(), raw)
	require.NoError(t, err)
	sql, language := map[string]string{}, map[string]string{}
	found := 0
	for _, a := range result.Assets {
		if a.Metadata["database"] != database || a.Metadata["schema"] != schema {
			continue
		}
		found++
		if a.Query != nil {
			sql[*a.Name], language[*a.Name] = *a.Query, *a.QueryLanguage
		}
	}
	assert.Equal(t, 6, found)
	assert.Equal(t, map[string]string{"named": "sql", "counted": "sql"}, language, "a table has no SQL, and SQL with a password in it stays out")
	assert.Regexp(t, `(?s)^SELECT .*JOIN .*customers c ON .*c\.id = o\.customer_id.*;$`, sql["named"])
	assert.Contains(t, sql["counted"], "GROUP BY")
}
