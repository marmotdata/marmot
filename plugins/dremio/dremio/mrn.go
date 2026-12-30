package dremio

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// nativeAsset is how an object in the system behind a Dremio source is named by that system's own Marmot plugin: the asset type, the provider, the levels of its qualified name and, for systems reached over the network, the host and port Marmot resolves to a zone.
type nativeAsset struct {
	Type     string
	Provider string
	Path     []string
	Host     string
}

// nativeTable maps a table in a Dremio source to the asset the source system's own plugin gives it, from the source's type and config and the table's path below the source. It is the only place these MRN forms live, so a form can be realigned in one spot. It returns false for source types Marmot has no plugin for, and for paths it cannot place.
func nativeTable(sourceType string, cfg map[string]any, rel []string) (nativeAsset, bool) {
	n := len(rel)
	if n == 0 {
		return nativeAsset{}, false
	}
	table := func(provider string, path ...string) (nativeAsset, bool) {
		for _, p := range path {
			if p == "" {
				return nativeAsset{}, false
			}
		}
		return nativeAsset{Type: "Table", Provider: provider, Path: path}, true
	}
	withHost := func(a nativeAsset, ok bool, host string) (nativeAsset, bool) {
		a.Host = host
		return a, ok
	}
	switch sourceType {
	case "POSTGRES":
		// Dremio lists a PostgreSQL source's schemas under it; the database is the source's.
		if n != 2 {
			return nativeAsset{}, false
		}
		a, ok := table("PostgreSQL", str(cfg, "databaseName"), rel[0], rel[1])
		return withHost(a, ok, hostPort(cfg, "hostname", "port", 5432))
	case "MYSQL":
		if n != 2 {
			return nativeAsset{}, false
		}
		a, ok := table("MySQL", rel[0], rel[1])
		return withHost(a, ok, hostPort(cfg, "hostname", "port", 3306))
	case "MSSQL":
		// Dremio lists databases, then schemas, under a SQL Server source.
		if len(rel) != 3 {
			return nativeAsset{}, false
		}
		a, ok := table("SQL Server", rel[0], rel[1], rel[2])
		return withHost(a, ok, hostPort(cfg, "hostname", "port", 1433))
	case "ORACLE":
		if n != 2 {
			return nativeAsset{}, false
		}
		a, ok := table("Oracle", str(cfg, "instance"), rel[0], rel[1])
		return withHost(a, ok, hostPort(cfg, "hostname", "port", 1521))
	case "REDSHIFT":
		host, db := jdbcHostDatabase(str(cfg, "connectionString"), 5439)
		if n != 2 {
			return nativeAsset{}, false
		}
		a, ok := table("Redshift", db, rel[0], rel[1])
		return withHost(a, ok, host)
	case "SNOWFLAKE":
		// Snowflake stores unquoted names upper-case; MRNs are lower-cased, so either matches.
		if len(rel) == 3 {
			return table("Snowflake", rel[0], rel[1], rel[2])
		}
		if len(rel) == 2 {
			return table("Snowflake", str(cfg, "database"), rel[0], rel[1])
		}
		return nativeAsset{}, false
	case "HIVE", "HIVE3":
		if n != 2 {
			return nativeAsset{}, false
		}
		a, ok := table("Hive", rel[0], rel[1])
		return withHost(a, ok, hostPort(cfg, "hostname", "port", 9083))
	case "AWSGLUE":
		if n != 2 {
			return nativeAsset{}, false
		}
		return table("Glue", rel[0], rel[1])
	case "NESSIE", "RESTCATALOG", "SNOWFLAKEOPENCATALOG":
		// Iceberg catalogs: namespaces then the table, named as the iceberg plugin names them.
		if n < 2 {
			return nativeAsset{}, false
		}
		endpoint := str(cfg, "nessieEndpoint")
		if endpoint == "" {
			endpoint = str(cfg, "restEndpointUri")
		}
		a, ok := table("Iceberg", rel...)
		return withHost(a, ok, urlHostPort(endpoint))
	case "UNITY":
		if n != 2 {
			return nativeAsset{}, false
		}
		return table("Unity Catalog", str(cfg, "unityCatalog"), rel[0], rel[1])
	case "S3":
		return nativeAsset{Type: "Bucket", Provider: "S3", Path: []string{rel[0]}}, true
	case "GCS":
		return nativeAsset{Type: "Bucket", Provider: "GCS", Path: []string{rel[0]}}, true
	case "AZURE_STORAGE":
		return nativeAsset{Type: "Container", Provider: "AzureBlob", Path: []string{rel[0]}}, true
	case "ELASTIC":
		// An index, and below it a mapping type on older clusters.
		return withHost(nativeAsset{Type: "Table", Provider: "elasticsearch", Path: []string{rel[0]}}, true, firstHost(cfg, 9200))
	case "MONGO":
		if n != 2 {
			return nativeAsset{}, false
		}
		return withHost(nativeAsset{Type: "Collection", Provider: "MongoDB", Path: []string{rel[0], rel[1]}}, true, firstHost(cfg, 27017))
	}
	return nativeAsset{}, false
}

