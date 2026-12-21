package gravitino

import (
	"net"
	"net/url"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Gravitino is a catalog of catalogs: a table it lists under a jdbc-postgresql catalog is a PostgreSQL table, so the plugin names it the way plugins/postgresql does and the two merge. The catalog's provider picks the technology, looked up in the SDK's shared projection table; a provider with no native Marmot plugin keeps Gravitino's own naming.

// provider is the provider string of the assets Gravitino itself owns: metalakes, catalogs, and the schemas, tables, filesets, topics and models of catalogs with no native twin.
const provider = "Gravitino"

// technologies maps a Gravitino catalog provider to the technology name the projection table knows it by. Providers absent here (lakehouse-paimon, lakehouse-hudi, lakehouse-generic, jdbc-oceanbase, fileset, hadoop, model) have no native Marmot plugin to merge with.
var technologies = map[string]string{
	"hive":              "hive",
	"lakehouse-iceberg": "iceberg",
	"jdbc-mysql":        "mysql",
	"jdbc-postgresql":   "postgresql",
	"jdbc-doris":        "doris",
	"jdbc-starrocks":    "starrocks",
	"glue":              "glue",
	"kafka":             "kafka",
}

// defaultPorts fills in the port of a JDBC URL that leaves it out, so the host hint matches the host:port the native plugin binds its zone to.
var defaultPorts = map[string]string{
	"jdbc-postgresql": "5432",
	"jdbc-mysql":      "3306",
	"jdbc-doris":      "9030",
	"jdbc-starrocks":  "9030",
}

// nativeProjection returns the projection for a catalog provider and whether it has a native Marmot plugin.
func nativeProjection(catalogProvider string) (projection.Projection, bool) {
	tech, ok := technologies[strings.ToLower(strings.TrimSpace(catalogProvider))]
	if !ok {
		return projection.Projection{}, false
	}
	return projection.Lookup(tech)
}

// catalogDatabase returns the database level of a catalog's tables: the jdbc-database property, or else the database in the jdbc-url. Only engines whose native MRN starts with the database (PostgreSQL) need it.
func catalogDatabase(cat catalog) string {
	if db := strings.TrimSpace(cat.Properties["jdbc-database"]); db != "" {
		return db
	}
	u := jdbcURL(cat.Properties["jdbc-url"])
	if u == nil {
		return ""
	}
	return strings.Trim(u.Path, "/")
}

// jdbcURL parses a jdbc: URL such as jdbc:postgresql://host:5432/shop, or returns nil.
func jdbcURL(raw string) *url.URL {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "jdbc:") {
		return nil
	}
	u, err := url.Parse(raw[len("jdbc:"):])
	if err != nil || u.Host == "" {
		return nil
	}
	return u
}

// catalogHost returns the host:port of the system a catalog points at, from the property its provider keeps it in, or "" when it holds none. It is passed on as a host hint, which Marmot resolves to the zone of the native plugin that bound the same address.
func catalogHost(cat catalog) string {
	p := strings.ToLower(cat.Provider)
	switch {
	case strings.HasPrefix(p, "jdbc-"):
		u := jdbcURL(cat.Properties["jdbc-url"])
		if u == nil {
			return ""
		}
		if u.Port() == "" && defaultPorts[p] != "" {
			return net.JoinHostPort(u.Hostname(), defaultPorts[p])
		}
		return u.Host
	case p == "hive":
		return firstURIHost(cat.Properties["metastore.uris"])
	case p == "lakehouse-iceberg":
		return firstURIHost(cat.Properties["uri"])
	case p == "kafka":
		first, _, _ := strings.Cut(cat.Properties["bootstrap.servers"], ",")
		return strings.TrimSpace(first)
	}
	return ""
}

func firstURIHost(raw string) string {
	first, _, _ := strings.Cut(raw, ",")
	u, err := url.Parse(strings.TrimSpace(first))
	if err != nil {
		return ""
	}
	return u.Host
}

// storageTarget returns the MRN of the bucket or container a fileset location lives in, using the forms plugins/s3, plugins/gcs and plugins/azureblob give them, or false for a location in a system Marmot has no plugin for, such as HDFS or a local path.
func storageTarget(location string) (mrn.MRN, bool) {
	u, err := url.Parse(strings.TrimSpace(location))
	if err != nil || u.Host == "" {
		return mrn.MRN{}, false
	}
	switch strings.ToLower(u.Scheme) {
	case "s3", "s3a", "s3n":
		p, _ := projection.Lookup("s3")
		return mrn.Asset(p.ContainerType, p.Provider, u.Host), true
	case "gs", "gcs":
		p, _ := projection.Lookup("gcs")
		return mrn.Asset(p.ContainerType, p.Provider, u.Host), true
	case "abfs", "abfss", "wasb", "wasbs":
		// container@account.dfs.core.windows.net
		container := u.User.Username()
		if container == "" {
			return mrn.MRN{}, false
		}
		p, _ := projection.Lookup("adls")
		return mrn.Asset(p.ContainerType, p.Provider, container), true
	}
	return mrn.MRN{}, false
}
