package iglu

// VendorFields represents Iglu vendor metadata fields
// +marmot:metadata
type VendorFields struct {
	Vendor      string `json:"vendor" metadata:"vendor" description:"Vendor of the schemas, in reverse domain notation such as com.acme"`
	SchemaCount int    `json:"schema_count" metadata:"schema_count" description:"Number of schemas the vendor has in the registry"`
}

// SchemaFields represents Iglu schema metadata fields
// +marmot:metadata
type SchemaFields struct {
	Vendor        string   `json:"vendor" metadata:"vendor" description:"Vendor of the schema, such as com.acme"`
	SchemaName    string   `json:"schema_name" metadata:"schema_name" description:"Name of the schema within its vendor"`
	Format        string   `json:"format" metadata:"format" description:"Schema format, usually jsonschema"`
	LatestVersion string   `json:"latest_version" metadata:"latest_version" description:"Highest SchemaVer version (MODEL-REVISION-ADDITION); its properties are the asset's fields"`
	Versions      []string `json:"versions" metadata:"versions" description:"Every SchemaVer version in the registry, oldest first"`
	IgluURI       string   `json:"iglu_uri" metadata:"iglu_uri" description:"Iglu URI of the latest version, as trackers reference it"`
	IsPublic      bool     `json:"is_public" metadata:"is_public" description:"Whether an Iglu Server serves the latest version without an API key; only set for Iglu Server registries"`
	CreatedAt     string   `json:"created_at" metadata:"created_at" description:"When the first version was added to the Iglu Server"`
	UpdatedAt     string   `json:"updated_at" metadata:"updated_at" description:"When a version was last changed on the Iglu Server"`
}

// WarehouseTableFields represents metadata on a warehouse table Snowplow loads a schema into
// +marmot:metadata
type WarehouseTableFields struct {
	Loader string `json:"snowplow_loader" metadata:"snowplow_loader" description:"Warehouse whose Snowplow loader creates the table or its columns: snowflake, bigquery, databricks or redshift"`
}
