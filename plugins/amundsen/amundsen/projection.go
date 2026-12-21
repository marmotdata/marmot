package amundsen

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Amundsen is a catalog, not a data system: every node in it describes something that lives somewhere else. A table under Amundsen's "postgres" database is a PostgreSQL table, so Marmot catalogues it as one, under the provider and MRN the native plugin for that technology produces, looked up in the SDK's shared projection table.

// projectionFor returns the projection for an Amundsen Database.name, which holds the technology rather than a database. Amundsen's cluster is passed as the database level. A technology the shared table does not know keeps the Amundsen name as the provider, first letter upper cased, and is named schema.table, as earlier releases did.
func projectionFor(technology string) projection.Projection {
	p, ok := projection.Lookup(technology)
	if !ok {
		p.Provider = titleFirst(technology)
		p.TableProvider = p.Provider
		p.Shape = projection.ShapeSchemaName
		p.LegacyShape = projection.ShapeSchemaName
	}
	return p
}

// dashboardProviderFor returns the Marmot provider for the product prefix of an Amundsen dashboard key ("superset_dashboard://..."). An unknown product keeps its own name, first letter upper cased, the same fallback projectionFor applies to tables.
func dashboardProviderFor(product string) string {
	if p, ok := projection.Lookup(product); ok {
		return p.Provider
	}
	return titleFirst(product)
}

// earlierProviders holds the providers earlier releases filed a technology under where the shared table now names it as its native plugin does, so the old MRN can be listed in PreviousMRNs and the asset moved instead of replaced.
var earlierProviders = map[string]string{
	"databricks": "Databricks",
	"powerbi":    "PowerBI",
}

// earlierProvider returns the provider earlier releases used for a technology, or "" when it has not changed.
func earlierProvider(technology string) string {
	return earlierProviders[strings.ToLower(strings.TrimSpace(technology))]
}

// titleFirst upper cases the first character and leaves the rest alone, so an unrecognised "vitess" reads as "Vitess" without mangling a name that already has capitals.
func titleFirst(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	runes := []rune(s)
	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}
