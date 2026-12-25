package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var (
	legoParts  = Asset{MRN: "mrn://asset/table/postgresql/lego.public.inventory_parts", Name: "inventory_parts", Columns: []Column{{Name: "color_id"}, {Name: "quantity"}}}
	legoColors = Asset{MRN: "mrn://asset/table/postgresql/lego.public.colors", Name: "colors", Columns: []Column{{Name: "id"}, {Name: "title"}}}
)

func overLego(t *testing.T, statement string, columns ...string) Held {
	return NewClassifier(fakeCatalog{assets: map[string]Asset{legoParts.MRN: legoParts, legoColors.MRN: legoColors}}).Classify(t.Context(), rows(statement, columns, legoParts.MRN, legoColors.MRN))
}

func TestAnAliasOfATableIsNoColumn(t *testing.T) {
	for _, s := range []string{
		"SELECT c.title, sum(ip.quantity) AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id GROUP BY c.title ORDER BY parts DESC LIMIT 10",
		"SELECT c.title, sum(ip.quantity) AS parts FROM inventory_parts AS ip JOIN colors AS c ON c.id = ip.color_id GROUP BY c.title ORDER BY sum(ip.quantity) DESC",
		`SELECT c.title, "ip".quantity AS parts FROM inventory_parts "ip" JOIN colors c ON c.id = IP.color_id`,
		"SELECT ssn.title, dob.quantity AS parts FROM inventory_parts dob JOIN colors ssn ON ssn.id = dob.color_id",
		"WITH p AS (SELECT color_id, sum(quantity) AS parts FROM inventory_parts GROUP BY color_id) SELECT c.title, ip.parts FROM p ip JOIN colors c ON c.id = ip.color_id",
		"WITH ip AS (SELECT color_id, sum(quantity) AS parts FROM inventory_parts GROUP BY color_id) SELECT c.title, ip.parts FROM ip JOIN colors c ON c.id = ip.color_id",
		"SELECT c.title, ip.parts FROM (SELECT color_id, sum(quantity) AS parts FROM inventory_parts GROUP BY color_id) ip JOIN colors c ON c.id = ip.color_id",
		"SELECT c.title, 1 AS parts FROM colors c WHERE exists (SELECT 1 FROM inventory_parts ip WHERE ip.color_id = c.id)",
		"SELECT c.title, ip.parts FROM colors c, (SELECT color_id, sum(quantity) parts FROM inventory_parts GROUP BY color_id) AS ip WHERE c.id = ip.color_id",
		"SELECT c.title, ip.count AS parts FROM colors c, (SELECT color_id, count(*) FROM inventory_parts GROUP BY color_id) ip WHERE c.id = ip.color_id",
		`SELECT "select".quantity AS parts FROM inventory_parts "select"`,
		`SELECT quantity AS parts FROM inventory_parts AS "select"`,
		`SELECT quantity AS parts FROM (SELECT quantity FROM inventory_parts) "SELECT"`,
		"SELECT ip.title, (SELECT sum(p.quantity) FROM inventory_parts p WHERE p.color_id = ip.id) AS parts FROM colors ip",
	} {
		assert.Equal(t, Held{Class: Clean}, overLego(t, s, "title", "parts"), s)
	}
}

