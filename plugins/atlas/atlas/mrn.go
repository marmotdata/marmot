package atlas

import (
	"net"
	"net/url"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Atlas is a catalog of other systems: a hive_table entity is a Hive table, an azure_sql_table entity in Purview is a SQL Server table. The plugin names such entities the way the technology's own Marmot plugin does, looked up in the SDK's shared projection table, so the two merge. The entity's type picks the technology and its qualifiedName, or for rdbms entities its relationships, gives the levels. An entity of a type with no native Marmot plugin, or whose qualifiedName does not parse, keeps the catalog's own naming.

const (
	providerAtlas   = "Atlas"
	providerPurview = "Purview"
)

// placement is where an entity lands in Marmot.
type placement struct {
	// mrn is the asset's MRN without a zone.
	mrn mrn.MRN
	// assetType and provider are the asset's type and provider.
	assetType, provider string
	// native is set when the MRN is the one a native Marmot plugin gives the same object.
	native bool
	// zoneKey is the Atlas cluster or server host the system_zones setting is keyed by, and host is the host:port Marmot resolves to a zone when no key matches.
	zoneKey, host string
	// group is the MRN of the native asset that contains this one, such as a table's database, or zero.
	group mrn.MRN
}

// resolver answers the relationship lookups an rdbms entity needs to be named.
type resolver func(guid string) *entity

// sqlServerTypes are Purview's SQL Server and Azure SQL types, whose qualifiedName is mssql://host[:port]/database[/schema/object].
var sqlServerTypes = map[string]string{
	"mssql_db": "Database", "mssql_table": "Table", "mssql_view": "View",
	"azure_sql_db": "Database", "azure_sql_table": "Table", "azure_sql_view": "View",
	"azure_sql_mi_db": "Database", "azure_sql_mi_table": "Table", "azure_sql_mi_view": "View",
}

// place maps an entity to its MRN. e may be nil when only a reference's type and qualifiedName are known; lookup may be nil when no relationships can be followed.
func place(flavor, typeName, qualifiedName string, e *entity, lookup resolver) placement {
	t := strings.ToLower(typeName)
	if p, ok := placeNative(t, qualifiedName, e, lookup); ok {
		return p
	}
	return fallback(flavor, typeName, qualifiedName, e)
}

func placeNative(t, qn string, e *entity, lookup resolver) (placement, bool) {
	switch t {
	case "hive_db":
		db, cluster := splitCluster(qn)
		if db == "" {
			return placement{}, false
		}
		p, _ := projection.Lookup("hive")
		return placement{mrn: mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath("", db)...), assetType: p.GroupType, provider: p.TableProvider, native: true, zoneKey: cluster}, true

	case "hive_table":
		name, cluster := splitCluster(qn)
		db, table, ok := strings.Cut(name, ".")
		if !ok || db == "" || table == "" {
			return placement{}, false
		}
		p, _ := projection.Lookup("hive")
		assetType := p.TableType
		if e != nil && strings.Contains(strings.ToUpper(e.str("tableType")), "VIEW") {
			assetType = "View"
		}
		return placement{
			mrn: p.TableMRN(assetType, "", db, table), assetType: assetType, provider: p.TableProvider, native: true, zoneKey: cluster,
			group: mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath("", db)...),
		}, true

	case "kafka_topic":
		topic, cluster := splitCluster(qn)
		if e != nil && e.str("topic") != "" {
			topic = e.str("topic")
		}
		if topic == "" {
			return placement{}, false
		}
		p, _ := projection.Lookup("kafka")
		return placement{mrn: mrn.Asset(p.TopicType, p.Provider, topic), assetType: p.TopicType, provider: p.Provider, native: true, zoneKey: cluster}, true

	case "aws_s3_bucket", "aws_s3_v2_bucket":
		name, cluster := splitCluster(qn)
		if u, err := url.Parse(name); err == nil && u.Host != "" {
			name = u.Host
		}
		if e != nil && e.str("name") != "" {
			name = e.str("name")
		}
		if name == "" {
			return placement{}, false
		}
		p, _ := projection.Lookup("s3")
		return placement{mrn: mrn.Asset(p.ContainerType, p.Provider, name), assetType: p.ContainerType, provider: p.Provider, native: true, zoneKey: cluster}, true

	case "azure_blob_container", "azure_datalake_gen2_filesystem":
		// https://<account>.blob.core.windows.net/<container>, or .dfs. for Data Lake Storage Gen2.
		u, err := url.Parse(qn)
		if err != nil || u.Host == "" {
			return placement{}, false
		}
		container, _, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
		if container == "" {
			return placement{}, false
		}
		p, _ := projection.Lookup("adls")
		return placement{mrn: mrn.Asset(p.ContainerType, p.Provider, container), assetType: p.ContainerType, provider: p.Provider, native: true, zoneKey: strings.ToLower(u.Hostname())}, true

	case "rdbms_table", "rdbms_db":
		return placeRDBMS(t, e, lookup)
	}

	if kind, ok := sqlServerTypes[t]; ok {
		return placeSQLServer(kind, qn)
	}
	return placement{}, false
}

