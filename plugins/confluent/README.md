The Confluent Cloud plugin is the Kafka plugin with Confluent Cloud's connection settings fixed: it signs in over SASL/SSL with an API key and secret, and catalogues each topic with its configuration and partition details. With Schema Registry turned on, it attaches each topic's latest key and value schemas from subjects named `<topic>-value` or `<topic>-key`.

Because it is the same engine, topics are catalogued under the Kafka provider and addressed as `mrn://asset/topic/kafka@<zone>/<topic>`, not under a Confluent provider. Set `zone` to tell clusters apart (a name you choose, not a cloud availability zone); clusters left without a zone that share a topic name land on one asset.

## Before you start

In the Confluent Cloud Console, create an API key for the Kafka cluster. The key's service account needs `DESCRIBE` and `DESCRIBE_CONFIGS` on the topics to discover. Schema Registry has its own API key, created under the environment's Schema Registry.

Tools need more on what they act on: `ALTER_CONFIGS` on a topic to change its retention, `ALTER` to add partitions, `DESCRIBE` on a consumer group to read its lag and `READ` on the group and topic to reset its offsets. Changing a subject's compatibility level needs a Schema Registry API key that may change the subject's configuration. The write tools change nothing until the pipeline's `tools` settings list the topics, consumer groups or subjects they may touch.
