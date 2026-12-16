# kafka

- **Service**: a single-node KRaft Apache Kafka 4.1.1 (`compose.yml`), configured entirely through environment variables so no `log.*` broker setting turns up in topic configs. Kafka hands clients its advertised listener, so the EXTERNAL listener advertises the host port it is published on, a free port the test picks and passes to compose as `E2E_KAFKA_PORT` (P2-19: no fixed port shared between stacks); seed scripts use the INTERNAL listener on 9092 inside the container.
- **Fixture**: `fixture/seed.sh` creates four topics: `orders` (3 partitions, retention and max message size overrides), `customers` (compacted, with an unmapped `compression.type`), `payments.v1` (a dot in the name) and `Audit_Log` (upper case, segment and retention overrides). The pipeline's tags include `partitions-${partition_count}` to cover tag interpolation.
- **Expected**: one Topic per topic with partition count, replication factor and every config whose source is not the built-in default. Kafka 4.1 writes `min.insync.replicas=1` as a cluster-wide dynamic default at bootstrap, so it appears on every topic.
- **Removal**: `fixture/remove.sh` deletes `payments.v1`; as web/docs/docs/MRNs/index.md documents, its asset is withdrawn and deleted.
- **Break**: `fixture/break.sh` changes the retention of `orders`.
- **Limits**: no Schema Registry here; the redpanda test covers schemas through Redpanda's built-in registry.
- **Include flags**: `TestKafkaIncludeFlagsOff` runs a second pipeline with `include_partition_info` and `include_topic_config` both false and expects only `topic_name` on each topic, as the config spec describes.
