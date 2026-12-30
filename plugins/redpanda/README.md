The Redpanda plugin catalogues the topics of a Redpanda cluster with their configuration and partition details. Redpanda speaks the Kafka API, so this is the Kafka plugin under Redpanda's name, and it can attach each topic's key and value schemas from Redpanda's Schema Registry the same way.

Because it is the same engine, topics are catalogued under the Kafka provider and addressed as `mrn://asset/topic/kafka@<zone>/<topic>`, not under a Redpanda provider. Set `zone` to tell clusters apart (a name you choose, not a cloud availability zone); clusters left without a zone that share a topic name land on one asset.

## Required permissions

The plugin lists topics and reads their configuration. With authorization enabled, allow the user `describe` and `describe_configs` on the topics to discover:

```sh
rpk security acl create --allow-principal User:marmot \
  --operation describe,describe_configs --topic '*'
```

Tools need more on what they act on: `alter_configs` on a topic to change its retention, `alter` to add partitions, `describe` on a consumer group to read its lag and `read` on the group and topic to reset its offsets. The write tools change nothing until the pipeline's `tools` settings list the topics, consumer groups or subjects they may touch.

TLS is on unless `tls.enabled` is false. An empty `tls: {}` also leaves it off. For a cluster without TLS, such as one on your own machine, set `tls.enabled` to false. Redpanda Cloud uses SASL over TLS, usually with `SCRAM-SHA-256`.
