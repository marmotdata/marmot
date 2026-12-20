package lightdash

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

// relation is the table a Lightdash table reads: the database, schema and name dbt built it under.
type relation struct {
	Database, Schema, Name string
}

// tableRelation reads where an explore's table lives. The name is the last level of sqlTable, which carries a dbt alias, and the database and schema fall back to the levels before it.
func tableRelation(t compiledTable, bigQuery bool) (relation, bool) {
	r := relation{Database: strings.TrimSpace(t.Database), Schema: strings.TrimSpace(t.Schema)}
	if strings.TrimSpace(t.SQLTable) == "" {
		r.Name = orDefault(t.OriginalName, t.Name)
		return r, r.Name != ""
	}
	parts, ok := splitTableName(t.SQLTable, bigQuery)
	if !ok {
		return relation{}, false
	}
	r.Name = parts[len(parts)-1]
	if len(parts) >= 2 && r.Schema == "" {
		r.Schema = parts[len(parts)-2]
	}
	if len(parts) >= 3 && r.Database == "" {
		r.Database = parts[len(parts)-3]
	}
	return r, true
}

// warehouseTableFor maps a table an explore reads, on the project's warehouse connection, to the identity the warehouse's own Marmot plugin gives that table. It is the only place warehouse MRN forms live, so a form can be realigned in one spot. It returns false for a warehouse type Marmot has no plugin for or a name with a level missing.
func warehouseTableFor(warehouseType string, conn warehouseConnection, r relation) (warehouseTable, bool) {
	db, schema, name := r.Database, r.Schema, r.Name
	if name == "" {
		return warehouseTable{}, false
	}
	need := func(levels ...string) bool {
		for _, l := range levels {
			if l == "" {
				return false
			}
		}
		return true
	}
	switch strings.ToLower(strings.TrimSpace(warehouseType)) {
	case "snowflake":
		return warehouseTable{Provider: "Snowflake", Path: []string{db, schema, name}}, need(db, schema)
	case "bigquery":
		return warehouseTable{Provider: "BigQuery", Path: []string{db, schema, name}}, need(db, schema)
	case "databricks":
		// Unity Catalog names start with the catalog, which dbt calls the database.
		return warehouseTable{Provider: "Unity Catalog", Path: []string{db, schema, name}}, need(db, schema)
	case "postgres":
		return warehouseTable{Provider: "PostgreSQL", Path: []string{db, schema, name}, Host: hostPort(conn, "5432")}, need(db, schema)
	case "redshift":
		return warehouseTable{Provider: "Redshift", Path: []string{db, schema, name}, Host: hostPort(conn, "5439")}, need(db, schema)
	case "trino":
		return warehouseTable{Provider: "Trino", Path: []string{db, schema, name}}, need(db, schema)
	case "clickhouse":
		// dbt-clickhouse puts the ClickHouse database in schema.
		return warehouseTable{Provider: "ClickHouse", Path: []string{schema, name}}, need(schema)
	case "athena":
		// dbt-athena's database is the data catalog and its schema the Glue database; the Glue plugin leaves out the default catalog.
		if !need(schema) {
			return warehouseTable{}, false
		}
		if db == "" || strings.EqualFold(db, "awsdatacatalog") {
			return warehouseTable{Provider: "Glue", Path: []string{schema, name}}, true
		}
		return warehouseTable{Provider: "Glue", Path: []string{db, schema, name}}, true
	case "duckdb":
		return warehouseTable{Provider: "DuckDB", Path: []string{db, schema, name}}, need(db, schema)
	}
	return warehouseTable{}, false
}

// dbtModelMRN is the MRN the dbt plugin gives the model a table was built from: Model, DBT, and the database, schema and relation name it is built into, in the dbt plugin's zone.
func dbtModelMRN(r relation, zone string) string {
	m := mrn.Asset("Model", "DBT", nonEmpty(r.Database, r.Schema, r.Name)...)
	if zone != "" {
		m = m.WithZone(zone)
	}
	return m.String()
}

// tableMRN names a table another plugin owns: in the configured warehouse zone, else with its host as a hint for Marmot to resolve, else with no zone.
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

// splitTableName splits a relation name into its levels, unquoting "double" and `backtick` quoted levels. It refuses anything that is not a plain table name, such as a subquery. BigQuery names may wrap the whole path in one pair of backticks, so for BigQuery the quotes are dropped before splitting.
func splitTableName(name string, bigQuery bool) ([]string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "{}$\r\n") {
		return nil, false
	}
	if bigQuery {
		name = strings.ReplaceAll(name, "`", "")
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
	if len(parts) > 3 {
		return nil, false
	}
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
	}
	return parts, true
}

// hostPort is the lowercase host and port a connection points at, with the warehouse's default port when it has none, or "" without a host.
func hostPort(conn warehouseConnection, defaultPort string) string {
	host := strings.ToLower(strings.TrimSpace(conn.hostName()))
	if host == "" {
		return ""
	}
	port := conn.portString()
	if port == "" || port == "0" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

func nonEmpty(levels ...string) []string {
	kept := make([]string, 0, len(levels))
	for _, l := range levels {
		if l != "" {
			kept = append(kept, l)
		}
	}
	return kept
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
