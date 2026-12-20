package servicebus

// Asset types.
const (
	namespaceType    = "Namespace"
	queueType        = "Queue"
	topicType        = "Topic"
	subscriptionType = "Subscription"
)

// NamespaceFields represents Azure Service Bus namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	SubscriptionID      string `json:"subscription_id" metadata:"subscription_id" description:"Azure subscription holding the namespace"`
	ResourceGroup       string `json:"resource_group" metadata:"resource_group" description:"Resource group holding the namespace"`
	Location            string `json:"location" metadata:"location" description:"Azure region of the namespace"`
	SKU                 string `json:"sku" metadata:"sku" description:"Pricing tier: Basic, Standard or Premium"`
	Status              string `json:"status" metadata:"status" description:"Namespace status, such as Active"`
	ProvisioningState   string `json:"provisioning_state" metadata:"provisioning_state" description:"Provisioning state, such as Succeeded"`
	CreatedAt           string `json:"created_at" metadata:"created_at" description:"When the namespace was created"`
	Endpoint            string `json:"endpoint" metadata:"endpoint" description:"Endpoint clients connect to"`
	ZoneRedundant       bool   `json:"zone_redundant" metadata:"zone_redundant" description:"Whether the namespace spreads over availability zones"`
	MinimumTLSVersion   string `json:"minimum_tls_version" metadata:"minimum_tls_version" description:"Oldest TLS version clients may use"`
	PublicNetworkAccess string `json:"public_network_access" metadata:"public_network_access" description:"Enabled, Disabled or SecuredByPerimeter"`
	LocalAuthDisabled   bool   `json:"local_auth_disabled" metadata:"local_auth_disabled" description:"Whether shared access keys are turned off, leaving Entra ID sign-in only"`
	URL                 string `json:"url" metadata:"url" description:"Namespace in the Azure portal"`
}

// QueueFields represents Azure Service Bus queue metadata fields
// +marmot:metadata
type QueueFields struct {
	Namespace                     string `json:"namespace" metadata:"namespace" description:"Namespace holding the queue"`
	Status                        string `json:"status" metadata:"status" description:"Active, Disabled, SendDisabled or ReceiveDisabled"`
	LockDuration                  string `json:"lock_duration" metadata:"lock_duration" description:"How long a received message stays locked, as an ISO 8601 duration"`
	MaxDeliveryCount              int    `json:"max_delivery_count" metadata:"max_delivery_count" description:"Deliveries before a message is dead-lettered"`
	DefaultMessageTimeToLive      string `json:"default_message_time_to_live" metadata:"default_message_time_to_live" description:"Time to live of a message that sets none, when not unlimited"`
	AutoDeleteOnIdle              string `json:"auto_delete_on_idle" metadata:"auto_delete_on_idle" description:"Idle time after which the queue is deleted, when set"`
	MaxSizeInMegabytes            int64  `json:"max_size_mb" metadata:"max_size_mb" description:"Most the queue may hold, in megabytes"`
	MaxMessageSizeInKilobytes     int64  `json:"max_message_size_kb" metadata:"max_message_size_kb" description:"Largest message the queue takes, in kilobytes"`
	RequiresSession               bool   `json:"requires_session" metadata:"requires_session" description:"Whether messages must carry a session"`
	RequiresDuplicateDetection    bool   `json:"requires_duplicate_detection" metadata:"requires_duplicate_detection" description:"Whether duplicate messages are dropped"`
	DuplicateDetectionWindow      string `json:"duplicate_detection_window" metadata:"duplicate_detection_window" description:"How far back duplicates are detected, with duplicate detection on"`
	DeadLetteringOnExpiration     bool   `json:"dead_lettering_on_expiration" metadata:"dead_lettering_on_expiration" description:"Whether expired messages are dead-lettered"`
	Partitioned                   bool   `json:"partitioned" metadata:"partitioned" description:"Whether the queue is partitioned"`
	Express                       bool   `json:"express" metadata:"express" description:"Whether the queue is an express entity"`
	ForwardTo                     string `json:"forward_to" metadata:"forward_to" description:"Queue or topic messages are forwarded to"`
	ForwardDeadLetteredMessagesTo string `json:"forward_dead_lettered_messages_to" metadata:"forward_dead_lettered_messages_to" description:"Queue or topic dead-lettered messages are forwarded to"`
	CreatedAt                     string `json:"created_at" metadata:"created_at" description:"When the queue was created"`
}