// placeSQLServer names a Purview SQL Server entity from its mssql:// qualifiedName, as plugins/mssql names the same object, with the server as the zone key and host hint.
func placeSQLServer(kind, qn string) (placement, bool) {
	u, err := url.Parse(qn)
	if err != nil || !strings.EqualFold(u.Scheme, "mssql") || u.Host == "" {
		return placement{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = "1433"
	}
	p, _ := projection.Lookup("mssql")
	pl := placement{provider: p.TableProvider, native: true, zoneKey: host, host: net.JoinHostPort(host, port)}
	switch {
	case kind == "Database" && len(parts) == 1 && parts[0] != "":
		pl.assetType = p.GroupType
		pl.mrn = mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(parts[0], "")...)
	case kind != "Database" && len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "":
		pl.assetType = kind
		pl.mrn = p.TableMRN(kind, parts[0], parts[1], parts[2])
		pl.group = mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(parts[0], "")...)
	default:
		return placement{}, false
	}
	return pl, true
}

// placeRDBMS names an entity of Atlas's generic relational model from its relationships, table to database to instance, because its qualifiedName convention is not fixed. rdbms_type on the instance picks the technology. The model has no schema level, so only engines whose native MRNs need none are mapped, or a table whose name carries its schema as schema.table.
func placeRDBMS(t string, e *entity, lookup resolver) (placement, bool) {
	if e == nil || lookup == nil {
		return placement{}, false
	}
	db := e
	if t == "rdbms_table" {
		db = follow(e, "db", lookup)
		if db == nil {
			return placement{}, false
		}
	}
	instance := follow(db, "instance", lookup)
	if instance == nil {
		return placement{}, false
	}
	p, ok := projection.Lookup(instance.str("rdbms_type"))
	dbName := db.str("name")
	if !ok || dbName == "" {
		return placement{}, false
	}
	host := strings.ToLower(instance.str("hostname"))
	pl := placement{provider: p.TableProvider, native: true, zoneKey: host}
	if port := instance.str("port"); host != "" && port != "" {
		pl.host = net.JoinHostPort(host, port)
	}
	group := p.GroupPath(dbName, dbName)

	if t == "rdbms_db" {
		if len(group) == 0 {
			return placement{}, false
		}
		pl.assetType, pl.mrn = p.GroupType, mrn.Asset(p.GroupType, p.TableProvider, group...)
		return pl, true
	}

	name := e.str("name")
	if name == "" {
		return placement{}, false
	}
	switch p.Shape {
	case projection.ShapeSchemaName, projection.ShapeName:
		pl.mrn = p.TableMRN(p.TableType, dbName, dbName, name)
	case projection.ShapeDatabaseName:
		pl.mrn = p.TableMRN(p.TableType, dbName, "", name)
	case projection.ShapeFull:
		schema, table, ok := strings.Cut(name, ".")
		if !ok || schema == "" || table == "" {
			return placement{}, false
		}
		pl.mrn = p.TableMRN(p.TableType, dbName, schema, table)
	default:
		return placement{}, false
	}
	pl.assetType = p.TableType
	if len(group) > 0 {
		pl.group = mrn.Asset(p.GroupType, p.TableProvider, group...)
	}
	return pl, true
}

func follow(e *entity, rel string, lookup resolver) *entity {
	for _, r := range e.refs(rel) {
		if r.GUID != "" {
			return lookup(r.GUID)
		}
	}
	return nil
}

// fallback names an entity the catalog owns: by its type and qualifiedName, under Atlas or Purview.
func fallback(flavor, typeName, qn string, e *entity) placement {
	provider := providerAtlas
	if flavor == flavorPurview {
		provider = providerPurview
	}
	assetType := assetTypeOf(typeName)
	if e != nil && e.isProcess() {
		assetType = "Process"
	}
	return placement{mrn: mrn.Asset(assetType, provider, qn), assetType: assetType, provider: provider}
}

// assetTypeOf turns a type name into an asset type from its last word: hbase_table is a Table, hdfs_path a Path.
func assetTypeOf(typeName string) string {
	words := strings.FieldsFunc(typeName, func(r rune) bool { return r == '_' || r == '-' || r == ' ' })
	if len(words) == 0 {
		return "Entity"
	}
	last := []rune(strings.ToLower(words[len(words)-1]))
	last[0] = unicode.ToUpper(last[0])
	return string(last)
}

// splitCluster splits an Atlas qualifiedName of the form name@cluster.
func splitCluster(qn string) (name, cluster string) {
	i := strings.LastIndex(qn, "@")
	if i < 0 {
		return qn, ""
	}
	return qn[:i], qn[i+1:]
}
