package atlas

// AtlasFields records where in Atlas or Purview an asset came from. It is set on every asset this plugin sends, under the atlas key.
// +marmot:metadata
type AtlasFields struct {
	TypeName           string                    `json:"atlas.type_name" metadata:"atlas.type_name" description:"Atlas type of the entity, for example hive_table or azure_sql_table"`
	QualifiedName      string                    `json:"atlas.qualified_name" metadata:"atlas.qualified_name" description:"Qualified name of the entity, unique within its type"`
	GUID               string                    `json:"atlas.guid" metadata:"atlas.guid" description:"GUID of the entity in Atlas or Purview"`
	Cluster            string                    `json:"atlas.cluster" metadata:"atlas.cluster" description:"Atlas cluster the entity belongs to, from its qualified name"`
	Collection         string                    `json:"atlas.collection" metadata:"atlas.collection" description:"ID of the Purview collection that holds the entity"`
	TableType          string                    `json:"atlas.table_type" metadata:"atlas.table_type" description:"Kind of Hive table, for example MANAGED_TABLE, EXTERNAL_TABLE or VIRTUAL_VIEW"`
	Parameters         map[string]string         `json:"atlas.parameters" metadata:"atlas.parameters" description:"Parameters Atlas records for a Hive database or table, without statistics that change as data is written and without any whose name or value suggests a credential"`
	BusinessMetadata   map[string]map[string]any `json:"atlas.business_metadata" metadata:"atlas.business_metadata" description:"Business metadata set on the entity, by business metadata name and attribute, without any attribute whose name or value suggests a credential"`
	CustomAttributes   map[string]string         `json:"atlas.custom_attributes" metadata:"atlas.custom_attributes" description:"Custom attributes set on the entity, without any whose name or value suggests a credential"`
	ProcessInputCount  int                       `json:"atlas.input_count" metadata:"atlas.input_count" description:"Number of datasets a process reads"`
	ProcessOutputCount int                       `json:"atlas.output_count" metadata:"atlas.output_count" description:"Number of datasets a process writes"`
}

// CurationFields holds the people Atlas records on an entity.
// +marmot:metadata
type CurationFields struct {
	Owners []string `json:"owners" metadata:"owners" description:"User names in the entity's owner attribute. A value that is an email address or an object ID is left out"`
}
