# couchbase

- **Service**: a single-node Couchbase Server Community 8.0.2 (`compose.yml`). The SDK follows the node addresses in the cluster map and the plugin reads the management API on port 8091, so ports 8091-8097 and 11210 are published one to one on 127.0.0.1; nothing else on the machine may hold them while the test runs.
- **Fixture**: `fixture/init.sh` initialises the node over couchbase-cli (the REST API's command line), with data, index and query services, then creates the `shop` bucket (couchstore, because Community has no Magma) with a `sales` scope and two collections. `fixture/seed.n1ql` inserts documents through the query service and creates a primary and a secondary index. The test waits with a deadline for indexes to come online and bucket stats to settle.
- **Expected**: a Bucket with its settings and item count, a Collection per collection (including `_default._default`) with index details, document count and columns sampled from documents, and CONTAINS edges. Disk, data and memory use are volatile.
- **Removal**: `fixture/remove.n1ql` drops `sales.customers`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md) and the bucket's counts drop.
- **Break**: `fixture/break.n1ql` adds an order.
- **Limits**: Community refuses Magma, collection max TTL and history retention, so `max_ttl` and `history: true` are not covered; no TLS (`couchbases://`) or Capella.
