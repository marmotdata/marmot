package azuredatafactory

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// A dataset names data in a system Marmot catalogues with its own plugin, through the linked service it uses. Lineage to that data has to name it exactly as that plugin does, or the edge points at an asset nothing catalogues. This file is the only place those names are built.

// target is how data in another system is named: the asset type and provider its own plugin uses, the levels of its qualified name and, for systems reached over the network, the host and port Marmot resolves to a zone.
type target struct {
	AssetType string
	Provider  string
	Path      []string
	Host      string
}

// resolveDataset names the data a dataset points at, as the plugin of the linked service's system names it. refParams are the parameters the activity or data flow passes to the dataset, for a dataset whose table or path is a parameter. It returns false for a linked service type Marmot has no plugin for, and for a table or path that is an expression it cannot resolve.
//
// SQL Server, Azure SQL Database, Azure SQL Managed Instance and Azure Synapse dedicated SQL pools are tables of the SQL Server plugin (database.schema.table, host hint on port 1433); Snowflake is database.schema.table; Azure Databricks Delta Lake is Unity Catalog's catalog.schema.table, with hive_metastore as the catalog when the dataset's database names no catalog; PostgreSQL is database.schema.table (port 5432) and MySQL database.table (port 3306); Blob Storage and Data Lake Storage Gen2 are containers of the Azure Blob Storage plugin; Amazon S3 and Google Cloud Storage are buckets; BigQuery is project.dataset.table.
func resolveDataset(ls linkedServiceResource, ds datasetResource, refParams map[string]any) (target, bool) {
	lsProps := ls.Properties.TypeProperties
	dsProps := ds.Properties.TypeProperties
	val := func(key string) string {
		return datasetValue(dsProps[key], refParams, ds.Properties.Parameters)
	}
	conn := connectionString(lsProps)

	switch ls.Properties.Type {
	case "AzureSqlDatabase", "SqlServer", "AzureSqlMI", "AzureSqlDW":
		server := first(literal(lsProps["server"]), conn["server"], conn["data source"], conn["address"], conn["addr"])
		database := first(literal(lsProps["database"]), conn["database"], conn["initial catalog"])
		schema, table := schemaTable(val("schema"), val("table"), val("tableName"))
		if database == "" || schema == "" || table == "" {
			return target{}, false
		}
		return target{AssetType: "Table", Provider: "SQL Server", Path: []string{database, schema, table}, Host: hostPort(server, "1433")}, true

	case "Snowflake", "SnowflakeV2":
		database := first(literal(lsProps["database"]), snowflakeDatabase(lsProps))
		schema, table := val("schema"), val("table")
		if database == "" || schema == "" || table == "" {
			return target{}, false
		}
		return target{AssetType: "Table", Provider: "Snowflake", Path: []string{database, schema, table}}, true

	case "AzureDatabricksDeltaLake":
		database, table := val("database"), val("table")
		if database == "" || table == "" {
			return target{}, false
		}
		catalog, schema, ok := strings.Cut(database, ".")
		if !ok {
			catalog, schema = "hive_metastore", database
		}
		return target{AssetType: "Table", Provider: "Unity Catalog", Path: []string{catalog, schema, table}}, true

	case "AzurePostgreSql", "PostgreSql", "PostgreSqlV2":
		server := first(literal(lsProps["server"]), conn["host"], conn["server"])
		port := first(scalar(lsProps["port"]), conn["port"])
		database := first(literal(lsProps["database"]), conn["database"])
		schema, table := schemaTable(val("schema"), val("table"), val("tableName"))
		if database == "" || schema == "" || table == "" {
			return target{}, false
		}
		return target{AssetType: "Table", Provider: "PostgreSQL", Path: []string{database, schema, table}, Host: hostPort(withPort(server, port), "5432")}, true

	case "AzureMySql", "MySql":
		server := first(literal(lsProps["server"]), conn["server"], conn["host"])
		port := first(scalar(lsProps["port"]), conn["port"])
		database := first(literal(lsProps["database"]), conn["database"])
		db, table := schemaTable("", val("table"), val("tableName"))
		if db != "" {
			database = db
		}
		if database == "" || table == "" {
			return target{}, false
		}
		return target{AssetType: "Table", Provider: "MySQL", Path: []string{database, table}, Host: hostPort(withPort(server, port), "3306")}, true

	case "AzureBlobStorage", "AzureStorage":
		container := locationValue(dsProps, "container", refParams, ds.Properties.Parameters)
		if container == "" && ds.Properties.Type == "AzureBlob" {
			container = firstSegment(val("folderPath"))
		}
		if container == "" {
			return target{}, false
		}
		account := first(accountFromURL(literal(lsProps["serviceEndpoint"])), accountFromURL(literal(lsProps["containerUri"])), conn["accountname"])
		return target{AssetType: "Container", Provider: "AzureBlob", Path: []string{container}, Host: blobHost(account)}, true

	case "AzureBlobFS":
		container := locationValue(dsProps, "fileSystem", refParams, ds.Properties.Parameters)
		if container == "" && ds.Properties.Type == "AzureBlobFSFile" {
			container = firstSegment(val("folderPath"))
		}
		if container == "" {
			return target{}, false
		}
		return target{AssetType: "Container", Provider: "AzureBlob", Path: []string{container}, Host: blobHost(accountFromURL(literal(lsProps["url"])))}, true

	case "AmazonS3":
		bucket := first(locationValue(dsProps, "bucketName", refParams, ds.Properties.Parameters), val("bucketName"))
		if bucket == "" {
			return target{}, false
		}
		return target{AssetType: "Bucket", Provider: "S3", Path: []string{bucket}}, true

	case "GoogleCloudStorage":
		bucket := locationValue(dsProps, "bucketName", refParams, ds.Properties.Parameters)
		if bucket == "" {
			return target{}, false
		}
		return target{AssetType: "Bucket", Provider: "GCS", Path: []string{bucket}}, true

	case "GoogleBigQuery", "GoogleBigQueryV2":
		project := first(literal(lsProps["projectId"]), literal(lsProps["project"]))
		dataset, table := val("dataset"), val("table")
		if dataset == "" && table == "" {
			dataset, table = schemaTable("", "", val("tableName"))
		}
		if project == "" || dataset == "" || table == "" {
			return target{}, false
		}
		return target{AssetType: "Table", Provider: "BigQuery", Path: []string{project, dataset, table}}, true
	}
	return target{}, false
}

