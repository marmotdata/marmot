package cube

import (
	"net"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// warehouse is the data source Cube queries, as the plugin's config describes it with Cube's own settings: CUBEJS_DB_TYPE, CUBEJS_DB_HOST, CUBEJS_DB_PORT and CUBEJS_DB_NAME.
type warehouse struct {
	Type     string
	Host     string
	Port     string
	Database string
}

// warehouseTable is how a table in another system is named: the provider its own plugin uses, the levels of its qualified name and, for systems reached over the network, the host and port Marmot resolves to a zone.
type warehouseTable struct {
	Provider string
	Path     []string
	Host     string
}

// warehouseTableFor maps the table a cube reads, as its generated SQL names it, to the identity the warehouse's own Marmot plugin gives that table. It is the only place warehouse MRN forms live, so a form can be realigned in one spot. It returns false for a name with too few levels to place, or a data source type Marmot has no plugin for.
func warehouseTableFor(w warehouse, tableRef string) (warehouseTable, bool) {
	t := strings.ToLower(strings.TrimSpace(w.Type))
	parts, ok := splitTableName(tableRef, t == "bigquery")
	if !ok {
		return warehouseTable{}, false
	}
	database := strings.TrimSpace(w.Database)

	switch t {
	case "snowflake":
		// Unquoted Snowflake identifiers are stored upper-case; the MRN lowercases them either way. Cube sets no default schema for Snowflake, so a name needs one.
		p, ok := qualify(parts, 3, database)
		return warehouseTable{Provider: "Snowflake", Path: upper(p)}, ok
	case "bigquery":
		// For BigQuery the database setting holds the project, CUBEJS_DB_BQ_PROJECT_ID.
		p, ok := qualify(parts, 3, database)
		return warehouseTable{Provider: "BigQuery", Path: p}, ok
	case "databricks-jdbc":
		// For Databricks the database setting holds the Unity Catalog catalog, CUBEJS_DB_DATABRICKS_CATALOG.
		p, ok := qualify(parts, 3, database)
		return warehouseTable{Provider: "Unity Catalog", Path: p}, ok
	case "postgres":
		p, ok := qualify(parts, 3, database, "public")
		return warehouseTable{Provider: "PostgreSQL", Path: p, Host: hostPort(w, "5432")}, ok
	case "redshift":
		p, ok := qualify(parts, 3, database, "public")
		return warehouseTable{Provider: "Redshift", Path: p, Host: hostPort(w, "5439")}, ok
	case "mssql":
		p, ok := qualify(parts, 3, database, "dbo")
		return warehouseTable{Provider: "SQL Server", Path: p, Host: hostPort(w, "1433")}, ok
	case "mysql":
		p, ok := qualify(parts, 2, database)
		return warehouseTable{Provider: "MySQL", Path: p, Host: hostPort(w, "3306")}, ok
	case "clickhouse":
		p, ok := qualify(parts, 2, database)
		return warehouseTable{Provider: "ClickHouse", Path: p}, ok
	}
	return warehouseTable{}, false
}

// qualify fills the leading levels a name leaves out from the data source's defaults, outermost first, and fails when a needed default is empty or the name has too many levels.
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

// splitTableName splits a table name into its levels, unquoting "double", `backtick` and [bracket] quoted levels. It refuses anything that is not a plain table name. BigQuery names may wrap the whole path in one pair of backticks, so for BigQuery the quotes are dropped before splitting.
func splitTableName(name string, bigQuery bool) ([]string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "{}$\r\n") {
		return nil, false
	}
	if bigQuery {
		name = strings.NewReplacer("`", "", "[", "", "]", "").Replace(name)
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

// tableMRN names a table another plugin owns: in the zone the config gives the warehouse, else with its host as a hint for Marmot to resolve, else with no zone.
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

// hostPort is the lowercase host and port the data source is at, with the type's default port when none is set, or "" without a host.
func hostPort(w warehouse, defaultPort string) string {
	host := strings.ToLower(strings.TrimSpace(w.Host))
	if host == "" {
		return ""
	}
	port := strings.TrimSpace(w.Port)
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
