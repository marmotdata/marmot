package stripe

import (
	"net"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// Warehouses Stripe Data Pipeline delivers to.
const (
	warehouseSnowflake  = "snowflake"
	warehouseRedshift   = "redshift"
	warehouseDatabricks = "databricks"

	redshiftDefaultPort = 5439
)

var warehouses = []string{warehouseSnowflake, warehouseRedshift, warehouseDatabricks}

// warehouseTable is how a table in a warehouse is named: the provider its own Marmot plugin uses, the levels of its qualified name and, for Redshift, the host and port Marmot can resolve to a zone.
type warehouseTable struct {
	Provider string
	Path     []string
	Host     string
}

// destinationTable maps the Data Pipeline destination a config names and one Stripe object to the identity the warehouse's own plugin gives the table the pipeline writes. It is the only place warehouse MRN forms live: Snowflake as database.schema.table, Redshift as database.schema.table with the cluster's host as a hint, Databricks as the Unity Catalog catalog.schema.table.
func destinationTable(dp DataPipelineConfig, object string) (warehouseTable, bool) {
	table := pipelineTable(object)
	switch dp.Warehouse {
	case warehouseSnowflake:
		// Data Pipeline creates unquoted identifiers, which Snowflake stores upper-case.
		return warehouseTable{Provider: "Snowflake", Path: []string{strings.ToUpper(dp.Database), strings.ToUpper(dp.Schema), strings.ToUpper(table)}}, true
	case warehouseRedshift:
		return warehouseTable{Provider: "Redshift", Path: []string{dp.Database, dp.Schema, table}, Host: hostPort(dp.Host, redshiftDefaultPort)}, true
	case warehouseDatabricks:
		return warehouseTable{Provider: "Unity Catalog", Path: []string{dp.Database, dp.Schema, table}}, true
	}
	return warehouseTable{}, false
}

// tableMRN names a warehouse table: in the zone the config gives, else with its host as a hint for Marmot to resolve, else with no zone.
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

// hostPort is a lowercase host with the default port added when it has none, or "" without a host.
func hostPort(host string, defaultPort int) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		return net.JoinHostPort(h, p)
	}
	return net.JoinHostPort(host, strconv.Itoa(defaultPort))
}
