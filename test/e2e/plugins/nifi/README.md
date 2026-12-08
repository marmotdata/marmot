# nifi

Apache NiFi 2.13.0 from the pinned image, with single-user login over its self-signed HTTPS. NiFi checks the Host header against `NIFI_WEB_PROXY_HOST`, so the test picks a free host port before NiFi starts and passes it to compose as `E2E_NIFI_PORT`, which publishes it and names it in `NIFI_WEB_PROXY_HOST` (P2-19: no fixed port shared between stacks); it listens on the container hostname, which the health check uses. Start-up takes about a minute.

The test signs in, then builds what `fixture/flow.json` declares through the REST API: process group Orders (a GenerateFlowFile connected to a PublishKafka whose Kafka Connection Service is a Kafka3ConnectionService in the group) and process group Audit (a LogAttribute with no upstream connection). It waits until NiFi has finished validating the processors. Ids NiFi assigns and a run-unique Kafka topic name are substituted into `expected.json`; the topic name is unique because the plugin's Kafka topic MRNs carry no zone.

The expected processor properties are what NiFi 2.13 reports for each processor: the values set by the fixture plus NiFi's own defaults.

The break step renames Log audit. Removal deletes process group Audit and asserts what web/docs/docs/MRNs/index.md documents: the group and its processor are deleted with their edges. The root group's invalid count, which NiFi aggregates over its descendants, drops from 2 to 1.

Limits: ports (include_ports, off by default), JDBC and object-store processors and NiFi 1.x URLs are not covered; nothing runs, so no processor is RUNNING.
