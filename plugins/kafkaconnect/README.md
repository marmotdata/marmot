The Kafka Connect plugin reads the Connect REST API, on self-hosted workers or Confluent Cloud, and catalogues each connector as a Pipeline with its tasks and the topics it moves data through. It links each connector to the tables, collections and buckets it reads or writes.

- Source connectors: Table FEEDS Pipeline, Pipeline PRODUCES Topic.
- Sink connectors: Topic FEEDS Pipeline, Pipeline PRODUCES Table, Collection, Bucket or Container.

Topics get the identity the Kafka plugin gives them, so a topic both plugins see is one asset. Tables, collections and buckets are never created here: the edges point at the assets their own plugins create, named the way those plugins name them. Edges are worked out from the connector config for Debezium (PostgreSQL, MySQL, SQL Server, MongoDB, Oracle) and the matching Confluent Cloud CDC connectors, the Confluent JDBC source and sink, the S3, GCS and Azure Blob sinks, the Snowflake, BigQuery and Elasticsearch sinks, and the MongoDB source and sink. Other connector classes get topic edges only.

A connector's topics come from the worker's active topics endpoint (KIP-558, Kafka 2.5 and later) when it has records for the connector, otherwise from the config, with RegexRouter transforms applied.

## Required permissions

Discovery reads the worker's root, connector, status, topic and connector plugin endpoints. On Confluent Platform with RBAC, `DeveloperRead` on the connectors covers them.

Tools that pause, resume or restart a connector act only on the connectors listed under `tools.connectors`, by name or glob pattern such as `orders-*`, which is empty unless you set it. Reading a connector's status needs no entry. For the write tools the REST user must also be allowed to pause, resume and restart those connectors; on Confluent Platform that is the `Operator` role. Restarting only a connector's failed tasks needs Kafka 3.0 or later on the worker; an older worker restarts the connector instance alone, and the tool says so.

## Zones

Set `zone` when you catalogue more than one Connect cluster. Each reference to another system carries the host and port from the connector config (`connection.url`, `database.hostname` and `database.port`, `connection.uri`, or `bootstrap.servers` for topics) as a hint, and Marmot picks the zone that owns that address. When the address is not enough, name the zone in `connector_map`.
