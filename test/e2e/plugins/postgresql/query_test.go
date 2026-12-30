//go:build e2e

package postgresql

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// inDatabase runs SQL as the fixture's superuser in one database.
func inDatabase(t *testing.T, database, statement string) {
	t.Helper()
	fx.Exec(t, "postgres", nil, "psql", "-q", "-v", "ON_ERROR_STOP=1", "-U", "shop", "-d", database, "-c", statement)
}

// testQuery checks which database queries run in when Query Database is not set: the one that the catalog has the tables in, or else the only one with tables, or postgres when it holds some or there are several. The plugin keeps its choice for 10 minutes per config, so each case has a zone of its own.
func testQuery(t *testing.T, c *harness.Client, port int) {
	config := func(name string, more map[string]any) map[string]any {
		out := map[string]any{
			"host": "127.0.0.1", "port": port, "user": "catalog_reader", "password": "reader", "ssl_mode": "disable", "zone": zone + "-" + name,
			"filter": map[string]any{"exclude": []string{"^postgres$"}},
		}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	warnings := func(t *testing.T, config map[string]any) string {
		t.Helper()
		var tested struct {
			Result struct {
				Succeeded bool     `json:"succeeded"`
				Warnings  []string `json:"warnings"`
			} `json:"result"`
		}
		c.JSON(t, http.MethodPost, "/api/v1/ingestion/test-connection", map[string]any{"plugin_id": "postgresql", "config": config}, http.StatusOK, &tested)
		if !tested.Result.Succeeded {
			t.Fatalf("the connection test failed: %+v", tested.Result)
		}
		return strings.Join(tested.Result.Warnings, "\n")
	}
	const orders = "SELECT count(*) FROM sales.orders"
	count := strings.TrimSpace(fx.Exec(t, "postgres", nil, "psql", "-At", "-U", "shop", "-d", "pgshop", "-c", orders))
	want := "[[" + count + "]]"

	t.Run("OnlyDatabaseWithTables", func(t *testing.T) {
		if w := warnings(t, config("only", nil)); w != "" {
			t.Errorf("the connection test warned of a choice there is not: %s", w)
		}
		p := c.CreateQueryable(t, "postgresql", config("only", nil))
		harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
		if got, failure := c.Query(t, p.Name, orders); got != want {
			t.Errorf("rows %q %s, want %s", got, failure, want)
		}
		var tables []struct {
			Name            string `json:"name"`
			SampleStatement string `json:"sample_statement"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/query/sources/"+p.Name+"/tables?q=orders", nil, http.StatusOK, &tables)
		if len(tables) != 1 {
			t.Fatalf("the source lists %+v for orders, want sales.orders", tables)
		}
		if _, failure := c.Query(t, p.Name, tables[0].SampleStatement); failure != "" {
			t.Errorf("the sample %q failed: %s", tables[0].SampleStatement, failure)
		}
	})

	t.Run("SeveralDatabasesWithTables", func(t *testing.T) {
		inDatabase(t, "postgres", "CREATE DATABASE billing")
		t.Cleanup(func() { inDatabase(t, "postgres", "DROP DATABASE billing WITH (FORCE)") })
		inDatabase(t, "billing", "CREATE TABLE invoices (id int); INSERT INTO invoices VALUES (1), (2); GRANT SELECT ON invoices TO catalog_reader")

		if w := warnings(t, config("several", nil)); w != "" {
			t.Errorf("the connection test warned although each query finds its database: %s", w)
		}
		p := c.CreateQueryable(t, "postgresql", config("several", nil))
		if _, failure := c.Query(t, p.Name, orders); !strings.Contains(failure, `"sales.orders" does not exist`) || !strings.Contains(failure, "set Query Database on the pipeline") {
			t.Errorf("the query answered %q, want what is missing, as no run has read the tables yet", failure)
		}
		// A statement that could not be planned is in the audit like any other.
		var audit struct {
			Queries []struct {
				Status        string `json:"status"`
				OutcomeReason string `json:"outcome_reason"`
				Error         string `json:"error"`
			} `json:"queries"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/query/history?source="+p.Name, nil, http.StatusOK, &audit)
		if len(audit.Queries) != 1 || audit.Queries[0].Status != "denied" || audit.Queries[0].OutcomeReason != "source_error" || !strings.Contains(audit.Queries[0].Error, "does not exist") {
			t.Errorf("the audit holds %+v, want the refused statement with the source's error", audit.Queries)
		}

		// Once the catalog knows the tables, each query runs in the database that has them.
		inDatabase(t, "billing", "CREATE SCHEMA sales; CREATE TABLE sales.orders (id int); INSERT INTO sales.orders VALUES (9); GRANT USAGE ON SCHEMA sales TO catalog_reader; GRANT SELECT ON sales.orders TO catalog_reader")
		harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
		for statement, rows := range map[string]string{
			"SELECT count(*) FROM invoices":                                                            "[[2]]",
			"SELECT id FROM billing.sales.orders":                                                      "[[9]]",
			"SELECT count(*) FROM pgshop.sales.orders":                                                 want,
			"SELECT o.id FROM sales.orders o JOIN invoices i ON i.id < o.id GROUP BY 1":                "[[9]]",
			"WITH sales AS (SELECT id FROM invoices) SELECT max(id) FROM sales":                        "[[2]]",
			"SELECT count(*) FROM invoices, information_schema.schemata s WHERE schema_name = 'sales'": "[[2]]",
		} {
			if got, failure := c.Query(t, p.Name, statement); got != rows {
				t.Errorf("%s: rows %q %s, want %s", statement, got, failure, rows)
			}
		}
		for statement, why := range map[string]string{
			orders: "sales.orders is in several databases: billing and pgshop. Write the database of the one you mean too, as in billing.sales.orders.",
			"SELECT 1 FROM invoices, pgshop.sales.orders": "these tables are in different ones: invoices is in billing; pgshop.sales.orders is in pgshop. Query each database on its own.",
		} {
			if got, failure := c.Query(t, p.Name, statement); got != "" || !strings.Contains(failure, why) {
				t.Errorf("%s: rows %q %q, want %q", statement, got, failure, why)
			}
		}

		// A login that may write is kept to reading in the database that was found too.
		writer := c.CreateQueryable(t, "postgresql", config("writer", map[string]any{"user": "shop", "password": "shop"}))
		harness.RequireSucceeded(t, c.RunPipeline(t, writer.ID, 3*time.Minute))
		for _, statement := range []string{"DELETE FROM invoices", "WITH gone AS (DELETE FROM invoices RETURNING id) SELECT id FROM gone", "SELECT id FROM invoices FOR UPDATE", "SELECT id FROM invoices; DELETE FROM invoices"} {
			if got, failure := c.Query(t, writer.Name, statement); failure == "" {
				t.Errorf("%s ran and gave %s", statement, got)
			}
		}
		if got, failure := c.Query(t, writer.Name, "SELECT count(*) FROM invoices"); got != "[[2]]" {
			t.Errorf("rows %q %s, want [[2]]", got, failure)
		}

		chosen := config("chosen", map[string]any{"query_database": "billing"})
		if w := warnings(t, chosen); w != "" {
			t.Errorf("the connection test warned although the database is set: %s", w)
		}
		set := c.CreateQueryable(t, "postgresql", chosen)
		if got, failure := c.Query(t, set.Name, "SELECT count(*) FROM invoices"); got != "[[2]]" {
			t.Errorf("rows %q %s, want [[2]]", got, failure)
		}
	})

	// One database the user may not connect to does not stop the rest being read.
	t.Run("DatabaseWithoutAccess", func(t *testing.T) {
		inDatabase(t, "postgres", "CREATE DATABASE locked")
		t.Cleanup(func() { inDatabase(t, "postgres", "DROP DATABASE locked WITH (FORCE)") })
		inDatabase(t, "postgres", "REVOKE CONNECT ON DATABASE locked FROM PUBLIC")
		p := c.CreateQueryable(t, "postgresql", config("locked", nil))
		harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
		if got, failure := c.Query(t, p.Name, orders); got != want {
			t.Errorf("rows %q %s, want %s", got, failure, want)
		}
	})

	// A pipeline saved without the setting has always queried postgres, so tables there keep it.
	t.Run("TablesInPostgres", func(t *testing.T) {
		inDatabase(t, "postgres", "CREATE TABLE kept (id int); INSERT INTO kept VALUES (7); GRANT SELECT ON kept TO catalog_reader")
		t.Cleanup(func() { inDatabase(t, "postgres", "DROP TABLE kept") })
		p := c.CreateQueryable(t, "postgresql", config("kept", nil))
		if got, failure := c.Query(t, p.Name, "SELECT id FROM kept"); got != "[[7]]" {
			t.Errorf("rows %q %s, want [[7]]", got, failure)
		}
	})
}
