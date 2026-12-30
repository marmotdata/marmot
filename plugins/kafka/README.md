The Kafka plugin catalogues the topics of a Kafka cluster with their configuration and partition details, and can attach each topic's key and value schemas from a Confluent Schema Registry. For Confluent Cloud and Redpanda, the dedicated plugins come with their defaults set.

## Required permissions

The plugin lists topics and reads their configuration. On a cluster with ACLs, allow the principal `Describe` and `DescribeConfigs` on the topics to discover:

```sh
kafka-acls --bootstrap-server <broker> --add --allow-principal User:marmot \
  --operation Describe --operation DescribeConfigs --topic '*'
```

Tools need more, and only for what they act on. Reading a group's lag needs `Describe` on the group. Changing a topic's retention needs `AlterConfigs` on the topic, and adding partitions needs `Alter`. Resetting a group's offsets needs `Read` on the group and the topic. Changing a subject's compatibility level needs a Schema Registry user that may change its configuration. The write tools change nothing until the pipeline's `tools` settings list the topics, consumer groups or subjects they may touch.

## TLS

TLS is on unless `tls.enabled` is false. An empty `tls: {}` also leaves it off. For a broker without TLS, such as one on your own machine, set `tls.enabled` to false.

## Schema Registry

With Schema Registry enabled, the latest schema of every subject named `<topic>-value`, `<topic>-key` or `<topic>-<anything else>` is attached to the topic. Subjects named any other way, such as with the record name strategy, are not matched.

For a registry that needs basic authentication, set `basic.auth.user.info` to `user:password` in `schema_registry.config`:

```yaml
schema_registry:
  enabled: true
  url: https://registry.example.com
  config:
    basic.auth.user.info: "registry-user:registry-password"
```

## Credentials in settings maps

`schema_registry.config` and `consumer_config` can hold credentials, so Marmot treats every value in them as a secret, like `authentication.password`: it stores them encrypted and the API shows each value as `********`. Saving a config with those values left as `********` keeps the stored ones. Pipelines saved before this version are encrypted as soon as Marmot loads it, whether at startup or when the plugin is updated while Marmot runs, and their runs keep working in the meantime.