// The column named here is in the database and not in the catalogue.
func TestAColumnNamedLikeAnAliasIsStillHeld(t *testing.T) {
	for _, s := range []string{
		// Beside an alias of that name
		"SELECT c.title, max(ip) AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id GROUP BY c.title",
		"SELECT c.title, max(ip) AS parts FROM inventory_parts AS ip JOIN colors c ON c.id = ip.color_id GROUP BY c.title",
		"SELECT c.title, c.ip AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id",
		"SELECT ip.ip AS title, ip.quantity AS parts FROM inventory_parts ip",
		"SELECT ip.email AS title, ip.quantity AS parts FROM inventory_parts ip",
		"SELECT c.title, ip.quantity AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id WHERE ip > '10'",
		"SELECT c.title, ip.quantity AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id ORDER BY ip",
		"SELECT c.title, ip.quantity AS parts FROM inventory_parts ip JOIN colors c USING (ip)",
		// A field of it, or behind a name that WITH gives to something else
		"SELECT c.title, (ip).v4 AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id",
		"SELECT ip.row_to_json AS title FROM inventory_parts ip",
		"SELECT max(ip.*::text) AS title FROM inventory_parts ip",
		"SELECT concat(ip.*) AS title FROM inventory_parts ip",
		"SELECT id, title FROM colors UNION ALL SELECT ip.* FROM inventory_parts ip",
		"SELECT q.e AS title FROM (SELECT ip.* FROM inventory_parts ip) q(a, b, c, d, e)",
		"SELECT ip.row_to_json AS row_to_json FROM (SELECT * FROM inventory_parts) ip",
		"SELECT max(ip.record_out) AS title FROM inventory_parts AS ip",
		"SELECT c.title, ip.rgb AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id",
		"SELECT max(ip) AS title FROM inventory_parts tel WHERE tel.color_id IN (SELECT id AS ip FROM colors)",
		"SELECT max(tel.ip) AS title FROM inventory_parts tel WHERE tel.color_id IN (SELECT id AS ip FROM colors)",
		"SELECT max(ip) AS title FROM inventory_parts tel CROSS JOIN (SELECT tel.id AS ip FROM colors tel) x",
		"WITH ip AS (SELECT id AS title FROM colors) SELECT max(ip) AS title FROM inventory_parts tel WHERE tel.quantity > 1",
		// The alias belongs to another SELECT
		"SELECT c.title, ip.quantity AS parts FROM colors c WHERE c.id IN (SELECT ip.color_id FROM inventory_parts ip)",
		"SELECT title, quantity AS parts FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id UNION ALL SELECT title, ip.quantity FROM colors",
		// No alias at all
		"SELECT title, ip AS parts FROM colors",
		"SELECT title, substring(ip, 1, 3) AS parts FROM colors",
	} {
		assert.Equal(t, Sensitive, overLego(t, s, "title", "parts").Class, s)
	}
	for _, column := range []string{"ip", "email", "ip_address"} {
		s := "SELECT c.title, ip.quantity AS " + column + " FROM inventory_parts ip JOIN colors c ON c.id = ip.color_id"
		assert.Equal(t, Sensitive, overLego(t, s, "title", column).Class, s)
	}
}

// In ClickHouse, DuckDB and BigQuery each of these can read a field of a column ip that the catalogue does not know.
func TestAnAliasMayBeAColumnWhereADotReachesIntoOne(t *testing.T) {
	statements := []string{
		"SELECT ip.quantity AS parts FROM inventory_parts ip",
		"SELECT ip.title AS title FROM colors c CROSS JOIN (SELECT quantity FROM inventory_parts) ip",
		"SELECT (SELECT max(ip.id) FROM inventory_parts) AS quantity FROM colors ip",
		"SELECT q.title FROM (SELECT ip.id AS title FROM inventory_parts) q CROSS JOIN colors ip",
	}
	for _, provider := range []string{"clickhouse", "duckdb", "bigquery", "snowflake", "databricks", "redshift", "sql-server", "unheard-of"} {
		parts, colors := legoParts, legoColors
		parts.MRN = strings.Replace(parts.MRN, "postgresql", provider, 1)
		colors.MRN = strings.Replace(colors.MRN, "postgresql", provider, 1)
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{parts.MRN: parts, colors.MRN: colors}})
		for _, s := range statements {
			assert.NotEqual(t, Clean, c.Classify(t.Context(), rows(s, []string{"title"}, parts.MRN, colors.MRN)).Class, provider+": "+s)
		}
	}
}