// TopicFields represents Azure Service Bus topic metadata fields
// +marmot:metadata
type TopicFields struct {
	Namespace                  string `json:"namespace" metadata:"namespace" description:"Namespace holding the topic"`
	Status                     string `json:"status" metadata:"status" description:"Active, Disabled, SendDisabled or ReceiveDisabled"`
	DefaultMessageTimeToLive   string `json:"default_message_time_to_live" metadata:"default_message_time_to_live" description:"Time to live of a message that sets none, when not unlimited"`
	AutoDeleteOnIdle           string `json:"auto_delete_on_idle" metadata:"auto_delete_on_idle" description:"Idle time after which the topic is deleted, when set"`
	MaxSizeInMegabytes         int64  `json:"max_size_mb" metadata:"max_size_mb" description:"Most the topic may hold, in megabytes"`
	MaxMessageSizeInKilobytes  int64  `json:"max_message_size_kb" metadata:"max_message_size_kb" description:"Largest message the topic takes, in kilobytes"`
	RequiresDuplicateDetection bool   `json:"requires_duplicate_detection" metadata:"requires_duplicate_detection" description:"Whether duplicate messages are dropped"`
	DuplicateDetectionWindow   string `json:"duplicate_detection_window" metadata:"duplicate_detection_window" description:"How far back duplicates are detected, with duplicate detection on"`
	SupportOrdering            bool   `json:"support_ordering" metadata:"support_ordering" description:"Whether the topic keeps messages in order"`
	Partitioned                bool   `json:"partitioned" metadata:"partitioned" description:"Whether the topic is partitioned"`
	Express                    bool   `json:"express" metadata:"express" description:"Whether the topic is an express entity"`
	CreatedAt                  string `json:"created_at" metadata:"created_at" description:"When the topic was created"`
}

// SubscriptionFields represents Azure Service Bus subscription metadata fields
// +marmot:metadata
type SubscriptionFields struct {
	Namespace                     string   `json:"namespace" metadata:"namespace" description:"Namespace holding the topic"`
	Topic                         string   `json:"topic" metadata:"topic" description:"Topic the subscription receives from"`
	Status                        string   `json:"status" metadata:"status" description:"Active, Disabled, SendDisabled or ReceiveDisabled"`
	LockDuration                  string   `json:"lock_duration" metadata:"lock_duration" description:"How long a received message stays locked, as an ISO 8601 duration"`
	MaxDeliveryCount              int      `json:"max_delivery_count" metadata:"max_delivery_count" description:"Deliveries before a message is dead-lettered"`
	DefaultMessageTimeToLive      string   `json:"default_message_time_to_live" metadata:"default_message_time_to_live" description:"Time to live of a message that sets none, when not unlimited"`
	AutoDeleteOnIdle              string   `json:"auto_delete_on_idle" metadata:"auto_delete_on_idle" description:"Idle time after which the subscription is deleted, when set"`
	RequiresSession               bool     `json:"requires_session" metadata:"requires_session" description:"Whether messages must carry a session"`
	DeadLetteringOnExpiration     bool     `json:"dead_lettering_on_expiration" metadata:"dead_lettering_on_expiration" description:"Whether expired messages are dead-lettered"`
	DeadLetteringOnFilterErrors   bool     `json:"dead_lettering_on_filter_errors" metadata:"dead_lettering_on_filter_errors" description:"Whether messages whose filter fails are dead-lettered"`
	Rules                         []string `json:"rules" metadata:"rules" description:"Rules, each as name: its SQL or correlation filter and any action"`
	ForwardTo                     string   `json:"forward_to" metadata:"forward_to" description:"Queue or topic messages are forwarded to"`
	ForwardDeadLetteredMessagesTo string   `json:"forward_dead_lettered_messages_to" metadata:"forward_dead_lettered_messages_to" description:"Queue or topic dead-lettered messages are forwarded to"`
	CreatedAt                     string   `json:"created_at" metadata:"created_at" description:"When the subscription was created"`
}
