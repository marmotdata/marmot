package qdrant

// CollectionFields represents Qdrant collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionName         string         `json:"collection_name" metadata:"collection_name" description:"Collection name"`
	Vectors                map[string]any `json:"vectors" metadata:"vectors" description:"Dense vectors by name, each with its size, distance and storage settings; a collection with one unnamed vector lists it as default"`
	SparseVectors          map[string]any `json:"sparse_vectors" metadata:"sparse_vectors" description:"Sparse vectors by name, with their modifier and index settings"`
	ShardNumber            int64          `json:"shard_number" metadata:"shard_number" description:"Number of shards"`
	ShardingMethod         string         `json:"sharding_method" metadata:"sharding_method" description:"auto, or custom when the application picks each point's shard"`
	ReplicationFactor      int64          `json:"replication_factor" metadata:"replication_factor" description:"Copies kept of each shard"`
	WriteConsistencyFactor int64          `json:"write_consistency_factor" metadata:"write_consistency_factor" description:"Replicas that must confirm a write"`
	OnDiskPayload          bool           `json:"on_disk_payload" metadata:"on_disk_payload" description:"Whether payloads are stored on disk rather than in memory"`
	HNSWConfig             map[string]any `json:"hnsw_config" metadata:"hnsw_config" description:"HNSW index settings, such as m and ef_construct"`
	OptimizerConfig        map[string]any `json:"optimizer_config" metadata:"optimizer_config" description:"Optimizer settings, such as indexing_threshold"`
	QuantizationConfig     map[string]any `json:"quantization_config" metadata:"quantization_config" description:"Quantization settings, when the collection quantizes its vectors"`
	Aliases                []string       `json:"aliases" metadata:"aliases" description:"Aliases that point at the collection"`
	Snapshots              []string       `json:"snapshots" metadata:"snapshots" description:"Names of the collection's snapshots"`
	CreatedAt              string         `json:"created_at" metadata:"created_at" description:"When the collection was created, on Qdrant versions that report it"`
}

// AliasFields represents Qdrant alias metadata fields
// +marmot:metadata
type AliasFields struct {
	AliasName      string `json:"alias_name" metadata:"alias_name" description:"Alias name"`
	CollectionName string `json:"collection_name" metadata:"collection_name" description:"Collection the alias points at"`
}
