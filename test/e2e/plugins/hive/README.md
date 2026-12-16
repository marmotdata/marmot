# hive

`compose.yml` starts HiveServer2 4.0.1 (pinned by digest) with its embedded Derby metastore; the test reaches it over binary Thrift with no SASL and no TLS, and seeds it with beeline inside the container.

`fixture/seed.sql` creates database `shop` (comment and a property) with a partitioned ORC table (comments, a property, two partitions), a text table and a view joining them. Hive's own `default` database is catalogued too. No rows are inserted, which keeps the run fast and the statistics fixed.

Removal: `fixture/remove.sql` drops `shop.customers`; its asset and its CONTAINS and VIEW_OF edges must go (web/docs/docs/MRNs/index.md), and `shop`'s table_count drops to 1.

Break: `fixture/break.sql` changes the comment of `shop.orders`.

Limits: no LDAP or Kerberos, no http transport, no TLS, no materialized views or constraints (the embedded metastore image does not enable ACID), no DDL option.
