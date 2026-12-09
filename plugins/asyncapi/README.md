The AsyncAPI plugin walks a local path, S3 bucket or Git repository for `.yaml`, `.yml` and `.json` AsyncAPI v3 specifications. Each spec becomes a service, and each channel becomes an asset. A channel with a protocol binding (Kafka, AMQP, SNS, SQS, Google Pub/Sub, MQTT, NATS, Pulsar, Solace, IBM MQ, JMS and others) is filed as that broker's own topic or queue, so it lands on the same asset as the broker's plugin; a channel without one is filed as an AsyncAPI channel under its service.

Operations become lineage: a `send` operation makes the service produce to the channel, and a `receive` operation makes it consume from it.

## Limits

- Specs older than v3 are skipped, and a file that does not parse is logged and skipped.
- Only `$ref`s within the same spec (`#/components/...`, `#/channels/...`) are resolved. A `$ref` to a URL or to another file is left unresolved and logged, so the field it points from is catalogued without that content; bundle a multi-file spec into one file first.
- For Kafka and NATS, when a channel is served from exactly one server, its host is passed on so Marmot can pick the zone that owns the broker. Other brokers' assets carry no zone.
