package airbyte

import (
	"fmt"
	"net"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
	"golang.org/x/text/unicode/norm"
)

// A connection's streams are tables, collections or files in the systems at either end. The functions in this file turn a stream into the identity Marmot's own plugin for that system gives the object, so lineage lands on the asset that plugin made. The forms follow each plugin's MRN helper: postgresql, mysql, mssql, clickhouse, bigquery, mongodb, unitycatalog, s3, gcs and azureblob, Snowflake as the snowflake plugin names tables, and Redshift as web/docs/docs/MRNs/index.md names it.

// dataset is one object outside Airbyte. Host is the host:port the Airbyte connector was configured with, empty when the system is a cloud service whose names are already unique; Marmot resolves it to the zone that owns the address.
type dataset struct {
	Type     string
	Provider string
	Path     []string
	Host     string
	// Table says the object has columns, so column lineage applies.
	Table bool
	// column turns a field name into the column name the system stores; nil keeps the field name.
	column func(string) string
}

// MRN is the dataset's identity, with the host hint when there is one.
func (d dataset) MRN() string {
	return mrn.Asset(d.Type, d.Provider, d.Path...).WithHost(d.Host).String()
}

// configMap reads an Airbyte connector configuration.
type configMap map[string]any

func (c configMap) str(key string) string {
	switch v := c[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return fmt.Sprintf("%.0f", v)
	case int:
		return fmt.Sprintf("%d", v)
	case int64:
		return fmt.Sprintf("%d", v)
	}
	return ""
}

func (c configMap) object(key string) configMap {
	if m, ok := c[key].(map[string]any); ok {
		return m
	}
	return nil
}

// hostPort joins a configured host and port, using the default port when the config gives none.
func hostPort(cfg configMap, hostKey, portKey, defaultPort string) string {
	host := strings.ToLower(cfg.str(hostKey))
	if host == "" {
		return ""
	}
	port := cfg.str(portKey)
	if port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

// streamRef is a stream as the source names it.
type streamRef struct {
	Namespace string
	Name      string
}

// sourceDataset is the object a source reads one stream from, for the source types whose streams map to a catalogued object. Other sources, such as SaaS APIs, give no dataset, and their lineage starts at the Airbyte source asset.
func sourceDataset(sourceType string, cfg configMap, s streamRef) (dataset, bool) {
	if s.Name == "" {
		return dataset{}, false
	}
	switch sourceType {
	case "postgres":
		if cfg.str("database") == "" || s.Namespace == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "PostgreSQL", Path: []string{cfg.str("database"), s.Namespace, s.Name}, Host: hostPort(cfg, "host", "port", "5432"), Table: true}, true
	case "mysql":
		// A MySQL stream's namespace is its database.
		db := firstNonEmpty(s.Namespace, cfg.str("database"))
		if db == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "MySQL", Path: []string{db, s.Name}, Host: hostPort(cfg, "host", "port", "3306"), Table: true}, true
	case "mssql":
		if cfg.str("database") == "" || s.Namespace == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "SQL Server", Path: []string{cfg.str("database"), s.Namespace, s.Name}, Host: hostPort(cfg, "host", "port", "1433"), Table: true}, true
	case "clickhouse":
		db := firstNonEmpty(s.Namespace, cfg.str("database"))
		if db == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "ClickHouse", Path: []string{db, s.Name}, Host: hostPort(cfg, "host", "port", "8123"), Table: true}, true
	case "snowflake":
		if cfg.str("database") == "" || s.Namespace == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "Snowflake", Path: []string{cfg.str("database"), s.Namespace, s.Name}, Table: true}, true
	case "bigquery":
		if cfg.str("project_id") == "" || s.Namespace == "" {
			return dataset{}, false
		}
		return dataset{Type: "Table", Provider: "BigQuery", Path: []string{cfg.str("project_id"), s.Namespace, s.Name}, Table: true}, true
	case "mongodb-v2":
		db := firstNonEmpty(cfg.object("database_config").str("database"), s.Namespace)
		if db == "" {
			return dataset{}, false
		}
		return dataset{Type: "Collection", Provider: "MongoDB", Path: []string{db, s.Name}}, true
	case "s3":
		return bucket("Bucket", "S3", cfg.str("bucket"))
	case "gcs":
		return bucket("Bucket", "GCS", cfg.str("bucket"))
	}
	return dataset{}, false
}

// namespaceRule is how a connection names the destination namespace of each stream.
type namespaceRule struct {
	Definition string
	Format     string
	Prefix     string
}

