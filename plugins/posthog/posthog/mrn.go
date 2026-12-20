package posthog

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// externalAsset is how an asset in another system is named: its type, the provider its own plugin uses, the levels of its qualified name and, for systems reached over the network, the host and port Marmot resolves to a zone.
type externalAsset struct {
	Type     string
	Provider string
	Path     []string
	Host     string
}

// MRN names the asset with its host as a hint for Marmot to resolve, or with no zone.
func (a externalAsset) MRN() string {
	m := mrn.Asset(a.Type, a.Provider, a.Path...)
	if a.Host != "" {
		return m.WithHost(a.Host).String()
	}
	return m.String()
}

// sourceTable maps a PostHog warehouse source, the settings it was set up with and the name of one of its source tables to the identity the source system's own Marmot plugin gives that table. It returns false for sources Marmot has no plugin for, such as Stripe or HubSpot. Only host, port, database and schema are read from the settings: the rest may hold credentials.
func sourceTable(sourceType string, inputs map[string]any, table string) (externalAsset, bool) {
	if table == "" {
		return externalAsset{}, false
	}
	switch sourceType {
	case "Postgres":
		return externalAsset{Type: "Table", Provider: "PostgreSQL", Path: []string{str(inputs, "database"), orDefault(str(inputs, "schema"), "public"), table}, Host: hostPort(inputs, 5432)}, str(inputs, "database") != ""
	case "MySQL":
		// A MySQL database is the schema level.
		return externalAsset{Type: "Table", Provider: "MySQL", Path: []string{str(inputs, "database"), table}, Host: hostPort(inputs, 3306)}, str(inputs, "database") != ""
	case "MSSQL":
		return externalAsset{Type: "Table", Provider: "SQL Server", Path: []string{str(inputs, "database"), orDefault(str(inputs, "schema"), "dbo"), table}, Host: hostPort(inputs, 1433)}, str(inputs, "database") != ""
	case "Redshift":
		return externalAsset{Type: "Table", Provider: "Redshift", Path: []string{str(inputs, "database"), orDefault(str(inputs, "schema"), "public"), table}, Host: hostPort(inputs, 5439)}, str(inputs, "database") != ""
	case "Snowflake":
		// Snowflake stores unquoted identifiers upper-case.
		schema := str(inputs, "schema")
		return externalAsset{Type: "Table", Provider: "Snowflake", Path: []string{strings.ToUpper(str(inputs, "database")), strings.ToUpper(schema), strings.ToUpper(table)}}, str(inputs, "database") != "" && schema != ""
	}
	return externalAsset{}, false
}

// bucketFromURL maps the files a self-managed warehouse table reads, as an https URL pattern, to the S3 bucket the S3 plugin catalogues. It returns false for anything not on Amazon S3, such as Google Cloud Storage or Cloudflare R2.
func bucketFromURL(pattern string) (externalAsset, bool) {
	u, err := url.Parse(strings.TrimSpace(pattern))
	if err != nil || u.Scheme != "https" {
		return externalAsset{}, false
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, ".amazonaws.com") {
		return externalAsset{}, false
	}
	rest := strings.TrimSuffix(host, ".amazonaws.com")
	bucket := ""
	if i := strings.Index(rest, ".s3"); i > 0 {
		// Virtual-hosted style: <bucket>.s3.<region>.amazonaws.com or <bucket>.s3-<region>.amazonaws.com.
		bucket = rest[:i]
	} else if rest == "s3" || strings.HasPrefix(rest, "s3.") || strings.HasPrefix(rest, "s3-") {
		// Path style: s3.<region>.amazonaws.com/<bucket>/...
		bucket, _, _ = strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	}
	if bucket == "" || strings.ContainsAny(bucket, "*") {
		return externalAsset{}, false
	}
	return externalAsset{Type: "Bucket", Provider: "S3", Path: []string{bucket}}, true
}

// exportDestination maps a batch export's destination type and config to the identity the destination's own Marmot plugin gives the table or bucket it writes. It returns false for destinations Marmot has no plugin for, or whose config does not name the table, such as a BigQuery export whose project comes from an integration.
func exportDestination(destType string, cfg map[string]any) (externalAsset, bool) {
	table := str(cfg, "table_name")
	switch destType {
	case "Snowflake":
		return externalAsset{Type: "Table", Provider: "Snowflake", Path: []string{strings.ToUpper(str(cfg, "database")), strings.ToUpper(str(cfg, "schema")), strings.ToUpper(table)}}, str(cfg, "database") != "" && str(cfg, "schema") != "" && table != ""
	case "Postgres":
		return externalAsset{Type: "Table", Provider: "PostgreSQL", Path: []string{str(cfg, "database"), orDefault(str(cfg, "schema"), "public"), table}, Host: hostPort(cfg, 5432)}, str(cfg, "database") != "" && table != ""
	case "Redshift":
		return externalAsset{Type: "Table", Provider: "Redshift", Path: []string{str(cfg, "database"), orDefault(str(cfg, "schema"), "public"), table}, Host: hostPort(cfg, 5439)}, str(cfg, "database") != "" && table != ""
	case "BigQuery":
		return externalAsset{Type: "Table", Provider: "BigQuery", Path: []string{str(cfg, "project_id"), str(cfg, "dataset_id"), str(cfg, "table_id")}}, str(cfg, "project_id") != "" && str(cfg, "dataset_id") != "" && str(cfg, "table_id") != ""
	case "Databricks":
		return externalAsset{Type: "Table", Provider: "Unity Catalog", Path: []string{str(cfg, "catalog"), str(cfg, "schema"), table}}, str(cfg, "catalog") != "" && str(cfg, "schema") != "" && table != ""
	case "AwsS3":
		return externalAsset{Type: "Bucket", Provider: "S3", Path: []string{str(cfg, "bucket_name")}}, str(cfg, "bucket_name") != ""
	}
	return externalAsset{}, false
}

// str reads a string setting from a PostHog config object.
func str(cfg map[string]any, key string) string {
	switch v := cfg[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// hostPort is the lowercase host and port a config points at, with the system's default port when the config has none, or "" without a host.
func hostPort(cfg map[string]any, defaultPort int) string {
	host := strings.ToLower(str(cfg, "host"))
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
