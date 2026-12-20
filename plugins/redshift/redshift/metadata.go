package redshift

// ClusterFields describes the metadata recorded for a provisioned cluster. Its status is left out, since it moves without anyone changing the cluster.
// +marmot:metadata
type ClusterFields struct {
	ClusterIdentifier  string `json:"cluster_identifier" metadata:"cluster_identifier" description:"Identifier of the cluster"`
	NodeType           string `json:"node_type" metadata:"node_type" description:"Node type, such as ra3.xlplus"`
	NumberOfNodes      int64  `json:"number_of_nodes" metadata:"number_of_nodes" description:"Number of compute nodes"`
	ClusterVersion     string `json:"cluster_version" metadata:"cluster_version" description:"Redshift engine version"`
	DBName             string `json:"db_name" metadata:"db_name" description:"Database created with the cluster"`
	Endpoint           string `json:"endpoint" metadata:"endpoint" description:"Host name clients connect to"`
	Port               int64  `json:"port" metadata:"port" description:"Port clients connect to"`
	Encrypted          bool   `json:"encrypted" metadata:"encrypted" description:"Whether the cluster's data is encrypted at rest"`
	PubliclyAccessible bool   `json:"publicly_accessible" metadata:"publicly_accessible" description:"Whether the cluster can be reached from outside its VPC"`
	EnhancedVPCRouting bool   `json:"enhanced_vpc_routing" metadata:"enhanced_vpc_routing" description:"Whether COPY and UNLOAD traffic stays in the VPC"`
	VPCID              string `json:"vpc_id" metadata:"vpc_id" description:"VPC the cluster runs in"`
	AvailabilityZone   string `json:"availability_zone" metadata:"availability_zone" description:"Availability Zone of the cluster"`
	NamespaceARN       string `json:"namespace_arn" metadata:"namespace_arn" description:"ARN of the cluster's namespace, which datashares name"`
	CreatedAt          string `json:"created_at" metadata:"created_at" description:"When the cluster was created"`
}

// WorkgroupFields describes the metadata recorded for a Serverless workgroup.
// +marmot:metadata
type WorkgroupFields struct {
	WorkgroupName      string `json:"workgroup_name" metadata:"workgroup_name" description:"Name of the workgroup"`
	WorkgroupID        string `json:"workgroup_id" metadata:"workgroup_id" description:"ID of the workgroup"`
	NamespaceName      string `json:"namespace_name" metadata:"namespace_name" description:"Namespace holding the workgroup's databases"`
	NamespaceID        string `json:"namespace_id" metadata:"namespace_id" description:"ID of the namespace"`
	DBName             string `json:"db_name" metadata:"db_name" description:"Database created with the namespace"`
	BaseCapacity       int64  `json:"base_capacity" metadata:"base_capacity" description:"Base capacity in Redshift processing units"`
	MaxCapacity        int64  `json:"max_capacity" metadata:"max_capacity" description:"Most capacity the workgroup scales to, in Redshift processing units"`
	Endpoint           string `json:"endpoint" metadata:"endpoint" description:"Host name clients connect to"`
	Port               int64  `json:"port" metadata:"port" description:"Port clients connect to"`
	PubliclyAccessible bool   `json:"publicly_accessible" metadata:"publicly_accessible" description:"Whether the workgroup can be reached from outside its VPC"`
	EnhancedVPCRouting bool   `json:"enhanced_vpc_routing" metadata:"enhanced_vpc_routing" description:"Whether COPY and UNLOAD traffic stays in the VPC"`
	CreatedAt          string `json:"created_at" metadata:"created_at" description:"When the workgroup was created"`
}

// DatabaseFields describes the metadata recorded for a database.
// +marmot:metadata
type DatabaseFields struct {
	Database     string `json:"database" metadata:"database" description:"Name of the database"`
	DatabaseType string `json:"database_type" metadata:"database_type" description:"local for a database in this namespace, shared for one created from a datashare"`
}

// TableFields describes the metadata recorded for a table, view, materialised view or Spectrum external table.
// +marmot:metadata
type TableFields struct {
	Database         string   `json:"database" metadata:"database" description:"Database holding the object"`
	Schema           string   `json:"schema" metadata:"schema" description:"Schema holding the object"`
	TableName        string   `json:"table_name" metadata:"table_name" description:"Name of the object"`
	ObjectType       string   `json:"object_type" metadata:"object_type" description:"table, view, late_binding_view, materialized_view or external_table"`
	DatabaseType     string   `json:"database_type" metadata:"database_type" description:"local, or shared for an object in a datashare database"`
	Comment          string   `json:"comment" metadata:"comment" description:"The object's comment"`
	DistStyle        string   `json:"dist_style" metadata:"dist_style" description:"Distribution style in effect: EVEN, KEY, ALL or AUTO(...)"`
	DistKey          string   `json:"dist_key" metadata:"dist_key" description:"Distribution key column"`
	SortKeys         []string `json:"sort_keys" metadata:"sort_keys" description:"Sort key columns in order"`
	SortKeyType      string   `json:"sort_key_type" metadata:"sort_key_type" description:"compound or interleaved"`
	AutoRefresh      bool     `json:"auto_refresh" metadata:"auto_refresh" description:"Materialised views: whether Redshift refreshes it automatically"`
	AutoRewrite      bool     `json:"auto_rewrite" metadata:"auto_rewrite" description:"Materialised views: whether Redshift may rewrite queries to use it"`
	ExternalDatabase string   `json:"external_database" metadata:"external_database" description:"External tables: the Glue or Hive database behind the external schema"`
	Location         string   `json:"location" metadata:"location" description:"External tables: the S3 location of the data"`
	InputFormat      string   `json:"input_format" metadata:"input_format" description:"External tables: the input format class"`
	SerializationLib string   `json:"serialization_lib" metadata:"serialization_lib" description:"External tables: the serialisation library"`
	PartitionKeys    []string `json:"partition_keys" metadata:"partition_keys" description:"External tables: partition columns in order"`
}

// ColumnFields describes the per-column fields embedded in a table's schema.
type ColumnFields struct {
	ColumnName           string `json:"column_name" metadata:"column_name" description:"Name of the column"`
	DataType             string `json:"data_type" metadata:"data_type" description:"Data type of the column"`
	IsNullable           bool   `json:"is_nullable" metadata:"is_nullable" description:"Whether the column accepts nulls"`
	ColumnDefault        string `json:"column_default" metadata:"column_default" description:"Default value expression"`
	Encoding             string `json:"encoding" metadata:"encoding" description:"Compression encoding"`
	DistKey              bool   `json:"dist_key" metadata:"dist_key" description:"Whether the column is the distribution key"`
	SortKeyPosition      int64  `json:"sort_key_position" metadata:"sort_key_position" description:"Position in the sort key; negative for an interleaved key"`
	PartitionKeyPosition int64  `json:"partition_key_position" metadata:"partition_key_position" description:"External tables: position in the partition key"`
	Comment              string `json:"comment" metadata:"comment" description:"The column's comment"`
}
