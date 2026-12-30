# rabbitmq

- **Service**: a RabbitMQ 4.4.2 broker from the official `management-alpine` image (`compose.yml`), with the management, shovel and federation plugins on (`fixture/enabled_plugins`). It imports `fixture/definitions.json` at boot (`fixture/rabbitmq.conf`), and its health check waits for the last queue the import declares.
- **Fixture**: two virtual hosts. `/` holds a topic exchange with an alternate exchange, an internal fanout exchange it is bound to, a dead letter exchange, a federated exchange, quorum and classic queues, a stream and a binding from `amq.topic`. A policy gives two queues a TTL and a dead letter exchange, another federates `partners` from an upstream on a host that does not exist, and a shovel moves `orders.dead` into `billing`'s `invoices` quorum queue.
- **Expected**: one asset per virtual host, exchange, queue and stream with its configuration, CONTAINS, binding, alternate exchange, DLQ and shovel edges, and the federation edge from the absent upstream listed as unresolved.
- **Removal**: the test deletes queue `orders.shipped` through the management API; as web/docs/docs/MRNs/index.md documents, its asset is withdrawn and deleted.
- **Break**: `fixture/break.json` is imported through `POST /api/definitions` and adds one queue.
- **Tools**: `plugins/rabbitmq/rabbitmq/wire_test.go` `TestLiveBroker` runs the read tool, a bind and unbind round trip and a purge against this broker when `RABBITMQ_TEST_URL`, `RABBITMQ_TEST_USER` and `RABBITMQ_TEST_PASSWORD` point at it.
- **Limits**: one node, so quorum queues have one member; the federation upstream never connects.
