package pulsar

// TenantFields represents Pulsar tenant metadata fields
// +marmot:metadata
type TenantFields struct {
	Tenant          string   `json:"tenant" metadata:"tenant" description:"Tenant name"`
	AdminRoles      []string `json:"admin_roles" metadata:"admin_roles" description:"Roles that administer the tenant"`
	AllowedClusters []string `json:"allowed_clusters" metadata:"allowed_clusters" description:"Clusters the tenant may use"`
}

// NamespaceFields represents Pulsar namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	Namespace                   string   `json:"namespace" metadata:"namespace" description:"Namespace as tenant/namespace"`
	ReplicationClusters         []string `json:"replication_clusters" metadata:"replication_clusters" description:"Clusters the namespace replicates to"`
	RetentionTimeMinutes        int      `json:"retention_time_minutes" metadata:"retention_time_minutes" description:"Minutes acknowledged messages are kept, -1 for ever; absent when the broker default applies"`
	RetentionSizeMB             int64    `json:"retention_size_mb" metadata:"retention_size_mb" description:"Megabytes of acknowledged messages kept per topic, -1 for no limit"`
	MessageTTLSeconds           int      `json:"message_ttl_seconds" metadata:"message_ttl_seconds" description:"Seconds before unacknowledged messages expire, 0 for never; absent when the broker default applies"`
	BacklogQuotaLimitBytes      int64    `json:"backlog_quota_limit_bytes" metadata:"backlog_quota_limit_bytes" description:"Backlog size quota in bytes"`
	BacklogQuotaLimitSeconds    int64    `json:"backlog_quota_limit_seconds" metadata:"backlog_quota_limit_seconds" description:"Backlog age quota in seconds, -1 for none"`
	BacklogQuotaPolicy          string   `json:"backlog_quota_policy" metadata:"backlog_quota_policy" description:"What happens when the backlog quota is reached"`
	SchemaCompatibilityStrategy string   `json:"schema_compatibility_strategy" metadata:"schema_compatibility_strategy" description:"How new schema versions must relate to earlier ones"`
	AllowAutoUpdateSchema       bool     `json:"allow_auto_update_schema" metadata:"allow_auto_update_schema" description:"Whether producers may register new schema versions"`
	SchemaValidationEnforced    bool     `json:"schema_validation_enforced" metadata:"schema_validation_enforced" description:"Whether producers without a schema are refused"`
	EncryptionRequired          bool     `json:"encryption_required" metadata:"encryption_required" description:"Whether messages must be encrypted"`
	DeduplicationEnabled        bool     `json:"deduplication_enabled" metadata:"deduplication_enabled" description:"Whether message deduplication is on; absent when the broker default applies"`
}

// TopicFields represents Pulsar topic metadata fields
// +marmot:metadata
type TopicFields struct {
	TopicName     string   `json:"topic_name" metadata:"topic_name" description:"Full topic name, such as persistent://tenant/namespace/topic"`
	Persistence   string   `json:"persistence" metadata:"persistence" description:"persistent or non-persistent"`
	Partitions    int      `json:"partitions" metadata:"partitions" description:"Number of partitions, 0 for a topic that is not partitioned"`
	Subscriptions []string `json:"subscriptions" metadata:"subscriptions" description:"Names of the topic's subscriptions"`
	SchemaType    string   `json:"schema_type" metadata:"schema_type" description:"Type of the topic's schema, such as AVRO, JSON or PROTOBUF"`
	SchemaVersion int64    `json:"schema_version" metadata:"schema_version" description:"Version of the topic's latest schema"`
}

// FunctionFields represents Pulsar Function metadata fields
// +marmot:metadata
type FunctionFields struct {
	Namespace            string         `json:"namespace" metadata:"namespace" description:"Namespace the function runs in"`
	Runtime              string         `json:"runtime" metadata:"runtime" description:"JAVA, PYTHON or GO"`
	ClassName            string         `json:"class_name" metadata:"class_name" description:"Class or module that implements the function"`
	Package              string         `json:"package" metadata:"package" description:"Where the function's package comes from"`
	Parallelism          int            `json:"parallelism" metadata:"parallelism" description:"Number of instances"`
	ProcessingGuarantees string         `json:"processing_guarantees" metadata:"processing_guarantees" description:"ATLEAST_ONCE, ATMOST_ONCE, EFFECTIVELY_ONCE or MANUAL"`
	Inputs               []string       `json:"inputs" metadata:"inputs" description:"Topics the function reads"`
	TopicsPattern        string         `json:"topics_pattern" metadata:"topics_pattern" description:"Regular expressions of topics the function reads"`
	Output               string         `json:"output" metadata:"output" description:"Topic the function writes"`
	LogTopic             string         `json:"log_topic" metadata:"log_topic" description:"Topic the function logs to"`
	SubscriptionName     string         `json:"subscription_name" metadata:"subscription_name" description:"Subscription the function reads its inputs through"`
	UserConfig           map[string]any `json:"user_config" metadata:"user_config" description:"User config settings whose names do not suggest a credential"`
}

// ConnectorFields represents Pulsar IO source and sink metadata fields
// +marmot:metadata
type ConnectorFields struct {
	ConnectorKind        string         `json:"connector_kind" metadata:"connector_kind" description:"source or sink"`
	Namespace            string         `json:"namespace" metadata:"namespace" description:"Namespace the connector runs in"`
	Archive              string         `json:"archive" metadata:"archive" description:"Connector package, such as builtin://jdbc-postgres"`
	ClassName            string         `json:"class_name" metadata:"class_name" description:"Class that implements the connector"`
	Parallelism          int            `json:"parallelism" metadata:"parallelism" description:"Number of instances"`
	ProcessingGuarantees string         `json:"processing_guarantees" metadata:"processing_guarantees" description:"Delivery guarantee"`
	Topic                string         `json:"topic" metadata:"topic" description:"Topic a source writes"`
	Inputs               []string       `json:"inputs" metadata:"inputs" description:"Topics a sink reads"`
	TopicsPattern        string         `json:"topics_pattern" metadata:"topics_pattern" description:"Regular expressions of topics a sink reads"`
	SubscriptionName     string         `json:"subscription_name" metadata:"subscription_name" description:"Subscription a sink reads its inputs through"`
	Configs              map[string]any `json:"configs" metadata:"configs" description:"Connector settings whose names do not suggest a credential; URLs keep only their host and path"`
}
