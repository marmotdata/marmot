package datacontract

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// server is an ODCS server: where a contract's datasets physically live. Which fields are set depends on its type.
type server struct {
	Server      string `json:"server"`
	Type        string `json:"type"`
	Environment string `json:"environment"`
	Description string `json:"description"`
	Host        string `json:"host"`
	Port        any    `json:"port"`
	Database    string `json:"database"`
	Schema      string `json:"schema"`
	Catalog     string `json:"catalog"`
	CatalogURL  string `json:"catalogUrl"`
	Namespace   string `json:"namespace"`
	Project     string `json:"project"`
	Dataset     string `json:"dataset"`
	Account     string `json:"account"`
	Location    string `json:"location"`
}

// target is where one dataset of a contract lives in Marmot: the MRN, type and provider the technology's own plugin gives it.
type target struct {
	MRN      string
	Type     string
	Provider string
	// LineageOnly marks a dataset whose native asset holds more than this dataset, such as an S3 bucket, so the contract links to it without writing onto it.
	LineageOnly bool
}

// native says how one ODCS server type maps onto the assets of the Marmot plugin for that technology.
type native struct {
	provider  string
	assetType string
	// path is the levels of the dataset's qualified name, outermost first, or an error naming what the server lacks.
	path func(s server, object string) ([]string, error)
	// host is the address the technology's plugin binds its zone to, so Marmot can resolve the hint to that zone.
	host        func(s server) string
	lineageOnly bool
}

// natives maps an ODCS server type to the MRN shape of the Marmot plugin for that technology. The provider and levels follow each plugin and its end-to-end expected.json. They duplicate the entries plugin-sdk's mrn/projection table holds; switch to projection.Lookup once plugin-sdk v0.1.3 is tagged. Server types with no Marmot plugin are absent, so their datasets are recorded on the contract only.
var natives = map[string]native{
	"postgres":   {provider: "PostgreSQL", path: levels("database", "schema"), host: hostPort(5432)},
	"postgresql": {provider: "PostgreSQL", path: levels("database", "schema"), host: hostPort(5432)},
	"mysql":      {provider: "MySQL", path: levels("database"), host: hostPort(3306)},
	"sqlserver":  {provider: "SQL Server", path: levels("database", "schema"), host: hostPort(1433)},
	"clickhouse": {provider: "ClickHouse", path: levels("database"), host: hostPort(0)},
	"redshift":   {provider: "Redshift", path: levels("database", "schema"), host: hostPort(5439)},
	"snowflake":  {provider: "Snowflake", path: levels("database", "schema"), host: snowflakeHost},
	"bigquery":   {provider: "BigQuery", path: levels("project", "dataset")},
	// plugins/databricks catalogs a workspace's tables under Unity Catalog.
	"databricks": {provider: "Unity Catalog", path: levels("catalog", "schema"), host: urlHost},
	"trino":      {provider: "Trino", path: levels("catalog", "schema"), host: hostPort(0)},
	"presto":     {provider: "Presto", path: levels("catalog", "schema"), host: hostPort(0)},
	// Athena reads the Glue Data Catalog, which plugins/glue and plugins/athena both catalog under Glue; an Athena server's schema is the Glue database.
	"athena": {provider: "Glue", path: levels("schema")},
	"glue":   {provider: "Glue", path: levels("database")},
	"hive":   {provider: "Hive", path: levels("database"), host: hostPort(10000)},
	// plugins/iceberg names a table by every level of its namespace.
	"iceberg": {provider: "Iceberg", path: dottedLevel("namespace"), host: catalogURLHost},
	// plugins/dremio names a dataset by its source or space and every folder, which an ODCS server gives as a dotted schema.
	"dremio":  {provider: "Dremio", path: dottedLevel("schema"), host: hostPort(0)},
	"kafka":   {provider: "Kafka", assetType: "Topic", path: bare, host: firstBroker},
	"kinesis": {provider: "Kinesis", assetType: "Stream", path: bare},
	"pubsub":  {provider: "GooglePubSub", assetType: "Topic", path: bare},
	// plugins/s3 catalogs buckets, not the objects in them, so the contract links to the bucket and leaves it as it is.
	"s3": {provider: "S3", assetType: "Bucket", path: s3Bucket, lineageOnly: true},
}

