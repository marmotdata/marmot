# redis

- **Service**: a Redis 8 server with persistence off (`compose.yml`), seeded with `redis-cli` inside the container.
- **Fixture**: `fixture/seed.redis` puts three keys (one with a TTL) in db0 and two in db3.
- **Expected**: one Database per database holding keys, with server details from `INFO` and key, expiry and average TTL counts from its Keyspace line. Uptime, client count, memory and a counting-down average TTL are volatile.
- **Removal**: `fixture/remove.redis` flushes db3; the plugin README catalogues only databases holding keys, so its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md).
- **Break**: `fixture/break.redis` adds a key to db0.
- **Documented defaults**: `TestRedisDefaults` leaves `discover_all_databases` out and `TestRedisTLSDefault` leaves `tls` out; the config spec documents both as default true.
