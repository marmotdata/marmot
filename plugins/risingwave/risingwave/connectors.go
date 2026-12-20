package risingwave

import (
	"encoding/json"
	"net"
	"net/url"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// dataset is one Kafka topic, table, bucket or index outside RisingWave that a source reads or a sink writes. Provider and Path follow the plugin that catalogues the technology, so the edge reaches the asset it made. Host is the lowercase host:port the connector names, empty when it names none; Marmot resolves it to the zone that owns the address.
type dataset struct {
	Type     string
	Provider string
	Path     []string
	Host     string
}

// connectorDataset maps a source's or sink's connector and WITH properties to the identity the external system's own Marmot plugin gives the object. It is the only place those MRN forms live, so a form can be realigned in one spot. It returns false for connectors Marmot has no plugin for, and for settings that do not name one object, such as an Elasticsearch sink that picks its index per row.
func connectorDataset(connector string, props map[string]string) (dataset, bool) {
	p := func(key string) string { return strings.TrimSpace(props[key]) }
	switch strings.ToLower(connector) {
	case "kafka":
		// The kafka plugin names a topic by its name alone, the cluster being the zone; its zone bindings carry each broker with port 9092 when none is given.
		if p("topic") == "" {
			return dataset{}, false
		}
		first, _, _ := strings.Cut(p("properties.bootstrap.server"), ",")
		return dataset{Type: "Topic", Provider: "Kafka", Path: []string{p("topic")}, Host: hostPort(first, "", "9092")}, true

	case "postgres":
		if p("database") == "" || p("table") == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "PostgreSQL", Path: []string{p("database"), orDefault(p("schema"), "public"), p("table")}, Host: hostPort(p("host"), p("port"), "5432")}, true

	case "postgres-cdc":
		if p("database.name") == "" || p("table.name") == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "PostgreSQL", Path: []string{p("database.name"), orDefault(p("schema.name"), "public"), p("table.name")}, Host: hostPort(p("hostname"), p("port"), "5432")}, true

	case "mysql-cdc":
		if p("database.name") == "" || p("table.name") == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "MySQL", Path: []string{p("database.name"), p("table.name")}, Host: hostPort(p("hostname"), p("port"), "3306")}, true

	case "jdbc":
		return jdbcDataset(p("jdbc.url"), p("schema.name"), p("table.name"))

	case "iceberg":
		if p("database.name") == "" || p("table.name") == "" {
			return dataset{}, false
		}
		// The iceberg plugin names a table by its namespace levels and name, and binds a REST catalog's host to its zone.
		path := append(strings.Split(p("database.name"), "."), p("table.name"))
		host := ""
		if strings.EqualFold(p("catalog.type"), "rest") {
			host = urlHostPort(p("catalog.uri"), "")
		}
		return dataset{Type: "Table", Provider: "Iceberg", Path: path, Host: host}, true

	case "s3", "s3_v2", "snowflake":
		// The snowflake connector writes files to an S3 bucket a Snowpipe loads, and names no Snowflake table.
		if p("s3.bucket_name") == "" {
			return dataset{}, false
		}
		return dataset{Type: "Bucket", Provider: "S3", Path: []string{p("s3.bucket_name")}}, true

	case "snowflake_v2":
		if p("database") == "" || p("schema") == "" || p("table.name") == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "Snowflake", Path: []string{strings.ToUpper(p("database")), strings.ToUpper(p("schema")), strings.ToUpper(p("table.name"))}}, true

	case "elasticsearch", "opensearch":
		if p("index") == "" {
			return dataset{}, false
		}
		// Both plugins name an index as a Table under their lowercase provider name.
		return dataset{Type: "Table", Provider: strings.ToLower(connector), Path: []string{p("index")}, Host: urlHostPort(p("url"), "")}, true

	case "clickhouse":
		if p("clickhouse.database") == "" || p("clickhouse.table") == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "ClickHouse", Path: []string{p("clickhouse.database"), p("clickhouse.table")}, Host: urlHostPort(p("clickhouse.url"), "8123")}, true
	}
	return dataset{}, false
}

