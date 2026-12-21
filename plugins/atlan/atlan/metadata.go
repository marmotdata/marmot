package atlan

// AtlanFields records where in Atlan an asset came from, with its certificate and custom metadata. It is set on every asset this plugin sends, under the atlan key.
// +marmot:metadata
type AtlanFields struct {
	TypeName                string                    `json:"atlan.type_name" metadata:"atlan.type_name" description:"Atlan type of the asset, for example Table, KafkaTopic or Process"`
	QualifiedName           string                    `json:"atlan.qualified_name" metadata:"atlan.qualified_name" description:"Qualified name of the asset in Atlan, such as default/snowflake/1700000000/DB/SCHEMA/TABLE"`
	GUID                    string                    `json:"atlan.guid" metadata:"atlan.guid" description:"GUID of the asset in Atlan"`
	ConnectorName           string                    `json:"atlan.connector_name" metadata:"atlan.connector_name" description:"Connector of the asset's connection in Atlan, such as snowflake or dbt"`
	ConnectionQualifiedName string                    `json:"atlan.connection_qualified_name" metadata:"atlan.connection_qualified_name" description:"Qualified name of the Atlan connection the asset belongs to"`
	ConnectionCategory      string                    `json:"atlan.connection_category" metadata:"atlan.connection_category" description:"Category Atlan gives a connection, such as warehouse or bi"`
	CertificateStatus       string                    `json:"atlan.certificate_status" metadata:"atlan.certificate_status" description:"Certificate of the asset in Atlan: VERIFIED, DRAFT or DEPRECATED"`
	CertificateMessage      string                    `json:"atlan.certificate_message" metadata:"atlan.certificate_message" description:"Message left with the asset's certificate"`
	CustomMetadata          map[string]map[string]any `json:"atlan.custom_metadata" metadata:"atlan.custom_metadata" description:"Custom metadata set on the asset, by set and attribute display name, without archived attributes or any whose name or value suggests a credential"`
	InputCount              int                       `json:"atlan.input_count" metadata:"atlan.input_count" description:"Number of assets a process reads"`
	OutputCount             int                       `json:"atlan.output_count" metadata:"atlan.output_count" description:"Number of assets a process writes"`
}

// CurationFields holds the owners Atlan records on an asset.
// +marmot:metadata
type CurationFields struct {
	Owners      []string `json:"owners" metadata:"owners" description:"User names of the asset's owners in Atlan. A value that is an email address is left out"`
	OwnerGroups []string `json:"owner_groups" metadata:"owner_groups" description:"Names of the Atlan groups that own the asset"`
}
