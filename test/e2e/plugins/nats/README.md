# nats

- **Service**: a NATS 2.15.2 server with JetStream on (`compose.yml`). The image ships no CLI and the suite has no dependencies, so the test speaks the NATS text protocol over TCP and sends JetStream API requests (`$JS.API.STREAM.CREATE.*`, `$JS.API.CONSUMER.CREATE.*`, `$JS.API.STREAM.DELETE.*`) itself.
- **Fixture**: `fixture/seed.json` creates three streams covering each retention policy, both storage types and both discard policies (ORDERS: limits, file, three messages; EVENTS: work queue, memory, two subjects, byte and message size limits; AUDIT: interest, file, a durable consumer and two unacknowledged messages).
- **Expected**: one Stream per stream with its config, its state (message and byte counts, sequences, consumers) and the host and port. Byte counts follow the server's file store accounting, 30 bytes of overhead per message without headers.
- **Removal**: `fixture/remove.json` deletes EVENTS; as web/docs/docs/MRNs/index.md documents, its asset is withdrawn and deleted.
- **Break**: `fixture/break.json` publishes one more message to ORDERS.
- **TLS default**: `TestNATSTLSDefault` leaves `tls` out, which the config spec documents as default true, and expects the run against this plaintext server to fail.
- **Limits**: single server, so no replicas, mirrors or sources; no auth.
