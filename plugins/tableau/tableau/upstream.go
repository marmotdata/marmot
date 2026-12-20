package tableau

import (
	"net"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// upstreamTableMRN is the one place a Tableau database table becomes the MRN the owning system's Marmot plugin gives that table, so lineage lands on the asset that plugin catalogues. connectionType is Tableau's connection class, database the Tableau database's name, schema and table the table's own; host and port are the database server's when Tableau reports one, and become a host hint so Marmot picks the zone that owns that server. It returns "" for a connection type Marmot has no plugin rule for, and for a table with no name.
//
// Each rule follows the owning plugin: PostgreSQL, SQL Server, Redshift, Snowflake and BigQuery name database (project for BigQuery), schema (dataset) and table; MySQL and MariaDB name database and table, where Tableau's schema is empty or the database itself; Oracle names service, owner and table; Databricks tables are named as plugins/unitycatalog names them, catalog, schema and table under "Unity Catalog"; Athena tables are named as plugins/glue names them, database and table.
func upstreamTableMRN(connectionType, database, schema, table, host string, port int) string {
	if table == "" {
		return ""
	}
	var (
		provider    string
		path        []string
		defaultPort int
	)
	switch strings.ToLower(connectionType) {
	case "postgres":
		provider, path, defaultPort = "PostgreSQL", levels(database, schema, table), 5432
	case "sqlserver", "azure_sql_db":
		provider, path, defaultPort = "SQL Server", levels(database, schema, table), 1433
	case "redshift":
		provider, path, defaultPort = "Redshift", levels(database, schema, table), 5439
	case "mysql":
		provider, path, defaultPort = "MySQL", levels(firstOf(schema, database), table), 3306
	case "maria":
		provider, path, defaultPort = "MariaDB", levels(firstOf(schema, database), table), 3306
	case "oracle":
		provider, path, defaultPort = "Oracle", levels(database, schema, table), 1521
	case "snowflake":
		// Snowflake's identifiers are compared as stored; MRNs are lower case, so case never splits a table in two.
		provider, path = "Snowflake", levels(database, schema, table)
	case "bigquery":
		provider, path = "BigQuery", levels(database, schema, table)
	case "databricks":
		provider, path = "Unity Catalog", levels(database, schema, table)
	case "athena", "awsathena":
		provider, path = "Glue", levels(schema, table)
	default:
		return ""
	}
	m := mrn.Asset("Table", provider, path...)
	if defaultPort != 0 && host != "" {
		if port == 0 {
			port = defaultPort
		}
		m = m.WithHost(net.JoinHostPort(strings.ToLower(host), strconv.Itoa(port)))
	}
	return m.String()
}

// levels drops empty parts, so a table Tableau reports without a schema is named by what it has.
func levels(parts ...string) []string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return kept
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// tableMRN maps a Metadata API table through upstreamTableMRN.
func tableMRN(t gqlTable) string {
	connectionType := t.ConnectionType
	database, host, port := "", "", 0
	if t.Database != nil {
		database = t.Database.Name
		host = t.Database.HostName
		if t.Database.Port != nil {
			port = *t.Database.Port
		}
		if connectionType == "" {
			connectionType = t.Database.ConnectionType
		}
	}
	return upstreamTableMRN(connectionType, database, unbracket(t.Schema), unbracket(t.Name), host, port)
}

// unbracket strips the square brackets Tableau puts around some identifiers, such as [dbo].
func unbracket(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		return s[1 : len(s)-1]
	}
	return s
}
