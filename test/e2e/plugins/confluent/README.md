# confluent

- **Service**: no Confluent Cloud is called. A Redpanda broker (v26.3.2) stands in for a Confluent Cloud cluster: its client listener (container port 18224, published and advertised on a free host port the test picks and passes as `E2E_CONFLUENT_PORT`, P2-19) takes only TLS with SASL/PLAIN, as Confluent Cloud's bootstrap endpoint does, and a plaintext listener inside the container is used for seeding (`fixture/redpanda.yaml`, `fixture/bootstrap.yaml`).
- **TLS**: the confluent plugin hides `tls`, and the kafka source it reuses turns TLS on with the system roots. The test writes a throwaway CA and a server certificate for 127.0.0.1 to `/tmp/marmot-e2e-confluent-tls` before starting the broker, and `stack.env` sets Marmot's `SSL_CERT_DIR` to that directory, so the plugin trusts the broker. Go reads `SSL_CERT_DIR` in addition to the system bundle file, so other plugins are unaffected.
- **Fixture**: `fixture/seed.sh` creates the SASL user `marmot` and two topics, `orders` (3 partitions, retention override) and `customers` (compacted).
- **Expected**: one Kafka Topic per topic with partition count, replication factor and overrides, as the kafka plugin builds them.
- **Tests**: `TestConfluent` spells out `authentication.type: sasl_ssl` and `mechanism: PLAIN` and runs the full contract. `TestConfluentFormConfig` sends only what the plugin's form offers (bootstrap servers, API key and secret) and expects the same topics.
- **Removal**: `fixture/remove.sh` deletes `customers`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md).
- **Break**: `fixture/break.sh` changes the retention of `orders`.
- **Tools**: `TestConfluentTools` runs last. It seeds `fixture/tools.sh` and runs the shared `kafka/tooltest` scenario through `kafka/fixture/toolcall` with only the form's settings, so the tools and the trigger connect over TLS with SASL/PLAIN. `SSL_CERT_DIR` on the plugin process trusts the test CA. No Schema Registry here; the redpanda test covers the compatibility tools.
- **Limits**: Redpanda, not Confluent Server; no Confluent Schema Registry or Cloud API keys scoped to a cluster.
