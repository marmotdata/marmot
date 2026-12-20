package hightouch

import (
	"fmt"
	"net"
	"slices"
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

// sourceTable maps a Hightouch source type, the source's configuration and the table a table model reads to the identity the warehouse's own Marmot plugin gives that table. It is the only place warehouse MRN forms live, so a form can be realigned in one spot. The table name may carry its schema, or its database and schema, as Hightouch's table selector writes it. It returns false for source types Marmot has no plugin for, or when the configuration lacks the top level of the name.
func sourceTable(sourceType string, cfg map[string]any, table string) (warehouseTable, bool) {
	parts := splitName(table)
	if len(parts) == 0 || len(parts) > 3 {
		return warehouseTable{}, false
	}
	// qualify fills in the levels the name leaves out from the source's own database and schema.
	qualify := func(database, schema string) []string {
		switch len(parts) {
		case 3:
			return parts
		case 2:
			return []string{database, parts[0], parts[1]}
		}
		return []string{database, schema, parts[0]}
	}
	complete := func(path []string) bool {
		for _, p := range path {
			if p == "" {
				return false
			}
		}
		return true
	}

	var t warehouseTable
	switch strings.ToLower(sourceType) {
	case "snowflake":
		t = warehouseTable{Provider: "Snowflake", Path: qualify(str(cfg, "database"), orDefault(str(cfg, "schema"), "PUBLIC"))}
	case "bigquery":
		// BigQuery quotes a whole path in one pair of backticks, so the dots inside are still separators.
		if len(parts) == 1 && strings.Contains(parts[0], ".") {
			if parts = strings.Split(parts[0], "."); len(parts) > 3 || slices.Contains(parts, "") {
				return warehouseTable{}, false
			}
		}
		project := firstStr(cfg, "project", "projectId", "project_id")
		t = warehouseTable{Provider: "BigQuery", Path: qualify(project, firstStr(cfg, "dataset", "schema"))}
	case "databricks":
		t = warehouseTable{Provider: "Unity Catalog", Path: qualify(str(cfg, "catalog"), orDefault(str(cfg, "schema"), "default"))}
	case "redshift":
		t = warehouseTable{Provider: "Redshift", Path: qualify(str(cfg, "database"), orDefault(str(cfg, "schema"), "public")), Host: hostPort(cfg, 5439)}
	case "postgres", "postgresql":
		t = warehouseTable{Provider: "PostgreSQL", Path: qualify(str(cfg, "database"), orDefault(str(cfg, "schema"), "public")), Host: hostPort(cfg, 5432)}
	case "mysql":
		// MySQL has no level between database and table, so a schema in the name is the database.
		var path []string
		switch len(parts) {
		case 1:
			path = []string{str(cfg, "database"), parts[0]}
		case 2:
			path = parts
		default:
			return warehouseTable{}, false
		}
		t = warehouseTable{Provider: "MySQL", Path: path, Host: hostPort(cfg, 3306)}
	default:
		return warehouseTable{}, false
	}
	return t, complete(t.Path)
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

// dbtModelMRN is the MRN the dbt plugin gives the dbt model a Hightouch dbt model is built on: its database, schema and name, in the dbt pipeline's zone. It returns "" when Hightouch gives no model name.
func dbtModelMRN(ref *dbtRef, zone string) string {
	if ref == nil || strings.TrimSpace(ref.Name) == "" {
		return ""
	}
	var path []string
	for _, p := range []string{ref.Database, ref.Schema, ref.Name} {
		if p = strings.TrimSpace(p); p != "" {
			path = append(path, p)
		}
	}
	return mrn.Asset("Model", "DBT", path...).WithZone(zone).String()
}

// splitName splits a dotted table name into its levels, keeping dots inside double quotes, backticks or brackets and dropping the quotes.
func splitName(name string) []string {
	var parts []string
	var cur strings.Builder
	var quote rune
	for _, r := range strings.TrimSpace(name) {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '"' || r == '`':
			quote = r
		case r == '[':
			quote = ']'
		case r == '.':
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	parts = append(parts, strings.TrimSpace(cur.String()))
	for _, p := range parts {
		if p == "" {
			return nil
		}
	}
	return parts
}

// str reads a string setting from a Hightouch configuration object.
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

// hostPort is the lowercase host and port a configuration points at, with the engine's default port when it gives none, or "" without a host. Hightouch sends the port as a string.
func hostPort(cfg map[string]any, defaultPort int) string {
	host := strings.ToLower(firstStr(cfg, "host", "hostname", "server"))
	if host == "" {
		return ""
	}
	port := str(cfg, "port")
	if port == "" || port == "0" {
		port = fmt.Sprint(defaultPort)
	}
	return net.JoinHostPort(host, port)
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
