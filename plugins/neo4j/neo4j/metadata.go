package neo4j

import pluginsdk "github.com/marmotdata/plugin-sdk"

// DatabaseFields are the metadata of a Neo4j database.
// +marmot:metadata
type DatabaseFields struct {
	Database     string `json:"database" metadata:"database" description:"Database name"`
	DatabaseType string `json:"database_type" metadata:"database_type" description:"Database type, such as standard"`
	Access       string `json:"access" metadata:"access" description:"read-write or read-only"`
	Default      bool   `json:"default" metadata:"default" description:"Whether this is the server's default database"`
}

// SchemaObject is one constraint or index on a label or relationship type.
type SchemaObject struct {
	Name       string   `json:"name" description:"Constraint or index name"`
	Type       string   `json:"type" description:"Constraint type, such as UNIQUENESS, or index type, such as RANGE or TEXT"`
	Properties []string `json:"properties" description:"Properties it covers, in order"`
}

// LabelFields are the metadata of a node label.
// +marmot:metadata
type LabelFields struct {
	Database                  string         `json:"database" metadata:"database" description:"Database name"`
	Label                     string         `json:"label" metadata:"label" description:"Label name, exactly as Neo4j stores it"`
	OtherLabels               []string       `json:"other_labels" metadata:"other_labels" description:"Labels that nodes with this label also carry"`
	OutgoingRelationshipTypes []string       `json:"outgoing_relationship_types" metadata:"outgoing_relationship_types" description:"Relationship types that start at nodes with this label"`
	IncomingRelationshipTypes []string       `json:"incoming_relationship_types" metadata:"incoming_relationship_types" description:"Relationship types that end at nodes with this label"`
	Constraints               []SchemaObject `json:"constraints" metadata:"constraints" description:"Constraints on the label"`
	Indexes                   []SchemaObject `json:"indexes" metadata:"indexes" description:"Indexes on the label, apart from those a constraint owns"`
}

// RelationshipFields are the metadata of a relationship type.
// +marmot:metadata
type RelationshipFields struct {
	Database         string         `json:"database" metadata:"database" description:"Database name"`
	RelationshipType string         `json:"relationship_type" metadata:"relationship_type" description:"Relationship type, exactly as Neo4j stores it"`
	Patterns         []string       `json:"patterns" metadata:"patterns" description:"The label pairs the type connects, such as (:Person)-[:KNOWS]->(:Person)"`
	StartLabels      []string       `json:"start_labels" metadata:"start_labels" description:"Labels of the nodes relationships of this type start at"`
	EndLabels        []string       `json:"end_labels" metadata:"end_labels" description:"Labels of the nodes relationships of this type end at"`
	Constraints      []SchemaObject `json:"constraints" metadata:"constraints" description:"Constraints on the relationship type"`
	Indexes          []SchemaObject `json:"indexes" metadata:"indexes" description:"Indexes on the relationship type, apart from those a constraint owns"`
}

func assetSchemas() []pluginsdk.AssetSchema {
	return []pluginsdk.AssetSchema{
		pluginsdk.AssetSchemaOf(DatabaseFields{}, typeDatabase, "Neo4j database metadata fields"),
		pluginsdk.AssetSchemaOf(LabelFields{}, typeLabel, "Neo4j node label metadata fields"),
		pluginsdk.AssetSchemaOf(RelationshipFields{}, typeRelationship, "Neo4j relationship type metadata fields"),
	}
}
