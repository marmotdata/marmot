package eventhubs

// Asset types.
const (
	namespaceType     = "Namespace"
	eventHubType      = "Event Hub"
	consumerGroupType = "Consumer Group"
	schemaGroupType   = "Schema Group"
	schemaType        = "Schema"
)

// NamespaceFields represents Azure Event Hubs namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	SubscriptionID         string `json:"subscription_id" metadata:"subscription_id" description:"Azure subscription holding the namespace"`
	ResourceGroup          string `json:"resource_group" metadata:"resource_group" description:"Resource group holding the namespace"`
	Location               string `json:"location" metadata:"location" description:"Azure region of the namespace"`
	SKU                    string `json:"sku" metadata:"sku" description:"Pricing tier: Basic, Standard or Premium"`
	Status                 string `json:"status" metadata:"status" description:"Namespace status, such as Active"`
	ProvisioningState      string `json:"provisioning_state" metadata:"provisioning_state" description:"Provisioning state, such as Succeeded"`
	CreatedAt              string `json:"created_at" metadata:"created_at" description:"When the namespace was created"`
	Endpoint               string `json:"endpoint" metadata:"endpoint" description:"Endpoint clients connect to"`
	KafkaEnabled           bool   `json:"kafka_enabled" metadata:"kafka_enabled" description:"Whether the namespace serves the Kafka protocol"`
	KafkaEndpoint          string `json:"kafka_endpoint" metadata:"kafka_endpoint" description:"Bootstrap server Kafka clients connect to, when Kafka is enabled"`
	ZoneRedundant          bool   `json:"zone_redundant" metadata:"zone_redundant" description:"Whether the namespace spreads over availability zones"`
	AutoInflate            bool   `json:"auto_inflate" metadata:"auto_inflate" description:"Whether throughput units grow with load"`
	MaximumThroughputUnits int    `json:"maximum_throughput_units" metadata:"maximum_throughput_units" description:"Most throughput units auto-inflate may reach"`
	MinimumTLSVersion      string `json:"minimum_tls_version" metadata:"minimum_tls_version" description:"Oldest TLS version clients may use"`
	PublicNetworkAccess    string `json:"public_network_access" metadata:"public_network_access" description:"Enabled, Disabled or SecuredByPerimeter"`
	LocalAuthDisabled      bool   `json:"local_auth_disabled" metadata:"local_auth_disabled" description:"Whether shared access keys are turned off, leaving Entra ID sign-in only"`
	URL                    string `json:"url" metadata:"url" description:"Namespace in the Azure portal"`
}

// EventHubFields represents Azure Event Hubs event hub metadata fields
// +marmot:metadata
type EventHubFields struct {
	Namespace                string   `json:"namespace" metadata:"namespace" description:"Namespace holding the event hub"`
	PartitionCount           int      `json:"partition_count" metadata:"partition_count" description:"Number of partitions"`
	PartitionIDs             []string `json:"partition_ids" metadata:"partition_ids" description:"Partition identifiers"`
	Status                   string   `json:"status" metadata:"status" description:"Active, Disabled, SendDisabled or ReceiveDisabled"`
	CreatedAt                string   `json:"created_at" metadata:"created_at" description:"When the event hub was created"`
	RetentionHours           int64    `json:"retention_hours" metadata:"retention_hours" description:"How long events are kept, in hours"`
	CleanupPolicy            string   `json:"cleanup_policy" metadata:"cleanup_policy" description:"Delete, or Compact for a compacted event hub"`
	TombstoneRetentionHours  int      `json:"tombstone_retention_hours" metadata:"tombstone_retention_hours" description:"How long a compacted event hub keeps tombstones, in hours"`
	CaptureEnabled           bool     `json:"capture_enabled" metadata:"capture_enabled" description:"Whether Capture writes events to storage"`
	CaptureEncoding          string   `json:"capture_encoding" metadata:"capture_encoding" description:"File format Capture writes, Avro or Parquet"`
	CaptureIntervalSeconds   int      `json:"capture_interval_seconds" metadata:"capture_interval_seconds" description:"Most seconds between Capture files"`
	CaptureSizeLimitBytes    int64    `json:"capture_size_limit_bytes" metadata:"capture_size_limit_bytes" description:"Size at which Capture starts a new file"`
	CaptureSkipEmpty         bool     `json:"capture_skip_empty_archives" metadata:"capture_skip_empty_archives" description:"Whether Capture skips files for windows with no events"`
	CaptureDestination       string   `json:"capture_destination" metadata:"capture_destination" description:"Capture destination, such as EventHubArchive.AzureBlockBlob"`
	CaptureStorageAccount    string   `json:"capture_storage_account" metadata:"capture_storage_account" description:"Storage account Capture writes to"`
	CaptureContainer         string   `json:"capture_container" metadata:"capture_container" description:"Blob container Capture writes to"`
	CaptureArchiveNameFormat string   `json:"capture_archive_name_format" metadata:"capture_archive_name_format" description:"Path pattern of the files Capture writes"`
}

// ConsumerGroupFields represents Azure Event Hubs consumer group metadata fields
// +marmot:metadata
type ConsumerGroupFields struct {
	Namespace    string `json:"namespace" metadata:"namespace" description:"Namespace holding the event hub"`
	EventHub     string `json:"event_hub" metadata:"event_hub" description:"Event hub the consumer group reads"`
	CreatedAt    string `json:"created_at" metadata:"created_at" description:"When the consumer group was created"`
	UserMetadata string `json:"user_metadata" metadata:"user_metadata" description:"Free text the owner stored on the consumer group"`
}

// SchemaGroupFields represents Azure Event Hubs schema group metadata fields
// +marmot:metadata
type SchemaGroupFields struct {
	Namespace           string `json:"namespace" metadata:"namespace" description:"Namespace holding the schema registry"`
	SchemaType          string `json:"schema_type" metadata:"schema_type" description:"Format of the group's schemas, such as Avro or Json"`
	SchemaCompatibility string `json:"schema_compatibility" metadata:"schema_compatibility" description:"Compatibility a new version must keep: None, Backward or Forward"`
	CreatedAt           string `json:"created_at" metadata:"created_at" description:"When the schema group was created"`
}

// SchemaFields represents Azure Event Hubs schema registry schema metadata fields
// +marmot:metadata
type SchemaFields struct {
	Namespace   string `json:"namespace" metadata:"namespace" description:"Namespace holding the schema registry"`
	SchemaGroup string `json:"schema_group" metadata:"schema_group" description:"Schema group holding the schema"`
	Format      string `json:"format" metadata:"format" description:"Schema format, such as Avro or Json"`
	Version     int    `json:"version" metadata:"version" description:"Latest version, the one read"`
	SchemaID    string `json:"schema_id" metadata:"schema_id" description:"Registry ID of that version"`
}
