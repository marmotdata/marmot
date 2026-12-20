package fabric

import (
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// This file is the only place the plugin names assets other systems own: the storage a shortcut points at and the table a mirrored database copies. Each name is built the way that system's own plugin builds it, or the edge would point at an asset nothing catalogues.

// defaultSchema is the schema a table of a lakehouse without schemas sits in, as its SQL analytics endpoint shows it.
const defaultSchema = "dbo"

// tablePath is the path of a Fabric table's MRN: the ID of the lakehouse, warehouse or mirrored database holding it, the schema and the table name. The item ID survives a rename of the item, and the schema is dbo for a lakehouse without schemas, so a table keeps one name whichever way it is reached: listed in its lakehouse, as a OneLake shortcut target (Tables/<table> or Tables/<schema>/<table>) or through the SQL analytics endpoint.
func tablePath(itemID, schema, table string) []string {
	if schema == "" {
		schema = defaultSchema
	}
	return []string{lower(itemID), schema, table}
}

// oneLakeTable reads a OneLake path inside an item, Tables/<table> or Tables/<schema>/<table>, as a schema and table. It returns false for any other path, such as one under Files.
func oneLakeTable(path string) (schema, table string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 || !strings.EqualFold(parts[0], "Tables") {
		return "", "", false
	}
	switch len(parts) {
	case 2:
		return defaultSchema, parts[1], parts[1] != ""
	case 3:
		return parts[1], parts[2], parts[1] != "" && parts[2] != ""
	}
	return "", "", false
}

// storageMRN names the bucket or container an external shortcut points at, the way the azureblob, s3 and gcs plugins name them: Container/AzureBlob/<container> with the storage account's blob host as a host hint for ADLS Gen2 and Blob storage, Bucket/S3/<bucket> and Bucket/GCS/<bucket>. It returns false for a target type no plugin catalogues or a location it cannot read.
func storageMRN(targetType string, t *storageTarget) (string, bool) {
	if t == nil {
		return "", false
	}
	u, err := url.Parse(t.Location)
	if err != nil || u.Host == "" {
		return "", false
	}
	host := lower(u.Hostname())
	first := func() string {
		p := strings.Trim(t.Subpath, "/")
		if p == "" {
			p = strings.Trim(u.Path, "/")
		}
		seg, _, _ := strings.Cut(p, "/")
		return seg
	}
	switch targetType {
	case "AdlsGen2", "AzureBlobStorage":
		account, _, ok := strings.Cut(host, ".")
		container := first()
		if !ok || account == "" || container == "" {
			return "", false
		}
		return mrn.Asset("Container", "AzureBlob", container).WithHost(account + ".blob.core.windows.net").String(), true
	case "AmazonS3":
		// Virtual-hosted style names the bucket in the host, path style in the first path segment.
		bucket := ""
		if i := strings.Index(host, ".s3."); i > 0 {
			bucket = host[:i]
		} else if b, ok := strings.CutSuffix(host, ".s3.amazonaws.com"); ok {
			bucket = b
		} else if strings.HasPrefix(host, "s3.") || host == "s3.amazonaws.com" {
			bucket = first()
		}
		if bucket == "" {
			return "", false
		}
		return mrn.Asset("Bucket", "S3", bucket).String(), true
	case "GoogleCloudStorage":
		bucket, ok := strings.CutSuffix(host, ".storage.googleapis.com")
		if !ok {
			if host == "storage.googleapis.com" {
				bucket = first()
			}
		}
		if bucket == "" {
			return "", false
		}
		return mrn.Asset("Bucket", "GCS", bucket).String(), true
	}
	return "", false
}

// Kinds of database a mirrored database can copy that the plugin can name.
const (
	sourceSnowflake  = "snowflake"
	sourceSQLServer  = "sqlserver"
	sourcePostgreSQL = "postgresql"
)

// sourceKind maps the source type in a mirroring.json to a kind, or "" for a source no plugin names this way.
func sourceKind(sourceType string) string {
	switch lower(sourceType) {
	case "snowflake":
		return sourceSnowflake
	case "azuresqldatabase", "azuresqlmi", "mssql", "sqlserver":
		return sourceSQLServer
	case "azurepostgresql", "postgresql":
		return sourcePostgreSQL
	}
	return ""
}

// sourceNeedsConnection says whether a source's database and server are only in the connection its definition names.
func sourceNeedsConnection(sourceType string) bool {
	k := sourceKind(sourceType)
	return k == sourceSQLServer || k == sourcePostgreSQL
}

// sourceTableMRN names the table a mirrored table copies, the way the source's own plugin does: Snowflake as database.schema.table, SQL Server and PostgreSQL as database.schema.table with the server and its default port as a host hint, so Marmot picks the zone that owns that server. It returns false for a source it cannot name.
func sourceTableMRN(src mirrorSource, schema, table string) (string, bool) {
	if src.Database == "" || schema == "" || table == "" {
		return "", false
	}
	switch sourceKind(src.Type) {
	case sourceSnowflake:
		return mrn.Asset("Table", "Snowflake", src.Database, schema, table).String(), true
	case sourceSQLServer:
		return hinted(mrn.Asset("Table", "SQL Server", src.Database, schema, table), src.Server, "1433"), true
	case sourcePostgreSQL:
		return hinted(mrn.Asset("Table", "PostgreSQL", src.Database, schema, table), src.Server, "5432"), true
	}
	return "", false
}

func hinted(m mrn.MRN, server, defaultPort string) string {
	if host := hostPort(server, defaultPort); host != "" {
		return m.WithHost(host).String()
	}
	return m.String()
}

// hostPort lowercases a server string and gives it a port. A SQL Server named instance (host\instance) names no port anyone else could match, so it gets no hint.
func hostPort(server, defaultPort string) string {
	s := lower(strings.TrimSpace(server))
	s = strings.TrimPrefix(s, "tcp:")
	if s == "" || strings.ContainsAny(s, `\/ `) {
		return ""
	}
	if h, p, ok := strings.Cut(s, ","); ok {
		return net.JoinHostPort(h, p)
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return net.JoinHostPort(h, p)
	}
	return net.JoinHostPort(s, defaultPort)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
