# cassandra

- **Service**: one Cassandra 5.0.9 node (`compose.yml`) with materialized views switched on (they are off by default in Cassandra 5) and a 512 MB heap. It takes about a minute to accept CQL; `compose up --wait` waits on a cqlsh health check with a deadline.
- **Fixture**: `fixture/seed.cql` creates `shop` (SimpleStrategy, a user type, a table with a compound primary key, descending clustering order, TTL, comment and a secondary index, a counter table and a materialized view) and `audit` (NetworkTopologyStrategy, durable writes off, one table).
- **Expected**: a Keyspace per keyspace with replication and cluster details, a Table or View per table and view with its options, key layout and columns, CONTAINS edges from each keyspace and a VIEW_OF edge from the base table. Table ids are volatile. The test also checks the view's CQL query from the raw asset.
- **Removal**: `fixture/remove.cql` drops `audit.events`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md) and `audit` counts no tables.
- **Break**: `fixture/break.cql` changes the comment on `shop.orders`.
- **Limits**: one node and one datacenter, no auth or TLS; statistics (column and index counts) are emitted but not asserted.