// nativeMRN names an asset another plugin owns: in the zone the config maps the source to, else with its host as a hint for Marmot to resolve, else with no zone.
func nativeMRN(a nativeAsset, zone string) string {
	m := mrn.Asset(a.Type, a.Provider, a.Path...)
	if zone != "" {
		return m.WithZone(zone).String()
	}
	if a.Host != "" {
		return m.WithHost(a.Host).String()
	}
	return m.String()
}

// str reads a string setting from a source config.
func str(cfg map[string]any, key string) string {
	switch v := cfg[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// plainHost is a host as its source writes it, cleaned only when it holds more than that.
func plainHost(host string) string {
	if strings.ContainsAny(host, "@?;") {
		return cleanAddress(host, false)
	}
	return host
}

// hostPort is the lowercase host and port a config points at, with the default port when the config has none, or "" without a host.
func hostPort(cfg map[string]any, hostKey, portKey string, defaultPort int) string {
	host := strings.ToLower(plainHost(str(cfg, hostKey)))
	if host == "" {
		return ""
	}
	port := str(cfg, portKey)
	if port == "" || port == "0" {
		port = strconv.Itoa(defaultPort)
	}
	return net.JoinHostPort(host, port)
}

// firstHost is the first entry of a hostList setting.
func firstHost(cfg map[string]any, defaultPort int) string {
	list, _ := cfg["hostList"].([]any)
	if len(list) == 0 {
		return ""
	}
	entry, _ := list[0].(map[string]any)
	return hostPort(entry, "hostname", "port", defaultPort)
}

// urlHostPort is the host and port of an http or https URL.
func urlHostPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// jdbcHostDatabase reads the host, port and database from a JDBC URL such as jdbc:redshift://host:5439/dev.
func jdbcHostDatabase(raw string, defaultPort int) (string, string) {
	rest, ok := strings.CutPrefix(raw, "jdbc:")
	if !ok {
		return "", ""
	}
	u, err := url.Parse(rest)
	if err != nil || u.Hostname() == "" {
		return "", ""
	}
	port := u.Port()
	if port == "" {
		port = fmt.Sprint(defaultPort)
	}
	db := strings.Trim(u.Path, "/")
	if i := strings.IndexAny(db, ";?"); i >= 0 {
		db = db[:i]
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port), db
}

// sourceConfigKeys are the source settings copied into a source's metadata: where it points and how it is laid out, never credentials. Anything else Dremio returns stays out.
var sourceConfigKeys = []string{
	"hostname", "port", "databaseName", "database", "instance", "authDatabase", "projectId", "accountName",
	"rootPath", "path", "externalBucketList", "regionNameSelection", "nessieEndpoint", "restEndpointUri",
	"unityCatalog", "storageType", "awsRootPath", "snowflakeOpenCatalogWarehouse",
}

// sourceConfigMetadata keeps the settings in sourceConfigKeys, plus the host and port of each hostList entry and a JDBC connection string without its parameters.
func sourceConfigMetadata(cfg map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range sourceConfigKeys {
		switch v := cfg[k].(type) {
		case string:
			if k == "nessieEndpoint" || k == "restEndpointUri" {
				v = cleanAddress(v, true)
			} else if k == "hostname" {
				v = plainHost(v)
			}
			if v != "" && !strings.Contains(v, "$DREMIO_") {
				out[k] = v
			}
		case json.Number:
			out[k] = v.String()
		case []any:
			var items []any
			for _, item := range v {
				if s, ok := item.(string); ok {
					items = append(items, s)
				}
			}
			if len(items) > 0 {
				out[k] = items
			}
		}
	}
	if list, ok := cfg["hostList"].([]any); ok {
		var hosts []any
		for _, item := range list {
			entry, _ := item.(map[string]any)
			if h := hostPort(entry, "hostname", "port", 0); h != "" {
				hosts = append(hosts, strings.TrimSuffix(h, ":0"))
			}
		}
		if len(hosts) > 0 {
			out["hosts"] = hosts
		}
	}
	if raw := str(cfg, "connectionString"); raw != "" {
		if host, db := jdbcHostDatabase(raw, 0); host != "" {
			out["host"] = strings.TrimSuffix(host, ":0")
			if db != "" {
				out["database"] = db
			}
		}
	}
	return out
}
