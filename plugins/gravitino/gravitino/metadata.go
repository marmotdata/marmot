package gravitino

// GravitinoFields records where in Gravitino an asset came from. It is set on every asset this plugin sends, under the gravitino key.
// +marmot:metadata
type GravitinoFields struct {
	Metalake        string            `json:"gravitino.metalake" metadata:"gravitino.metalake" description:"Gravitino metalake the object belongs to"`
	Catalog         string            `json:"gravitino.catalog" metadata:"gravitino.catalog" description:"Gravitino catalog the object belongs to"`
	CatalogProvider string            `json:"gravitino.catalog_provider" metadata:"gravitino.catalog_provider" description:"Provider of the Gravitino catalog, for example hive, jdbc-postgresql or kafka"`
	FullName        string            `json:"gravitino.full_name" metadata:"gravitino.full_name" description:"Name of the object in Gravitino, as catalog.schema.object"`
	Properties      map[string]string `json:"gravitino.properties" metadata:"gravitino.properties" description:"Properties Gravitino holds for the object, without any whose name suggests a password, secret, token, key or credential"`
}

// CurationFields holds the governance Gravitino records on an object.
// +marmot:metadata
type CurationFields struct {
	Owners   []string `json:"owners" metadata:"owners" description:"Name of the Gravitino user or group that owns the object"`
	Policies []string `json:"policies" metadata:"policies" description:"Gravitino policies applied to the object through its tags"`
	Domains  []string `json:"domains" metadata:"domains" description:"Published Gravitino domains the object belongs to directly"`
}

// CatalogFields describes a Gravitino catalog.
// +marmot:metadata
type CatalogFields struct {
	CatalogType     string `json:"catalog_type" metadata:"catalog_type" description:"Kind of catalog: relational, fileset, messaging or model"`
	CatalogProvider string `json:"catalog_provider" metadata:"catalog_provider" description:"System the catalog reads, for example hive, lakehouse-iceberg, jdbc-postgresql or kafka"`
}

// FilesetFields describes a Gravitino fileset.
// +marmot:metadata
type FilesetFields struct {
	FilesetType      string   `json:"fileset_type" metadata:"fileset_type" description:"managed when Gravitino owns the files, external when it only points at them"`
	StorageLocations []string `json:"storage_locations" metadata:"storage_locations" description:"Where the fileset's files are stored"`
}

// ModelFields describes a Gravitino model.
// +marmot:metadata
type ModelFields struct {
	LatestVersion int `json:"latest_version" metadata:"latest_version" description:"Latest version number Gravitino reports for the model"`
}
