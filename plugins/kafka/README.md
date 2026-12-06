The Kafka plugin catalogues the topics of a Kafka cluster with their configuration and partition details, and can attach each topic's key and value schemas from a Confluent Schema Registry. For Confluent Cloud and Redpanda, the dedicated plugins come with their defaults set.

## Required permissions

The plugin lists topics and reads their configuration. On a cluster with ACLs, allow the principal `Describe` and `DescribeConfigs` on the topics to discover:

```sh
kafka-acls --bootstrap-server <broker> --add --allow-principal User:marmot \
  --operation Describe --operation DescribeConfigs --topic '*'
```

## Schema Registry

With Schema Registry enabled, the latest schema of every subject named `<topic>-value`, `<topic>-key` or `<topic>-<anything else>` is attached to the topic. Subjects named any other way, such as with the record name strategy, are not matched.
