package openmetadata

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// OpenMetadata is a catalog, not a data system: every entity in it describes something that lives somewhere else. A table under a Postgres service is a PostgreSQL table, so Marmot catalogues it as one, under the provider and MRN the native plugin for that technology produces, looked up by service type in the SDK's shared projection table. Tables, views, stored procedures and the container they hang off use the projection's TableProvider; everything else uses its Provider.

// projectionFor returns the projection for an OpenMetadata serviceType. An unknown service type keeps its own name as the provider with every level in its MRN name.
func projectionFor(serviceType string) projection.Projection {
	p, _ := projection.Lookup(serviceType)
	return p
}

// assetTypeFor maps an OpenMetadata tableType to a Marmot asset type, reusing the type strings Marmot's own plugins emit for the same thing so the assets merge. Marmot's SQL plugins do not distinguish a materialized view from a view, so neither does this.
func assetTypeFor(p projection.Projection, tableType string) string {
	switch tableType {
	case "View", "SecureView", "MaterializedView", "Dynamic":
		return "View"
	case "External":
		return p.ExternalTableType
	case "Regular":
		return p.TableType
	default:
		return "Table"
	}
}

// earlierProviders holds the providers earlier releases filed a service type's assets under where the shared table now names them as the technology's own plugin does, so the old MRN can be listed in PreviousMRNs and the asset moved instead of replaced. Every asset of a Databricks service is a table, a view, a routine or a catalog, so its earlier provider covers them all.
var earlierProviders = map[string]string{
	"databricks":          "Databricks",
	"powerbi":             "PowerBI",
	"powerbireportserver": "PowerBI",
	"kafkaconnect":        "Kafka",
	"dbtcloud":            "DBT",
}

// earlierProvider returns the provider earlier releases used for a service type, or "" when it has not changed.
func earlierProvider(serviceType string) string {
	return earlierProviders[strings.ToLower(strings.TrimSpace(serviceType))]
}