// targetMRN names data another plugin owns: in the zone the config maps its linked service to, else with its host as a hint for Marmot to resolve, else with no zone.
func targetMRN(t target, zone string) string {
	m := mrn.Asset(t.AssetType, t.Provider, t.Path...)
	if zone != "" {
		return m.WithZone(zone).String()
	}
	if t.Host != "" {
		return m.WithHost(t.Host).String()
	}
	return m.String()
}

// datasetParam matches an expression that is exactly one dataset parameter, @dataset().name.
var datasetParam = regexp.MustCompile(`^@dataset\(\)\.([A-Za-z_][A-Za-z0-9_]*)$`)

// datasetValue resolves one dataset property: a literal string as it is, or an expression that is exactly one dataset parameter, from the literal value the reference passes or else the parameter's literal default. Anything else, such as a function or a pipeline parameter, cannot be known before a run and yields "".
func datasetValue(v any, refParams map[string]any, specs map[string]paramSpec) string {
	if s := literal(v); s != "" {
		return s
	}
	expr := expression(v)
	if expr == "" {
		return ""
	}
	m := datasetParam.FindStringSubmatch(expr)
	if m == nil {
		return ""
	}
	for name, value := range refParams {
		if strings.EqualFold(name, m[1]) {
			return literal(value)
		}
	}
	for name, spec := range specs {
		if strings.EqualFold(name, m[1]) {
			return literal(spec.DefaultValue)
		}
	}
	return ""
}

// literal returns a plain string value, or "" for an expression, a secure string, a Key Vault reference or anything not a string. A string starting with @ is an expression in Data Factory, and @@ escapes a literal @.
func literal(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "@@") {
		return s[1:]
	}
	if strings.HasPrefix(s, "@") {
		return ""
	}
	return s
}

// scalar is literal for a value that may also be a number, such as a port.
func scalar(v any) string {
	if f, ok := v.(float64); ok && f > 0 && f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return literal(v)
}

