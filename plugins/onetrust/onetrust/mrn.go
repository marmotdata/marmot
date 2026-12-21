package onetrust

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// OneTrust's own records (processing activities, inventory assets, vendors and legal entities) are named by their OneTrust ID under the OneTrust provider, since names change and need not be unique. What OneTrust's Data Catalog finds in a database is a table that database's own Marmot plugin catalogues, so it is named the way that plugin names it, looked up in the SDK's shared projection table, and merges onto it.

const providerOneTrust = "OneTrust"

// technologies maps a Data Catalog data source's systemType onto the technology key of the SDK's projection table. Systems missing here have no native Marmot plugin whose naming the Data Catalog hierarchy can be mapped onto with confidence, and their classifications are left out.
var technologies = map[string]string{
	"PostgreSQL":            "postgresql",
	"Snowflake":             "snowflake",
	"MySQL":                 "mysql",
	"MicrosoftSQL":          "mssql",
	"AzureSQLServer":        "mssql",
	"AmazonRDSforSQLServer": "mssql",
	"OracleRDBMS":           "oracle",
	"Redshift":              "redshift",
}

// native is where a Data Catalog object lands in Marmot.
type native struct {
	mrn       mrn.MRN
	assetType string
	provider  string
	// technology is the projection key, which system_zones may be keyed by.
	technology string
}

// tableLevels are the names a table sits under in the Data Catalog, from its parents.
type tableLevels struct {
	systemType string
	dataSource string
	database   string
	schema     string
	table      string
	view       bool
}

// nativeTable names a classified table the way its own Marmot plugin does. MySQL has no schema level of its own: OneTrust may give the database as the schema or the schema as the database, so whichever is set is the schema.
func nativeTable(l tableLevels) (native, bool) {
	tech, ok := technologies[l.systemType]
	if !ok || l.table == "" {
		return native{}, false
	}
	p, _ := projection.Lookup(tech)
	db, schema := l.database, l.schema
	switch p.Shape {
	case projection.ShapeFull:
		if db == "" || schema == "" {
			return native{}, false
		}
	case projection.ShapeSchemaName:
		if schema == "" {
			schema = db
		}
		if schema == "" {
			return native{}, false
		}
	default:
		return native{}, false
	}
	at := p.TableType
	if l.view {
		at = "View"
	}
	return native{mrn: p.TableMRN(at, db, schema, l.table), assetType: at, provider: p.TableProvider, technology: tech}, true
}

// nativeDatabase names the container a Data Catalog database becomes in its own Marmot plugin: a Database for PostgreSQL, Snowflake, SQL Server and Redshift, a schema-level Database for MySQL. Oracle groups by schema, so an Oracle database has no single container and is not mapped.
func nativeDatabase(systemType, database string) (native, bool) {
	tech, ok := technologies[systemType]
	if !ok || database == "" {
		return native{}, false
	}
	p, _ := projection.Lookup(tech)
	var path []string
	switch p.Group {
	case projection.GroupDatabase:
		path = p.GroupPath(database, "")
	case projection.GroupSchema:
		if p.Shape != projection.ShapeSchemaName {
			return native{}, false
		}
		path = p.GroupPath("", database)
	default:
		return native{}, false
	}
	return native{mrn: mrn.Asset(p.GroupType, p.TableProvider, path...), assetType: p.GroupType, provider: p.TableProvider, technology: tech}, true
}

// mappedNative reads an asset_mappings value: the MRN of the asset another plugin catalogues for an inventory asset, such as mrn://asset/database/postgresql/shop. The asset type and provider are read back from the MRN; a provider the projection table knows gets its plugin's exact spelling.
func mappedNative(value string) (native, error) {
	m, err := mrn.ParseMRN(strings.TrimSpace(value))
	if err != nil {
		return native{}, err
	}
	if m.Kind != mrn.KindAsset || m.Legacy {
		return native{}, fmt.Errorf("%q is not an asset MRN of the form mrn://asset/<type>/<provider>/<name>", value)
	}
	provider, tech := m.Provider, m.Provider
	if p, ok := projection.Lookup(m.Provider); ok {
		provider = p.Provider
		if mrn.Asset("x", p.TableProvider).Provider == m.Provider {
			provider = p.TableProvider
		}
	}
	return native{mrn: m, assetType: assetTypeName(m.Type), provider: provider, technology: tech}, nil
}

// knownTypes spells the asset types native plugins use whose MRN form does not title-case back to them.
var knownTypes = map[string]string{"externaltable": "ExternalTable", "external-table": "ExternalTable"}

// assetTypeName turns an MRN's type segment back into an asset type: database is Database, materialized-view Materialized View.
func assetTypeName(t string) string {
	if k, ok := knownTypes[t]; ok {
		return k
	}
	words := strings.Split(t, "-")
	for i, w := range words {
		r := []rune(w)
		if len(r) > 0 {
			r[0] = unicode.ToUpper(r[0])
		}
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}
