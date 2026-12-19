# pinot

`compose.yml` starts Apache Pinot 1.6.1 (pinned by digest) as the EMPTY quickstart, ZooKeeper, controller, broker, server and minion in one JVM, plus a single-node Kafka 4.4 in KRaft mode that the realtime table consumes from. The health check waits for the server's readiness too, because a table created before the server is ready fails with "No instance found with tag". Start-up takes about a minute.

`fixture/seed.json` is the list of controller REST requests the test sends after creating a Kafka topic unique to the run: a schema and OFFLINE table `orders` (primary key, multi-value column, sorted and inverted index columns, retention) and a schema and REALTIME table `events` reading the topic. The topic's asset is stored without a zone (its broker `kafka:9092` matches no Kafka pipeline), so its name is unique per run.

Removal: `fixture/remove.json` deletes the offline table; its asset must go (web/docs/docs/MRNs/index.md).

Break: `fixture/break.json` adds a table.

Limits: no authentication or TLS, no broker URL, no data ingested (segment counts are 0 offline and 1 consuming realtime), statistics not asserted, no Kinesis, no hybrid or dimension tables, no logical databases.
