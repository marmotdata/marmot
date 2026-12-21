package collibra

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Collibra is a catalog of other systems: a Table asset Edge registered from a Snowflake connection is a Snowflake table. The plugin names such assets the way the technology's own Marmot plugin does, looked up in the SDK's shared projection table, so the two merge. Edge names a technical asset by its full name, system>database>schema>table, with >column after a table for a column; the levels are read from the end, so a full name without the system in front still parses. The technology comes from the connection_technologies setting, keyed by the system, or else from the technology attribute of the asset or the database above it. Everything else, and any technical asset whose technology is not known, stays under Collibra.

const providerCollibra = "Collibra"

// kind is what an asset is to the plugin, from its Collibra asset type or the nearest parent type the plugin knows.
type kind int

const (
	kindOther kind = iota
	kindDatabase
	kindSchema
	kindTable
	kindView
	kindColumn
	kindBusinessTerm
)

// kindByPublicID maps the public IDs of Collibra's built-in asset types to the kind the plugin treats them as. A custom type inherits the kind of its nearest built-in parent.
var kindByPublicID = map[string]kind{
	"Database":     kindDatabase,
	"Schema":       kindSchema,
	"Table":        kindTable,
	"DatabaseView": kindView,
	"View":         kindView,
	"Column":       kindColumn,
	"BusinessTerm": kindBusinessTerm,
}

// levels are the parts of a technical asset's full name.
type levels struct {
	system, database, schema, name string
}

// splitFullName splits a full name on Collibra's > separator.
func splitFullName(fullName string) []string {
	parts := strings.Split(fullName, ">")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// parseLevels reads the levels of a database, schema, table or view from its full name, from the end. It reports false when a level the kind needs is missing.
func parseLevels(k kind, fullName string) (levels, bool) {
	parts := splitFullName(fullName)
	at := func(fromEnd int) string {
		if i := len(parts) - fromEnd; i >= 0 {
			return parts[i]
		}
		return ""
	}
	var l levels
	switch k {
	case kindDatabase:
		l = levels{system: at(2), database: at(1)}
		return l, l.database != ""
	case kindSchema:
		l = levels{system: at(3), database: at(2), schema: at(1)}
		return l, l.database != "" && l.schema != ""
	case kindTable, kindView:
		l = levels{system: at(4), database: at(3), schema: at(2), name: at(1)}
		return l, l.database != "" && l.schema != "" && l.name != ""
	}
	return levels{}, false
}

// systemOf returns the system an asset's full name starts with, for an asset of a kind whose levels are known.
func systemOf(k kind, fullName string) string {
	if k == kindColumn {
		parts := splitFullName(fullName)
		if len(parts) >= 5 {
			return parts[len(parts)-5]
		}
		return ""
	}
	l, _ := parseLevels(k, fullName)
	return l.system
}

// schemaAssetProviders are the providers whose own plugin catalogues a schema as an asset of type Schema named database.schema, read from test/e2e/plugins/snowflake/expected.json. Other technologies either group tables by schema, which the projection's GroupSchema covers, or have no schema asset.
var schemaAssetProviders = map[string]bool{"Snowflake": true}

// placement is where an asset lands in Marmot.
type placement struct {
	// mrn is the asset's MRN without a zone.
	mrn mrn.MRN
	// assetType and provider are the asset's type and provider.
	assetType, provider string
	// native is set when the MRN is the one a native Marmot plugin gives the same object.
	native bool
	// skip is set for a technical asset of a known technology that its native plugin does not catalogue, such as a PostgreSQL schema: it is not sent.
	skip bool
}

// placeNative maps a database, schema, table or view of a known technology to the MRN its native plugin gives it. It reports false when the technology is unknown or the full name does not parse.
func placeNative(k kind, fullName, technology string) (placement, bool) {
	p, ok := projection.Lookup(technology)
	if !ok {
		return placement{}, false
	}
	l, ok := parseLevels(k, fullName)
	if !ok {
		return placement{}, false
	}
	pl := placement{provider: p.TableProvider, native: true}
	switch k {
	case kindDatabase:
		if p.Group != projection.GroupDatabase {
			return placement{skip: true}, true
		}
		pl.assetType = p.GroupType
		pl.mrn = mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(l.database, "")...)
	case kindSchema:
		switch {
		case p.Group == projection.GroupSchema:
			pl.assetType = p.GroupType
			pl.mrn = mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(l.database, l.schema)...)
		case schemaAssetProviders[p.TableProvider]:
			pl.assetType = "Schema"
			pl.mrn = mrn.Asset("Schema", p.TableProvider, l.database, l.schema)
		default:
			return placement{skip: true}, true
		}
	case kindTable:
		pl.assetType = p.TableType
		pl.mrn = p.TableMRN(p.TableType, l.database, l.schema, l.name)
	case kindView:
		pl.assetType = "View"
		pl.mrn = p.TableMRN("View", l.database, l.schema, l.name)
	default:
		return placement{}, false
	}
	return pl, true
}

// placeOwn names an asset Collibra owns, or one whose technology is not known, under Collibra: by its type, the communities and domain that hold it and its full name, which is unique within the domain.
func placeOwn(typeName string, domainPath []string, fullName string) placement {
	assetType := strings.TrimSpace(typeName)
	if assetType == "" {
		assetType = "Asset"
	}
	path := append(append([]string{}, domainPath...), fullName)
	return placement{mrn: mrn.Asset(assetType, providerCollibra, path...), assetType: assetType, provider: providerCollibra}
}

// mrnFor names one of Collibra's own containers, a community or domain, by the names of the communities above it and its own.
func mrnFor(assetType string, path []string, zone string) string {
	return mrn.Asset(assetType, providerCollibra, path...).WithZone(zone).String()
}