// expression returns the text of an expression value, {"type": "Expression", "value": "@..."} or a string starting with a single @.
func expression(v any) string {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(x, "@") && !strings.HasPrefix(x, "@@") {
			return strings.TrimSpace(x)
		}
	case map[string]any:
		if t, _ := x["type"].(string); t == "Expression" {
			s, _ := x["value"].(string)
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// locationValue resolves one field of a file dataset's location, such as a Blob Storage container.
func locationValue(dsProps map[string]any, key string, refParams map[string]any, specs map[string]paramSpec) string {
	loc, _ := dsProps["location"].(map[string]any)
	if loc == nil {
		return ""
	}
	return datasetValue(loc[key], refParams, specs)
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// connectionString parses a linked service's connection string into its lowercase keys, when it is a plain string. A secure string or a Key Vault reference is never read. Only server, database and account keys are ever used, never a password.
func connectionString(lsProps map[string]any) map[string]string {
	out := map[string]string{}
	s := literal(lsProps["connectionString"])
	if s == "" || strings.HasPrefix(strings.ToLower(s), "jdbc:") {
		return out
	}
	for _, part := range strings.Split(s, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return out
}

// snowflakeDatabase reads the db parameter of a Snowflake JDBC connection string, jdbc:snowflake://<account>.snowflakecomputing.com/?db=<database>&...
func snowflakeDatabase(lsProps map[string]any) string {
	s := literal(lsProps["connectionString"])
	rest, ok := strings.CutPrefix(s, "jdbc:snowflake://")
	if !ok {
		return ""
	}
	_, query, ok := strings.Cut(rest, "?")
	if !ok {
		return ""
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}
	return q.Get("db")
}

// schemaTable returns the schema and table of a table dataset: its schema and table properties, or else its legacy tableName, which may be schema.table with brackets, quotes or backticks.
func schemaTable(schema, table, tableName string) (string, string) {
	if table != "" {
		return unquote(schema), unquote(table)
	}
	parts := splitName(tableName)
	switch len(parts) {
	case 1:
		return unquote(schema), parts[0]
	case 2:
		return parts[0], parts[1]
	}
	return "", ""
}

// splitName splits a dotted name outside brackets and quotes and unquotes each part.
func splitName(name string) []string {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	var parts []string
	var cur strings.Builder
	var closer rune
	for _, r := range name {
		switch {
		case closer != 0:
			if r == closer {
				closer = 0
			}
			cur.WriteRune(r)
		case r == '[':
			closer = ']'
			cur.WriteRune(r)
		case r == '"' || r == '`':
			closer = r
			cur.WriteRune(r)
		case r == '.':
			parts = append(parts, unquote(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(parts, unquote(cur.String()))
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		switch {
		case s[0] == '[' && s[len(s)-1] == ']', s[0] == '"' && s[len(s)-1] == '"', s[0] == '`' && s[len(s)-1] == '`':
			return s[1 : len(s)-1]
		}
	}
	return s
}

// firstSegment is the first level of a path, the container of a legacy Blob Storage dataset's folderPath.
func firstSegment(path string) string {
	seg, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return seg
}

// accountFromURL reads the storage account from an endpoint such as https://<account>.blob.core.windows.net/ or https://<account>.dfs.core.windows.net.
func accountFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	account, rest, ok := strings.Cut(strings.ToLower(u.Hostname()), ".")
	if !ok || !strings.Contains(rest, ".core.") {
		return ""
	}
	return account
}

// blobHost is the Blob Storage endpoint of an account, the address the Azure Blob Storage plugin connects to, as a host hint.
func blobHost(account string) string {
	if account == "" {
		return ""
	}
	return strings.ToLower(account) + ".blob.core.windows.net:443"
}

func withPort(server, port string) string {
	if server == "" || port == "" || strings.ContainsAny(server, ",:") {
		return server
	}
	return server + ":" + port
}

// hostPort lowercases a server string and gives it a port. SQL Server writes the port after a comma and may prefix tcp:. A SQL Server named instance (host\instance) names no port anyone else could match, so it gets no hint.
func hostPort(server, defaultPort string) string {
	s := strings.ToLower(strings.TrimSpace(server))
	s = strings.TrimPrefix(s, "tcp:")
	if s == "" || strings.ContainsAny(s, `\/ `) {
		return ""
	}
	if h, p, ok := strings.Cut(s, ","); ok {
		return net.JoinHostPort(strings.TrimSpace(h), strings.TrimSpace(p))
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return net.JoinHostPort(h, p)
	}
	return net.JoinHostPort(s, defaultPort)
}