// resolve finds the native asset of one schema object on one server. ok is false, with the reason, when Marmot has no plugin for the server's technology or the server lacks a level of the name. zone, when set, is the native pipeline's zone; otherwise the MRN carries the server's host for Marmot to resolve.
func resolve(s server, object, physicalType, zone string) (t target, ok bool, reason string) {
	n, known := natives[strings.ToLower(strings.TrimSpace(s.Type))]
	if !known {
		return target{}, false, fmt.Sprintf("Marmot has no plugin for %q servers", s.Type)
	}
	path, err := n.path(s, object)
	if err != nil {
		return target{}, false, err.Error()
	}
	assetType := n.assetType
	if assetType == "" {
		assetType = "Table"
		if strings.Contains(strings.ToLower(physicalType), "view") && !strings.Contains(strings.ToLower(physicalType), "materiali") {
			assetType = "View"
		}
	}
	m := mrn.Asset(assetType, n.provider, path...)
	switch {
	case zone != "":
		m = m.WithZone(zone)
	case n.host != nil:
		if h := n.host(s); h != "" {
			m = m.WithHost(h)
		}
	}
	return target{MRN: m.String(), Type: assetType, Provider: n.provider, LineageOnly: n.lineageOnly}, true, ""
}

// levels takes the named server fields, in order, followed by the object's name.
func levels(fields ...string) func(server, string) ([]string, error) {
	return func(s server, object string) ([]string, error) {
		out := make([]string, 0, len(fields)+1)
		for _, f := range fields {
			v := strings.TrimSpace(s.field(f))
			if v == "" {
				return nil, fmt.Errorf("the %s server gives no %s", s.Type, f)
			}
			out = append(out, v)
		}
		return append(out, object), nil
	}
}

// dottedLevel splits one dotted server field into levels, followed by the object's name.
func dottedLevel(field string) func(server, string) ([]string, error) {
	return func(s server, object string) ([]string, error) {
		v := strings.TrimSpace(s.field(field))
		if v == "" {
			return nil, fmt.Errorf("the %s server gives no %s", s.Type, field)
		}
		return append(strings.Split(v, "."), object), nil
	}
}

func bare(_ server, object string) ([]string, error) { return []string{object}, nil }

func s3Bucket(s server, _ string) ([]string, error) {
	u, err := url.Parse(strings.TrimSpace(s.Location))
	if err != nil || !strings.EqualFold(u.Scheme, "s3") || u.Host == "" {
		return nil, fmt.Errorf("the s3 server's location %q is not an s3:// URL", s.Location)
	}
	return []string{u.Host}, nil
}

func (s server) field(name string) string {
	switch name {
	case "database":
		return s.Database
	case "schema":
		return s.Schema
	case "catalog":
		return s.Catalog
	case "namespace":
		return s.Namespace
	case "project":
		return s.Project
	case "dataset":
		return s.Dataset
	}
	return ""
}

func (s server) port() string {
	switch p := s.Port.(type) {
	case float64:
		return strconv.FormatInt(int64(p), 10)
	case string:
		return strings.TrimSpace(p)
	}
	return ""
}

// hostPort is the server's host with its port, or the technology's default port when it gives none and the default is known.
func hostPort(defaultPort int) func(server) string {
	return func(s server) string {
		host := strings.ToLower(strings.TrimSpace(s.Host))
		if host == "" {
			return ""
		}
		if p := s.port(); p != "" {
			return net.JoinHostPort(host, p)
		}
		if defaultPort > 0 {
			return net.JoinHostPort(host, strconv.Itoa(defaultPort))
		}
		return host
	}
}

// urlHost is the host of a server whose host is written as a URL or a bare name, on port 443 unless it says otherwise, as plugins/databricks binds it.
func urlHost(s server) string {
	return hostOfURL(s.Host, "443")
}

func catalogURLHost(s server) string {
	return hostOfURL(s.CatalogURL, "")
}

func hostOfURL(raw, defaultPort string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	switch {
	case port != "":
	case defaultPort != "":
		port = defaultPort
	case u.Scheme == "http":
		port = "80"
	default:
		port = "443"
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
}

// snowflakeHost is the account URL host plugins/snowflake binds its zone to: the server's host, or the account's default host.
func snowflakeHost(s server) string {
	if s.Host != "" {
		return hostOfURL(s.Host, "443")
	}
	if a := strings.TrimSpace(s.Account); a != "" {
		return strings.ToLower(a) + ".snowflakecomputing.com:443"
	}
	return ""
}

// firstBroker is the first bootstrap broker, which plugins/kafka binds with the rest.
func firstBroker(s server) string {
	first, _, _ := strings.Cut(s.Host, ",")
	return strings.ToLower(strings.TrimSpace(first))
}
