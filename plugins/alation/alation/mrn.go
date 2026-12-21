package alation

import (
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Alation is a catalog of other systems: a table it lists under a Snowflake data source is a Snowflake table. The plugin names such objects the way the technology's own Marmot plugin does, looked up in the SDK's shared projection table, so the two merge. The data source's dbtype, or the scheme of an OCF source's uri, picks the technology; the schema name, which Alation writes as database.schema for multi-database engines such as Snowflake, SQL Server, BigQuery and Databricks, or else the data source's dbname, gives the database level. An object of a technology with no native Marmot plugin keeps Alation's own naming, by its Alation key.

const providerAlation = "Alation"

// technologies maps the names Alation gives technologies, as dbtype values or uri schemes, normalised by normalise, onto the SDK projection key of the Marmot plugin for the same technology. A name not listed is looked up in the projection table as it is.
var technologies = map[string]string{
	"snowflake":              "snowflake",
	"postgresql":             "postgresql",
	"postgres":               "postgresql",
	"redshift":               "redshift",
	"amazonredshift":         "redshift",
	"bigquery":               "bigquery",
	"googlebigquery":         "bigquery",
	"mysql":                  "mysql",
	"mariadb":                "mariadb",
	"sqlserver":              "mssql",
	"mssql":                  "mssql",
	"microsoftsqlserver":     "mssql",
	"azuresql":               "azuresql",
	"azuresqldb":             "azuresql",
	"azuresqldatabase":       "azuresql",
	"oracle":                 "oracle",
	"databricks":             "databricks",
	"databricksunitycatalog": "databricks",
	"unitycatalog":           "databricks",
	"azuredatabricks":        "databricks",
	"teradata":               "teradata",
	"hive":                   "hive",
	"hive2":                  "hive",
	"athena":                 "athena",
	"awsathena":              "athena",
	"amazonathena":           "athena",
	"trino":                  "trino",
	"presto":                 "presto",
	"db2":                    "db2",
	"ibmdb2":                 "db2",
	"saphana":                "saphana",
	"hana":                   "saphana",
	"synapse":                "synapse",
	"azuresynapse":           "synapse",
	"greenplum":              "greenplum",
	"vertica":                "vertica",
}

// defaultPorts are the ports used in a host hint when the data source gives a host but no port.
var defaultPorts = map[string]string{
	"Snowflake": "443", "PostgreSQL": "5432", "Redshift": "5439", "MySQL": "3306", "MariaDB": "3306",
	"SQL Server": "1433", "Oracle": "1521", "Teradata": "1025", "Db2": "50000",
}

// schemaAssetProviders are the technologies whose own plugin catalogues each schema as a Schema asset, between the database and its tables, named database.schema.
var schemaAssetProviders = map[string]bool{"Snowflake": true}

// source is a data source with its technology worked out.
type source struct {
	ds         datasource
	proj       projection.Projection
	known      bool
	technology string
	host, port string
	dbname     string
}

func normalise(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '_', '\t':
			return -1
		}
		return r
	}, strings.ToLower(strings.TrimSpace(s)))
}

// resolveSource works out a data source's technology, host and database from its dbtype, host and dbname, or from its uri when those are empty, as they are for an OCF source.
func resolveSource(ds datasource) source {
	s := source{ds: ds, host: strings.ToLower(strings.TrimSpace(ds.Host)), dbname: strings.TrimSpace(ds.DBName)}
	if ds.Port > 0 {
		s.port = strconv.Itoa(ds.Port)
	}
	scheme, uriHost, uriPort, uriDB := parseURI(ds.URI)
	s.technology = firstNonEmpty(ds.DBType, scheme)
	if s.host == "" {
		s.host, s.port = uriHost, uriPort
	}
	if s.dbname == "" {
		s.dbname = uriDB
	}
	key := normalise(s.technology)
	if mapped, ok := technologies[key]; ok {
		key = mapped
	}
	if key != "" {
		s.proj, s.known = projection.Lookup(key)
	}
	if s.port == "" && s.host != "" {
		s.port = defaultPorts[s.proj.Provider]
	}
	return s
}

// parseURI reads a JDBC-style uri such as snowflake://acct.snowflakecomputing.com:443/?warehouse=WH, postgresql://host:5432/shop or sqlserver://host:1433;databaseName=shop. An Oracle thin uri gives only its scheme.
func parseURI(raw string) (scheme, host, port, db string) {
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "jdbc:")
	if raw == "" {
		return "", "", "", ""
	}
	i := strings.IndexAny(raw, ":")
	if i <= 0 {
		return "", "", "", ""
	}
	scheme = strings.ToLower(raw[:i])
	rest, ok := strings.CutPrefix(raw[i:], "://")
	if !ok {
		return scheme, "", "", ""
	}
	// SQL Server puts its properties after semicolons.
	if j := strings.Index(rest, ";"); j >= 0 {
		for prop := range strings.SplitSeq(rest[j+1:], ";") {
			k, v, _ := strings.Cut(prop, "=")
			if strings.EqualFold(strings.TrimSpace(k), "databaseName") || strings.EqualFold(strings.TrimSpace(k), "database") {
				db = strings.TrimSpace(v)
			}
		}
		rest = rest[:j]
	}
	u, err := url.Parse("x://" + rest)
	if err != nil {
		return scheme, "", "", db
	}
	host, port = strings.ToLower(u.Hostname()), u.Port()
	if first, _, _ := strings.Cut(strings.Trim(u.Path, "/"), "/"); first != "" && db == "" {
		db = first
	}
	return scheme, host, port, db
}