// resolve gives the namespace Airbyte writes a stream to: the source's own, the destination's default, or the connection's custom format with ${SOURCE_NAMESPACE} filled in. A blank custom format behaves like the destination's default, as the API documents.
func (r namespaceRule) resolve(sourceNamespace, defaultNamespace string) string {
	switch r.Definition {
	case "source":
		return firstNonEmpty(sourceNamespace, defaultNamespace)
	case "custom_format":
		out := strings.TrimSpace(strings.ReplaceAll(r.Format, "${SOURCE_NAMESPACE}", sourceNamespace))
		return firstNonEmpty(out, defaultNamespace)
	}
	return defaultNamespace
}

// destinationDataset is the object a destination writes one stream to. It is the single place a destination type maps to another plugin's MRN form, so the forms can be realigned in one function. The stream name carries the connection's prefix, and names pass through Airbyte's identifier rules for the destination: characters other than letters, digits and underscores become underscores, folded to the case the system stores unquoted names in.
func destinationDataset(destinationType string, cfg configMap, rule namespaceRule, s streamRef) (dataset, bool) {
	if s.Name == "" {
		return dataset{}, false
	}
	name := rule.Prefix + s.Name
	ns := func(defaultKey, fallback string) string {
		return rule.resolve(s.Namespace, firstNonEmpty(cfg.str(defaultKey), fallback))
	}
	switch destinationType {
	case "postgres":
		return table("PostgreSQL", hostPort(cfg, "host", "port", "5432"), strings.ToLower, cfg.str("database"), ns("schema", "public"), name)
	case "redshift":
		return table("Redshift", hostPort(cfg, "host", "port", "5439"), strings.ToLower, cfg.str("database"), ns("schema", "public"), name)
	case "mssql", "mssql-v2":
		return table("SQL Server", hostPort(cfg, "host", "port", "1433"), nil, cfg.str("database"), ns("schema", "public"), name)
	case "mysql":
		// MySQL has no schemas: a stream's namespace is the database it lands in.
		return table("MySQL", hostPort(cfg, "host", "port", "3306"), strings.ToLower, ns("database", ""), name)
	case "clickhouse":
		return table("ClickHouse", hostPort(cfg, "host", "port", "8443"), nil, ns("database", "default"), name)
	case "snowflake":
		// Snowflake stores unquoted identifiers in upper case, and Airbyte writes them that way.
		return table("Snowflake", "", strings.ToUpper, cfg.str("database"), ns("schema", ""), name)
	case "bigquery":
		return table("BigQuery", "", nil, cfg.str("project_id"), ns("dataset_id", ""), name)
	case "databricks":
		// The destination's database setting is the Unity Catalog catalog; Unity Catalog stores names in lower case.
		return table("Unity Catalog", "", strings.ToLower, cfg.str("database"), ns("schema", "default"), name)
	case "s3":
		return bucket("Bucket", "S3", cfg.str("s3_bucket_name"))
	case "gcs":
		return bucket("Bucket", "GCS", cfg.str("gcs_bucket_name"))
	case "azure-blob-storage":
		return bucket("Container", "AzureBlob", cfg.str("azure_blob_storage_container_name"))
	}
	return dataset{}, false
}

// table builds a table dataset whose every level is set, in the destination's case.
func table(providerName, host string, fold func(string) string, path ...string) (dataset, bool) {
	ident := func(s string) string {
		s = identifier(s)
		if fold != nil {
			s = fold(s)
		}
		return s
	}
	parts := make([]string, len(path))
	for i, p := range path {
		if p == "" {
			return dataset{}, false
		}
		// Airbyte writes the namespace and the table, the last two levels, through its identifier rule; a database or project above them is the destination's own setting and keeps its spelling.
		switch {
		case i >= len(path)-2:
			parts[i] = ident(p)
		case fold != nil:
			parts[i] = fold(p)
		default:
			parts[i] = p
		}
	}
	return dataset{Type: "Table", Provider: providerName, Path: parts, Host: host, Table: true, column: ident}, true
}

func bucket(assetType, providerName, name string) (dataset, bool) {
	if name == "" {
		return dataset{}, false
	}
	return dataset{Type: assetType, Provider: providerName, Path: []string{name}}, true
}

// identifier applies Airbyte's standard name rule: accents are dropped and every character other than an ASCII letter, digit or underscore becomes an underscore.
func identifier(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(s) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'):
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
