package rabbitmq

// VHostFields defines metadata fields for RabbitMQ virtual hosts.
// +marmot:metadata
type VHostFields struct {
	VHost                 string           `json:"vhost" metadata:"vhost" description:"Name of the virtual host"`
	DefaultQueueType      string           `json:"default_queue_type" metadata:"default_queue_type" description:"Queue type a queue declared without one gets (classic, quorum or stream)"`
	Tracing               bool             `json:"tracing" metadata:"tracing" description:"Whether the firehose tracer is on"`
	ProtectedFromDeletion bool             `json:"protected_from_deletion" metadata:"protected_from_deletion" description:"Whether the virtual host is protected from deletion (RabbitMQ 4.0 and later)"`
	VHostTags             []string         `json:"vhost_tags" metadata:"vhost_tags" description:"Tags set on the virtual host in RabbitMQ"`
	Policies              []map[string]any `json:"policies" metadata:"policies" description:"Policies in the virtual host: name, pattern, apply_to, priority and definition"`
	Shovels               []map[string]any `json:"shovels" metadata:"shovels" description:"Dynamic shovels in the virtual host, with their source and destination; URIs carry no credentials"`
	FederationUpstreams   []map[string]any `json:"federation_upstreams" metadata:"federation_upstreams" description:"Federation upstreams in the virtual host, with their URI, exchange and queue; URIs carry no credentials"`
}

// ExchangeFields defines metadata fields for RabbitMQ exchanges.
// +marmot:metadata
type ExchangeFields struct {
	VHost        string         `json:"vhost" metadata:"vhost" description:"Virtual host the exchange is in"`
	ExchangeType string         `json:"exchange_type" metadata:"exchange_type" description:"Routing type: direct, fanout, topic, headers or a plugin's type"`
	Durable      bool           `json:"durable" metadata:"durable" description:"Whether the exchange survives a broker restart"`
	AutoDelete   bool           `json:"auto_delete" metadata:"auto_delete" description:"Whether the exchange is deleted when its last binding goes"`
	Internal     bool           `json:"internal" metadata:"internal" description:"Whether clients may only reach the exchange through another exchange"`
	Arguments    map[string]any `json:"arguments" metadata:"arguments" description:"Optional arguments the exchange was declared with, such as alternate-exchange"`
	Policy       string         `json:"policy" metadata:"policy" description:"Name of the policy that applies to the exchange, empty when none does"`
}

// QueueFields defines metadata fields for RabbitMQ queues and streams.
// +marmot:metadata
type QueueFields struct {
	VHost           string         `json:"vhost" metadata:"vhost" description:"Virtual host the queue is in"`
	QueueType       string         `json:"queue_type" metadata:"queue_type" description:"Queue type: classic, quorum or stream"`
	Durable         bool           `json:"durable" metadata:"durable" description:"Whether the queue survives a broker restart"`
	AutoDelete      bool           `json:"auto_delete" metadata:"auto_delete" description:"Whether the queue is deleted when its last consumer goes"`
	Exclusive       bool           `json:"exclusive" metadata:"exclusive" description:"Whether the queue belongs to one connection"`
	Arguments       map[string]any `json:"arguments" metadata:"arguments" description:"Optional arguments the queue was declared with, such as x-queue-type or x-max-length"`
	Policy          string         `json:"policy" metadata:"policy" description:"Name of the policy that applies to the queue, empty when none does"`
	OperatorPolicy  string         `json:"operator_policy" metadata:"operator_policy" description:"Name of the operator policy that applies to the queue, empty when none does"`
	EffectivePolicy map[string]any `json:"effective_policy" metadata:"effective_policy" description:"Policy keys in force on the queue, from its policy and operator policy together"`
}
