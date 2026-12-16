# kafkaconnect

- **Service**: a single-node KRaft Kafka 4.1.1 with a fixed cluster id and one Kafka Connect worker started from the same image with `connect-distributed.sh` (`compose.yml`, `fixture/connect-distributed.properties`). Only the worker's REST port is published.
- **Fixture**: three FileStream connectors from `fixture/connectors/`, the connectors that ship with Kafka: `file-source-orders` (with a description and a credential-looking key that must be masked), `file-source-events` (a RegexRouter turning `raw-events` into `clean-events`) and `file-sink-orders`. The test waits until every connector and task is RUNNING.
- **Zones**: the connectors know their broker only as `kafka:9092`, so the test pins `kafka`/`kafka:9092` to a zone through `PUT /api/v1/zone-bindings` (web/docs/docs/MRNs/zones.md, "Pin a binding") and expects the topics in that zone.
- **Expected**: a Pipeline and a Task per connector, a Topic per topic with its producers and consumers, CONTAINS, PRODUCES and FEEDS edges. FileStream classes have no dataset resolver, so there are no table edges.
- **Removal**: deleting `file-sink-orders` withdraws its pipeline and task (web/docs/docs/MRNs/index.md) and drops it from the topic's consumers.
- **Break**: `fixture/break.json` changes the source connector's description.
- **Limits**: the dataset resolvers (Debezium, JDBC, S3 and others) need connector classes the image does not ship, so they are covered only by the plugin's unit tests.
