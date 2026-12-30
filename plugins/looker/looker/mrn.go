package looker

import (
	"net"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// warehouseTable is how a table in another system is named: the provider its own plugin uses, the levels of its qualified name and, for systems reached over the network, the host and port Marmot resolves to a zone.
type warehouseTable struct {
	Provider string
	Path     []string
	Host     string
}

// warehouseTableFor maps a view's sql_table_name, read through the Looker connection it runs on, to the identity the warehouse's own Marmot plugin gives that table. It is the only place warehouse MRN forms live, so a form can be realigned in one spot. It returns false for a templated or derived table name, a name with too few levels to place, or a dialect Marmot has no plugin for.
func warehouseTableFor(dialectName string, conn dbConnection, sqlTableName string) (warehouseTable, bool) {
	d := strings.ToLower(dialectName)
	bigQuery := strings.HasPrefix(d, "bigquery")
	parts, ok := splitTableName(sqlTableName, bigQuery)
	if !ok {
		return warehouseTable{}, false
	}
	database := strings.TrimSpace(conn.Database)
	schema := strings.TrimSpace(conn.Schema)

	switch {
	case d == "snowflake":
		// Unquoted Snowflake identifiers are stored upper-case; the MRN lowercases them either way.
		p, ok := qualify(parts, 3, database, schema)
		return warehouseTable{Provider: "Snowflake", Path: upper(p)}, ok
	case bigQuery:
		// A Looker BigQuery connection keeps its project in host and its default dataset in database.
		p, ok := qualify(parts, 3, strings.TrimSpace(conn.Host), database)
		return warehouseTable{Provider: "BigQuery", Path: p}, ok
	case d == "databricks":
		// Unity Catalog names need the catalog, which a Looker connection does not state, so only three-level names are mapped.
		if len(parts) != 3 {
			return warehouseTable{}, false
		}
		return warehouseTable{Provider: "Unity Catalog", Path: parts}, true
	case strings.HasPrefix(d, "postgres"):
		p, ok := qualify(parts, 3, database, orDefault(schema, "public"))
		return warehouseTable{Provider: "PostgreSQL", Path: p, Host: hostPort(conn, "5432")}, ok
	case d == "redshift":
		p, ok := qualify(parts, 3, database, orDefault(schema, "public"))
		return warehouseTable{Provider: "Redshift", Path: p, Host: hostPort(conn, "5439")}, ok
	case strings.HasPrefix(d, "mssql"):
		p, ok := qualify(parts, 3, database, orDefault(schema, "dbo"))
		return warehouseTable{Provider: "SQL Server", Path: p, Host: hostPort(conn, "1433")}, ok
	case strings.HasPrefix(d, "mysql"):
		p, ok := qualify(parts, 2, database)
		return warehouseTable{Provider: "MySQL", Path: p, Host: hostPort(conn, "3306")}, ok
	case strings.HasPrefix(d, "mariadb"):
		p, ok := qualify(parts, 2, database)
		return warehouseTable{Provider: "MariaDB", Path: p, Host: hostPort(conn, "3306")}, ok
	case d == "clickhouse":
		p, ok := qualify(parts, 2, database)
		return warehouseTable{Provider: "ClickHouse", Path: p}, ok
	}
	return warehouseTable{}, false
}

// qualify fills the leading levels a name leaves out from the connection's defaults, outermost first, and fails when a needed default is empty or the name has too many levels.
func qualify(parts []string, levels int, defaults ...string) ([]string, bool) {
	if len(parts) > levels || len(parts) == 0 {
		return nil, false
	}
	missing := levels - len(parts)
	if missing > len(defaults) {
		return nil, false
	}
	fill := defaults[:missing]
	for _, f := range fill {
		if f == "" {
			return nil, false
		}
	}
	return append(append([]string{}, fill...), parts...), true
}

// splitTableName splits a sql_table_name into its levels, unquoting "double", `backtick` and [bracket] quoted levels. It refuses anything that is not a plain table name, such as Liquid templating, a ${} substitution or a subquery. BigQuery names may wrap the whole path in one pair of backticks, so for BigQuery the quotes are dropped before splitting, and its legacy project:dataset.table form is accepted.
func splitTableName(name string, bigQuery bool) ([]string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "{}$\r\n") {
		return nil, false
	}
	if bigQuery {
		name = strings.NewReplacer("`", "", "[", "", "]", "").Replace(name)
		name = strings.Replace(name, ":", ".", 1)
	}
	var parts []string
	var cur strings.Builder
	var closer rune
	for _, r := range name {
		switch {
		case closer != 0:
			if r == closer {
				closer = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '`':
			closer = r
		case r == '[':
			closer = ']'
		case r == '.':
			parts = append(parts, cur.String())
			cur.Reset()
		case strings.ContainsRune("()';, \t", r):
			// Outside quotes these mean an expression or a subquery, not a table name.
			return nil, false
		default:
			cur.WriteRune(r)
		}
	}
	if closer != 0 {
		return nil, false
	}
	parts = append(parts, cur.String())
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
	}
	return parts, true
}

// tableMRN names a table another plugin owns: in the zone the config maps its connection to, else with its host as a hint for Marmot to resolve, else with no zone.
func tableMRN(t warehouseTable, zone string) string {
	m := mrn.Asset("Table", t.Provider, t.Path...)
	if zone != "" {
		return m.WithZone(zone).String()
	}
	if t.Host != "" {
		return m.WithHost(t.Host).String()
	}
	return m.String()
}

// plainHost is a host as its source writes it, cleaned only when it holds more than that.
func plainHost(host string) string {
	if strings.ContainsAny(host, "@?;") {
		return cleanAddress(host, false)
	}
	return host
}

// hostPort is the lowercase host and port a connection points at, with the dialect's default port when it has none, or "" without a host.
func hostPort(conn dbConnection, defaultPort string) string {
	host := strings.ToLower(plainHost(strings.TrimSpace(conn.Host)))
	if host == "" {
		return ""
	}
	port := strings.TrimSpace(conn.Port)
	if port == "" || port == "0" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

func upper(parts []string) []string {
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.ToUpper(p)
	}
	return out
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
