# clickhouse

`compose.yml` starts ClickHouse 26.11 (pinned by digest) with user `marmot`; the test reaches it over the native protocol on the published port 9000, without TLS.

`fixture/seed.sql` creates database `shop` (with a comment) holding two MergeTree tables (one with a column default, comments and a primary key distinct from its sorting key), a SummingMergeTree target table, a materialized view writing into it and a plain view, then inserts rows. The server's own `default` database is catalogued too.

Removal: `fixture/remove.sql` drops `shop.customers`; its asset and CONTAINS edge must go (web/docs/docs/MRNs/index.md).

Break: `fixture/break.sql` renames a column of `shop.orders`.

`TestClickHouseDocumentedDefaults` runs with connection settings only, to check the documented true defaults of the discovery switches.

Limits: no TLS, no HTTP protocol, no client certificates, no statistics assertions (the harness does not read them).
