package weaviate

// CollectionFields represents Weaviate collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionName       string            `json:"collection_name" metadata:"collection_name" description:"Collection (class) name"`
	Vectorizer           string            `json:"vectorizer" metadata:"vectorizer" description:"Vectorizer module of the collection's single vector, or none when objects bring their own vectors"`
	VectorIndex          map[string]any    `json:"vector_index" metadata:"vector_index" description:"Index of the collection's single vector: index type, distance, quantization and HNSW settings"`
	NamedVectors         map[string]any    `json:"named_vectors" metadata:"named_vectors" description:"Named vectors, each with its vectorizer, its safe vectorizer settings and its index"`
	Modules              map[string]any    `json:"modules" metadata:"modules" description:"Module settings of the collection, such as a vectorizer or generative model; only settings that cannot hold a secret are kept"`
	MultiTenancy         bool              `json:"multi_tenancy" metadata:"multi_tenancy" description:"Whether the collection keeps each tenant's objects apart"`
	AutoTenantCreation   bool              `json:"auto_tenant_creation" metadata:"auto_tenant_creation" description:"Whether writing to an unknown tenant creates it, on multi-tenant collections"`
	AutoTenantActivation bool              `json:"auto_tenant_activation" metadata:"auto_tenant_activation" description:"Whether reading a cold tenant activates it, on multi-tenant collections"`
	Tenants              []string          `json:"tenants" metadata:"tenants" description:"Tenant names, sorted, up to the configured limit"`
	TenantActivity       map[string]string `json:"tenant_activity" metadata:"tenant_activity" description:"Activity status of each listed tenant (HOT, COLD, FROZEN), when tenants are only activated manually"`
	ReplicationFactor    int               `json:"replication_factor" metadata:"replication_factor" description:"Copies kept of each shard"`
	AsyncReplication     bool              `json:"async_replication" metadata:"async_replication" description:"Whether replicas are repaired in the background"`
	DeletionStrategy     string            `json:"deletion_strategy" metadata:"deletion_strategy" description:"How replicas settle a conflict between a delete and a write"`
	ShardCount           int               `json:"shard_count" metadata:"shard_count" description:"Shards the collection is split into, on collections without multi-tenancy"`
	ShardingKey          string            `json:"sharding_key" metadata:"sharding_key" description:"Property objects are sharded by"`
	ShardingStrategy     string            `json:"sharding_strategy" metadata:"sharding_strategy" description:"How objects are spread over shards"`
	Aliases              []string          `json:"aliases" metadata:"aliases" description:"Aliases that point at the collection"`
	References           []string          `json:"references" metadata:"references" description:"Collections the collection's cross-reference properties point at"`
}

// AliasFields represents Weaviate alias metadata fields
// +marmot:metadata
type AliasFields struct {
	AliasName      string `json:"alias_name" metadata:"alias_name" description:"Alias name"`
	CollectionName string `json:"collection_name" metadata:"collection_name" description:"Collection the alias points at"`
}
