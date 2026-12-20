package census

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

// tableRef is the table a Census table sync reads, as Census names it.
type tableRef struct {
	Catalog string
	Schema  string
	Name    string
}

// sourceTable maps a Census source type, the source's connection details and the table a sync reads to the identity the warehouse's own Marmot plugin gives that table. It is the only place warehouse MRN forms live, so a form can be realigned in one spot. Census names every table by catalog, schema and name; an empty catalog falls back to the connection's database, project or catalog. It returns false for source types Marmot has no plugin for, or when a level of the name is missing.
func sourceTable(sourceType string, cfg map[string]any, ref tableRef) (warehouseTable, bool) {
	catalog, schema, name := strings.TrimSpace(ref.Catalog), strings.TrimSpace(ref.Schema), strings.TrimSpace(ref.Name)
	orCfg := func(v string, keys ...string) string {
		if v != "" {
			return v
		}
		return firstStr(cfg, keys...)
	}

	var t warehouseTable
	switch strings.ToLower(sourceType) {
	case "snowflake":
		t = warehouseTable{Provider: "Snowflake", Path: []string{orCfg(catalog, "database"), schema, name}}
	case "bigquery", "big_query", "google_bigquery":
		t = warehouseTable{Provider: "BigQuery", Path: []string{orCfg(catalog, "project_id", "project"), schema, name}}
	case "databricks":
		t = warehouseTable{Provider: "Unity Catalog", Path: []string{orCfg(catalog, "catalog"), schema, name}}
	case "redshift":
		t = warehouseTable{Provider: "Redshift", Path: []string{orCfg(catalog, "database"), schema, name}, Host: hostPort(cfg, 5439)}
	case "postgres", "postgresql":
		t = warehouseTable{Provider: "PostgreSQL", Path: []string{orCfg(catalog, "database"), schema, name}, Host: hostPort(cfg, 5432)}
	case "mysql":
		// MySQL has no level between database and table: Census's schema is the database, and its catalog is always "def".
		t = warehouseTable{Provider: "MySQL", Path: []string{orCfg(schema, "database"), name}, Host: hostPort(cfg, 3306)}
	default:
		return warehouseTable{}, false
	}
	for _, p := range t.Path {
		if p == "" {
			return warehouseTable{}, false
		}
	}
	return t, true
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

// str reads a string setting from a Census connection's details.
func str(cfg map[string]any, key string) string {
	switch v := cfg[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func firstStr(cfg map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := str(cfg, k); v != "" {
			return v
		}
	}
	return ""
}

// hostKeys may name a connection's host, in priority order.
var hostKeys = []string{"host", "hostname", "server_hostname", "server"}

// hostPort is the lowercase host and port a connection points at, with the engine's default port when it gives none, or "" without a host.
func hostPort(cfg map[string]any, defaultPort int) string {
	host := strings.ToLower(firstStr(cfg, hostKeys...))
	if host == "" {
		return ""
	}
	port := str(cfg, "port")
	if port == "" || port == "0" {
		port = fmt.Sprint(defaultPort)
	}
	return net.JoinHostPort(host, port)
}