// placement is where an object lands in Marmot.
type placement struct {
	// mrn is the asset's MRN without a zone.
	mrn mrn.MRN
	// assetType and provider are the asset's type and provider.
	assetType, provider string
	// native is set when the MRN is the one a native Marmot plugin gives the same object.
	native bool
	// group is the MRN of the native asset that contains this one, such as a table's database or schema, or zero.
	group mrn.MRN
}

// splitSchema splits Alation's schema name into the database and schema levels: database.schema when the engine has several databases per source, at the last dot so a BigQuery project such as example.com:shop stays whole, or else the data source's database and the schema name.
func splitSchema(schemaName, dbname string) (db, schema string) {
	if i := strings.LastIndex(schemaName, "."); i > 0 && i < len(schemaName)-1 {
		return schemaName[:i], schemaName[i+1:]
	}
	return dbname, schemaName
}

// databasePlacement is the native asset that holds a schema's tables when that level is the database, such as a Snowflake or PostgreSQL database, or zero.
func (s source) databasePlacement(schemaName string) (placement, bool) {
	if !s.known || s.proj.Group != projection.GroupDatabase {
		return placement{}, false
	}
	db, _ := splitSchema(schemaName, s.dbname)
	path := s.proj.GroupPath(db, "")
	if len(path) == 0 {
		return placement{}, false
	}
	return placement{mrn: mrn.Asset(s.proj.GroupType, s.proj.TableProvider, path...), assetType: s.proj.GroupType, provider: s.proj.TableProvider, native: true}, true
}

// schemaPlacement is the native asset a schema becomes: the technology's group asset when it groups tables by schema, such as a MySQL database or a BigQuery dataset, or a Schema asset for technologies whose plugin catalogues schemas. A schema of an unknown technology stays under Alation, named by its key.
func (s source) schemaPlacement(sc schemaObject) (placement, bool) {
	if !s.known {
		if sc.Key == "" {
			return placement{}, false
		}
		return placement{mrn: mrn.Asset("Schema", providerAlation, sc.Key), assetType: "Schema", provider: providerAlation}, true
	}
	db, schema := splitSchema(sc.Name, s.dbname)
	var group mrn.MRN
	if d, ok := s.databasePlacement(sc.Name); ok {
		group = d.mrn
	}
	switch {
	case s.proj.Group == projection.GroupSchema:
		path := s.proj.GroupPath(db, schema)
		if len(path) == 0 {
			return placement{}, false
		}
		return placement{mrn: mrn.Asset(s.proj.GroupType, s.proj.TableProvider, path...), assetType: s.proj.GroupType, provider: s.proj.TableProvider, native: true}, true
	case schemaAssetProviders[s.proj.TableProvider] && db != "" && schema != "":
		return placement{mrn: mrn.Asset("Schema", s.proj.TableProvider, db, schema), assetType: "Schema", provider: s.proj.TableProvider, native: true, group: group}, true
	}
	return placement{}, false
}

// tablePlacement names a table or view. A table whose levels do not fill the technology's MRN shape, or of an unknown technology, stays under Alation, named by its key.
func (s source) tablePlacement(t tableObject) placement {
	assetType := "Table"
	if strings.EqualFold(t.TableType, "VIEW") {
		assetType = "View"
	}
	if s.known && t.Name != "" && t.SchemaName != "" {
		db, schema := splitSchema(t.SchemaName, s.dbname)
		if assetType == "Table" {
			assetType = s.proj.TableType
		}
		path := s.proj.TablePath(db, schema, t.Name)
		if complete(s.proj.Shape, db, schema, path) {
			p := placement{mrn: s.proj.TableMRN(assetType, db, schema, t.Name), assetType: assetType, provider: s.proj.TableProvider, native: true}
			if sp, ok := s.schemaPlacement(schemaObject{Name: t.SchemaName}); ok && sp.native {
				p.group = sp.mrn
			} else if dp, ok := s.databasePlacement(t.SchemaName); ok {
				p.group = dp.mrn
			}
			return p
		}
	}
	return placement{mrn: mrn.Asset(assetType, providerAlation, t.Key), assetType: assetType, provider: providerAlation}
}

// complete reports whether every level the shape needs is known, so a PostgreSQL table without its data source's database is not named by schema and table alone.
func complete(shape projection.Shape, db, schema string, path []string) bool {
	switch shape {
	case projection.ShapeFull:
		return db != "" && schema != "" && len(path) == 3
	case projection.ShapeSchemaName, projection.ShapeDatabaseName:
		return len(path) == 2
	default:
		return len(path) >= 1
	}
}

// hostHint is the host:port Marmot resolves to the zone of the native pipeline that connected to the same server, or "".
func (s source) hostHint() string {
	if s.host == "" {
		return ""
	}
	if s.port == "" {
		return s.host
	}
	return net.JoinHostPort(s.host, s.port)
}
