package servicenow

import (
	"net"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// dbEngine is a database engine a ServiceNow database catalog CI can be matched to: the provider its own Marmot plugin uses, the CMDB class of the instance that contains such a catalog and the engine's default port.
type dbEngine struct {
	Provider      string
	InstanceClass string
	DefaultPort   int
}

// catalogEngines maps the CMDB class of a database catalog CI to the engine whose Marmot plugin catalogues that database. It is the only place these forms live. Oracle is left out because the oracle plugin's Database is a schema under a service name, which a catalog CI does not carry, and Snowflake because the CMDB has no class that names a Snowflake database with its account.
var catalogEngines = map[string]dbEngine{
	// ServiceNow models a PostgreSQL database as a "PostgreSQL Schema" CI contained by the instance.
	"cmdb_ci_postgresql_schema": {Provider: "PostgreSQL", InstanceClass: "cmdb_ci_db_postgresql_instance", DefaultPort: 5432},
	"cmdb_ci_db_mysql_catalog":  {Provider: "MySQL", InstanceClass: "cmdb_ci_db_mysql_instance", DefaultPort: 3306},
	"cmdb_ci_db_mssql_database": {Provider: "SQL Server", InstanceClass: "cmdb_ci_db_mssql_instance", DefaultPort: 1433},
}

// isCatalogClass reports whether a CMDB class is a database catalog rather than an instance: one of the mapped catalog classes, or any other class whose name says catalog, such as cmdb_ci_db_ora_catalog.
func isCatalogClass(class string) bool {
	if _, ok := catalogEngines[class]; ok {
		return true
	}
	return strings.Contains(class, "_catalog")
}

// databaseMRN names the database another plugin catalogues for a database catalog CI, given the class and name of the catalog and the class, host and port of the one instance that contains it. It returns false when the pair does not identify one database: an engine Marmot cannot match, an instance of another engine, no host or no name. The host and port travel as a host hint, which Marmot resolves to the zone of the pipeline that reads that server.
func databaseMRN(catalogClass, catalogName, instanceClass, host, port string) (string, bool) {
	engine, ok := catalogEngines[catalogClass]
	if !ok || instanceClass != engine.InstanceClass {
		return "", false
	}
	host = strings.ToLower(strings.TrimSpace(host))
	name := strings.TrimSpace(catalogName)
	if host == "" || name == "" {
		return "", false
	}
	p, err := strconv.Atoi(strings.TrimSpace(port))
	if err != nil || p <= 0 || p > 65535 {
		p = engine.DefaultPort
	}
	return mrn.Asset("Database", engine.Provider, name).WithHost(net.JoinHostPort(host, strconv.Itoa(p))).String(), true
}
