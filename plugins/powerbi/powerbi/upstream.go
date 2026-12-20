package powerbi

import (
	"net"
	"regexp"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// Power BI reads data from systems Marmot catalogues with their own plugins, so lineage from an upstream table or database has to name it exactly as that plugin does, or the edge points at an asset nothing catalogues. This file is the only place those names are built: tableMRN for a table a semantic model table reads, found in its Power Query (M) expression, and databaseMRN for a datasource instance a dataflow or datamart uses, found in the scan's datasourceInstances.

// Kinds of upstream system, as the connector functions in M and the datasourceType of a datasource instance name them.
const (
	kindSQLServer  = "sqlserver"
	kindPostgreSQL = "postgresql"
	kindMySQL      = "mysql"
	kindSnowflake  = "snowflake"
	kindDatabricks = "databricks"
	kindBigQuery   = "bigquery"
)

// tableRef is one table a Power Query expression reads, with the server it named.
type tableRef struct {
	Kind     string
	Server   string
	Database string
	Schema   string
	Name     string
}

// tableMRN names an upstream table the way its own plugin does: SQL Server and PostgreSQL as database.schema.table, MySQL as database.table, Snowflake as database.schema.table, Databricks as Unity Catalog's catalog.schema.table and BigQuery as project.dataset.table. A server-based system carries its host and default port as a host hint, so Marmot picks the zone that owns that server. It returns false for a kind or a reference it cannot name.
func tableMRN(ref tableRef) (string, bool) {
	if ref.Name == "" {
		return "", false
	}
	switch ref.Kind {
	case kindSQLServer:
		return hinted(mrn.Asset("Table", "SQL Server", ref.Database, ref.Schema, ref.Name), ref.Server, "1433"), ref.Database != "" && ref.Schema != ""
	case kindPostgreSQL:
		return hinted(mrn.Asset("Table", "PostgreSQL", ref.Database, ref.Schema, ref.Name), ref.Server, "5432"), ref.Database != "" && ref.Schema != ""
	case kindMySQL:
		// MySQL has no schemas below a database: Power BI's navigation calls the database the schema.
		db := ref.Schema
		if db == "" {
			db = ref.Database
		}
		return hinted(mrn.Asset("Table", "MySQL", db, ref.Name), ref.Server, "3306"), db != ""
	case kindSnowflake:
		return mrn.Asset("Table", "Snowflake", ref.Database, ref.Schema, ref.Name).String(), ref.Database != "" && ref.Schema != ""
	case kindDatabricks:
		return mrn.Asset("Table", "Unity Catalog", ref.Database, ref.Schema, ref.Name).String(), ref.Database != "" && ref.Schema != ""
	case kindBigQuery:
		return mrn.Asset("Table", "BigQuery", ref.Database, ref.Schema, ref.Name).String(), ref.Database != "" && ref.Schema != ""
	}
	return "", false
}

// databaseMRN names the database a datasource instance connects to, for the kinds whose plugin catalogues a Database asset: SQL Server, PostgreSQL and MySQL. Other kinds return false, since a dataflow's scan names no tables and a coarser asset would not exist.
func databaseMRN(datasourceType string, details connectionDetails) (string, bool) {
	if details.Database == "" {
		return "", false
	}
	switch datasourceKind(datasourceType) {
	case kindSQLServer:
		return hinted(mrn.Asset("Database", "SQL Server", details.Database), details.Server, "1433"), true
	case kindPostgreSQL:
		return hinted(mrn.Asset("Database", "PostgreSQL", details.Database), details.Server, "5432"), true
	case kindMySQL:
		return hinted(mrn.Asset("Database", "MySQL", details.Database), details.Server, "3306"), true
	}
	return "", false
}

// datasourceKind maps a scan's datasourceType to a kind.
func datasourceKind(datasourceType string) string {
	switch strings.ToLower(datasourceType) {
	case "sql":
		return kindSQLServer
	case "postgresql":
		return kindPostgreSQL
	case "mysql":
		return kindMySQL
	case "snowflake":
		return kindSnowflake
	case "databricks":
		return kindDatabricks
	case "googlebigquery", "bigquery":
		return kindBigQuery
	}
	return ""
}

// hinted renders m with a host hint built from a Power BI server string, which may carry a port after a colon or a comma (SQL Server's form). An empty server leaves the MRN without a hint.
func hinted(m mrn.MRN, server, defaultPort string) string {
	host := hostPort(server, defaultPort)
	if host == "" {
		return m.String()
	}
	return m.WithHost(host).String()
}

// hostPort lowercases a server string and gives it a port. A SQL Server named instance (host\instance) names no port anyone else could match, so it gets no hint.
func hostPort(server, defaultPort string) string {
	s := strings.ToLower(strings.TrimSpace(server))
	s = strings.TrimPrefix(s, "tcp:")
	if s == "" || strings.ContainsAny(s, `\/ `) {
		return ""
	}
	if h, p, ok := strings.Cut(s, ","); ok {
		return net.JoinHostPort(h, p)
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return net.JoinHostPort(h, p)
	}
	return net.JoinHostPort(s, defaultPort)
}

var (
	// mString is an M text literal, in which a doubled quote is a quote.
	mString = `"((?:[^"]|"")*)"`
	// serverDatabase matches the connectors that take a server and a database.
	serverDatabase = regexp.MustCompile(`\b(Sql\.Database|PostgreSQL\.Database|MySQL\.Database)\s*\(\s*` + mString + `\s*,\s*` + mString)
	// navigators matches the connectors whose tables are reached by navigating Name records.
	navigators = regexp.MustCompile(`\b(Snowflake\.Databases|Databricks\.Catalogs|DatabricksMultiCloud\.Catalogs|GoogleBigQuery\.Database)\s*\(\s*(?:` + mString + `)?`)
	// navigation matches one navigation step, Source{[Name="x",Kind="Table"]}.
	navigation = regexp.MustCompile(`\{\s*\[([^\]]*)\]\s*\}`)
	// field matches one field of a navigation record.
	field = regexp.MustCompile(`(\w+)\s*=\s*` + mString)
	// identifier matches a name an expression may use to refer to a shared expression, bare or as #"quoted name".
	identifier = regexp.MustCompile(`#"((?:[^"]|"")*)"|\b([A-Za-z_][A-Za-z0-9_.]*)\b`)
)

var connectorKinds = map[string]string{
	"Sql.Database":                  kindSQLServer,
	"PostgreSQL.Database":           kindPostgreSQL,
	"MySQL.Database":                kindMySQL,
	"Snowflake.Databases":           kindSnowflake,
	"Databricks.Catalogs":           kindDatabricks,
	"DatabricksMultiCloud.Catalogs": kindDatabricks,
	"GoogleBigQuery.Database":       kindBigQuery,
}

func unquote(s string) string { return strings.ReplaceAll(s, `""`, `"`) }

// parseExpression finds the table one Power Query expression reads, for the connectors Power BI's navigator writes: a server and database connector followed by a Schema and Item step, or a navigating connector followed by Name steps for database (catalog or project), schema and table. A native query, a connector it does not know or an expression with no table step yields false.
func parseExpression(expr string) (tableRef, bool) {
	if m := serverDatabase.FindStringSubmatchIndex(expr); m != nil {
		ref := tableRef{
			Kind:     connectorKinds[expr[m[2]:m[3]]],
			Server:   unquote(expr[m[4]:m[5]]),
			Database: unquote(expr[m[6]:m[7]]),
		}
		for _, step := range steps(expr[m[1]:]) {
			if step["Item"] != "" {
				ref.Schema, ref.Name = step["Schema"], step["Item"]
				return ref, true
			}
		}
		return tableRef{}, false
	}
	if m := navigators.FindStringSubmatchIndex(expr); m != nil {
		ref := tableRef{Kind: connectorKinds[expr[m[2]:m[3]]]}
		if m[4] >= 0 {
			ref.Server = unquote(expr[m[4]:m[5]])
		}
		var names []string
		for _, step := range steps(expr[m[1]:]) {
			if name, ok := step["Name"]; ok {
				names = append(names, name)
			}
		}
		if len(names) < 3 {
			return tableRef{}, false
		}
		ref.Database, ref.Schema, ref.Name = names[0], names[1], names[2]
		return ref, true
	}
	return tableRef{}, false
}

// steps returns the navigation records in expr, in order, each as its fields.
func steps(expr string) []map[string]string {
	var out []map[string]string
	for _, m := range navigation.FindAllStringSubmatch(expr, -1) {
		fields := map[string]string{}
		for _, f := range field.FindAllStringSubmatch(m[1], -1) {
			fields[f[1]] = unquote(f[2])
		}
		out = append(out, fields)
	}
	return out
}

// resolveTable finds the table a model table's source reads. The source may read a shared expression of the model by name instead of a connector, as `Source = Revenues` does, so a source with no connector of its own is resolved through the shared expressions it names, one level deep.
func resolveTable(source string, shared map[string]string) (tableRef, bool) {
	if ref, ok := parseExpression(source); ok {
		return ref, true
	}
	for _, m := range identifier.FindAllStringSubmatch(source, -1) {
		name := m[2]
		if m[1] != "" {
			name = unquote(m[1])
		}
		if expr, ok := shared[name]; ok {
			if ref, ok := parseExpression(expr); ok {
				return ref, true
			}
		}
	}
	return tableRef{}, false
}
