# redpanda

- **Service**: one Redpanda broker (v26.3.2, `compose.yml`) with its built-in Schema Registry. Kafka clients get the advertised address, so the external Kafka listener advertises the host port it is published on, a free port the test picks and passes to compose as `E2E_REDPANDA_PORT` (P2-19: no fixed port shared between stacks); seed scripts use the internal listener on 9092 inside the container; the registry port is random.
- **Fixture**: `fixture/seed.sh` creates `orders` (3 partitions, retention override) and `customers` (compacted) with `rpk`; `fixture/schemas.json` registers an Avro value schema for `orders` and a JSON key schema for `customers`.
- **Expected**: the redpanda plugin is the kafka plugin under Redpanda's name, so each topic is a Kafka Topic with partition count, replication factor, overrides and, from the registry, `<suffix>_schema_id`, `_version` and `_type`; the test also checks each topic's schema holds its subject's schema text. Redpanda does not flag the registry's `_schemas` topic as internal, so it is catalogued too, with the overrides the registry creates it with.
- **Removal**: `fixture/remove.sh` deletes `customers`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md).
- **Break**: `fixture/break.sh` changes the retention of `orders`.
- **Tools**: `TestRedpandaTools` runs after `TestRedpanda`. `fixture/tools.sh` seeds 30 messages and the memberless group `e2e-billing` with `rpk`. It then runs the shared `kafka/tooltest` scenario through `kafka/fixture/toolcall`, checking the broker with `rpk`. The scenario also reads and changes the compatibility level of `orders-value` in the built-in Schema Registry and undoes the change.
- **Limits**: no SASL or TLS here; the confluent test covers those.