// jdbcDataset names the table a JDBC sink writes, for the PostgreSQL and MySQL URL forms.
func jdbcDataset(raw, schema, table string) (dataset, bool) {
	if table == "" {
		return dataset{}, false
	}
	rest, ok := strings.CutPrefix(raw, "jdbc:")
	if !ok {
		return dataset{}, false
	}
	u, err := url.Parse(rest)
	if err != nil || u.Hostname() == "" {
		return dataset{}, false
	}
	database := strings.Trim(u.Path, "/")
	if database == "" {
		return dataset{}, false
	}
	switch strings.ToLower(u.Scheme) {
	case "postgresql":
		return dataset{Type: "Table", Provider: "PostgreSQL", Path: []string{database, orDefault(schema, "public"), table}, Host: hostPort(u.Hostname(), u.Port(), "5432")}, true
	case "mysql":
		return dataset{Type: "Table", Provider: "MySQL", Path: []string{database, table}, Host: hostPort(u.Hostname(), u.Port(), "3306")}, true
	}
	return dataset{}, false
}

// datasetMRN names an external object: in the zone connector_zones maps its host or provider to, else with its host as a hint for Marmot to resolve, else with no zone.
func datasetMRN(d dataset, zones map[string]string) string {
	m := mrn.Asset(d.Type, d.Provider, d.Path...)
	if zone := lookupZone(zones, d); zone != "" {
		return m.WithZone(zone).String()
	}
	if d.Host != "" {
		return m.WithHost(d.Host).String()
	}
	return m.String()
}

func lookupZone(zones map[string]string, d dataset) string {
	for key, zone := range zones {
		key = strings.ToLower(strings.TrimSpace(key))
		if (d.Host != "" && key == d.Host) || strings.EqualFold(key, d.Provider) {
			return strings.TrimSpace(zone)
		}
	}
	return ""
}

// hostPort joins a host and port into a lowercase host:port, taking a port already on the host first and the default last. It returns "" for an empty host.
func hostPort(host, port, defaultPort string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if host == "" {
		return ""
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		return net.JoinHostPort(h, p)
	}
	host = strings.Trim(host, "[]")
	if port = strings.TrimSpace(port); port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

// urlHostPort is the lowercase host:port of a URL, with defaultPort, else the scheme's port, when the URL names none.
func urlHostPort(raw, defaultPort string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// publicProperties are the WITH properties recorded on a source or sink. RisingWave keeps every property, passwords and keys included, in plain text in its catalog, so only properties known to name where data goes are kept, never everything but a deny-list.
var publicProperties = map[string]bool{
	"connector": true, "topic": true, "properties.bootstrap.server": true, "scan.startup.mode": true,
	"host": true, "port": true, "database": true, "schema": true, "table": true, "type": true, "primary_key": true,
	"hostname": true, "database.name": true, "schema.name": true, "table.name": true,
	"jdbc.url": true, "s3.bucket_name": true, "s3.path": true, "s3.region_name": true, "match_pattern": true,
	"url": true, "index": true, "index_column": true,
	"clickhouse.url": true, "clickhouse.database": true, "clickhouse.table": true,
	"catalog.type": true, "catalog.name": true, "catalog.uri": true, "warehouse.path": true,
}

// urlProperties hold a URL whose user, password and query may carry credentials, so only the scheme, host and path are kept.
var urlProperties = map[string]bool{"jdbc.url": true, "url": true, "clickhouse.url": true, "catalog.uri": true, "warehouse.path": true}

// catalogProperty is how RisingWave stores one WITH property in connector_props: a plain value, or a reference to a secret.
type catalogProperty struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// parseProperties reads connector_props into its plain values. Properties set from a secret are left out: their value is the secret's reference, not the setting.
func parseProperties(raw string) (map[string]string, error) {
	out := map[string]string{}
	if raw == "" || raw == "null" {
		return out, nil
	}
	var props map[string]catalogProperty
	if err := json.Unmarshal([]byte(raw), &props); err != nil {
		return nil, err
	}
	for k, v := range props {
		if v.Type == "plaintext" {
			out[k] = v.Value
		}
	}
	return out, nil
}

// publicView is the part of the properties that is safe to record.
func publicView(props map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range props {
		if !publicProperties[k] {
			continue
		}
		if urlProperties[k] {
			v = stripURL(v)
			if v == "" {
				continue
			}
		}
		out[k] = v
	}
	return out
}

// stripURL keeps a URL's scheme, host and path. A value it cannot read is dropped rather than recorded as written.
func stripURL(raw string) string {
	prefix := ""
	rest := raw
	if r, ok := strings.CutPrefix(raw, "jdbc:"); ok {
		prefix, rest = "jdbc:", r
	}
	u, err := url.Parse(rest)
	if err != nil || u.Scheme == "" {
		return ""
	}
	clean := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	return prefix + clean.String()
}
