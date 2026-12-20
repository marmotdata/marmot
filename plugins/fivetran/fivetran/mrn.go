package fivetran

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// warehouseTable is how a table in another system is named: the provider its own plugin uses, the levels of its qualified name and, for systems reached over the network, the host and port Marmot resolves to a zone.
type warehouseTable struct {
	Provider string
	Path     []string
	Host     string
}

// destinationTable maps a Fivetran destination service and the destination schema and table a connection writes to the identity the warehouse's own Marmot plugin gives that table. It is the only place destination MRN forms live, so a form can be realigned in one spot. It returns false for destination services Marmot has no plugin for.
func destinationTable(service string, cfg map[string]any, schema, table string) (warehouseTable, bool) {
	switch service {
	case "snowflake":
		// Fivetran creates unquoted identifiers, which Snowflake stores upper-case.
		return warehouseTable{Provider: "Snowflake", Path: []string{strings.ToUpper(str(cfg, "database")), strings.ToUpper(schema), strings.ToUpper(table)}}, str(cfg, "database") != ""
	case "big_query", "managed_big_query":
		return warehouseTable{Provider: "BigQuery", Path: []string{str(cfg, "project_id"), schema, table}}, str(cfg, "project_id") != ""
	case "databricks":
		return warehouseTable{Provider: "Unity Catalog", Path: []string{str(cfg, "catalog"), schema, table}}, str(cfg, "catalog") != ""
	case "postgres_warehouse", "postgres_rds_warehouse", "postgres_gcp_warehouse", "aurora_postgres_warehouse", "azure_postgres_warehouse":
		return warehouseTable{Provider: "PostgreSQL", Path: []string{str(cfg, "database"), schema, table}, Host: hostPort(cfg, "host", "port", 5432)}, str(cfg, "database") != ""
	case "redshift":
		return warehouseTable{Provider: "Redshift", Path: []string{str(cfg, "database"), schema, table}, Host: hostPort(cfg, "host", "port", 5439)}, str(cfg, "database") != ""
	case "sql_server_warehouse", "sql_server_rds_warehouse", "azure_sql_database", "azure_sql_managed_db_warehouse":
		return warehouseTable{Provider: "SQL Server", Path: []string{str(cfg, "database"), schema, table}, Host: hostPort(cfg, "host", "port", 1433)}, str(cfg, "database") != ""
	case "mysql_warehouse", "mysql_rds_warehouse", "aurora_warehouse":
		// A Fivetran schema in MySQL is a database.
		return warehouseTable{Provider: "MySQL", Path: []string{schema, table}, Host: hostPort(cfg, "host", "port", 3306)}, true
	case "maria_warehouse", "maria_rds_warehouse":
		return warehouseTable{Provider: "MariaDB", Path: []string{schema, table}, Host: hostPort(cfg, "host", "port", 3306)}, true
	case "clickhouse":
		// A Fivetran schema in ClickHouse is a database.
		return warehouseTable{Provider: "ClickHouse", Path: []string{schema, table}}, true
	}
	return warehouseTable{}, false
}

// sourceTable maps a database connection's service, its config and the source schema and table it reads to the identity the source's own Marmot plugin gives the table. It returns false for services that are not databases Marmot catalogues, such as SaaS applications.
func sourceTable(service string, cfg map[string]any, schema, table string) (warehouseTable, bool) {
	switch service {
	case "postgres", "postgres_rds", "aurora_postgres", "google_cloud_postgresql", "azure_postgres", "heroku_postgres":
		return warehouseTable{Provider: "PostgreSQL", Path: []string{str(cfg, "database"), schema, table}, Host: hostPort(cfg, "host", "port", 5432)}, str(cfg, "database") != ""
	case "mysql", "mysql_rds", "aurora", "google_cloud_mysql", "mysql_azure":
		return warehouseTable{Provider: "MySQL", Path: []string{schema, table}, Host: hostPort(cfg, "host", "port", 3306)}, true
	case "maria", "maria_rds", "maria_azure":
		return warehouseTable{Provider: "MariaDB", Path: []string{schema, table}, Host: hostPort(cfg, "host", "port", 3306)}, true
	case "sql_server", "sql_server_rds", "azure_sql_db", "azure_sql_managed_db":
		return warehouseTable{Provider: "SQL Server", Path: []string{str(cfg, "database"), schema, table}, Host: hostPort(cfg, "host", "port", 1433)}, str(cfg, "database") != ""
	case "snowflake_db":
		return warehouseTable{Provider: "Snowflake", Path: []string{strings.ToUpper(str(cfg, "database")), strings.ToUpper(schema), strings.ToUpper(table)}}, str(cfg, "database") != ""
	}
	return warehouseTable{}, false
}

// tableMRN names a table another plugin owns: in the zone the config maps it to, else with its host as a hint for Marmot to resolve, else with no zone.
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

// str reads a string setting from a Fivetran config object.
func str(cfg map[string]any, key string) string {
	switch v := cfg[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// hostPort is the lowercase host and port a config points at, with the service's default port when the config has none, or "" without a host.
func hostPort(cfg map[string]any, hostKey, portKey string, defaultPort int) string {
	host := strings.ToLower(str(cfg, hostKey))
	if host == "" {
		return ""
	}
	port := str(cfg, portKey)
	if port == "" || port == "0" {
		port = fmt.Sprint(defaultPort)
	}
	return net.JoinHostPort(host, port)
}
