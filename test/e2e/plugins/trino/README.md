# trino

`compose.yml` starts one Trino coordinator (pinned by digest) with two Hive catalogs, `lake` and `calc`, each on a file metastore over the container's local disk (`fixture/catalog/*.properties`), so real tables, views and comments exist without any other service. The plugin skips Trino's internal connectors (memory, tpch, tpcds, blackhole, localfile), so the memory catalog cannot stand in.

- `fixture/seed.sql` fills `lake.shop`: two tables (one with a comment) and two pass-through views, one reading the other. `TestTrino` catalogues `lake` with the documented minimum config plus `catalog`.
- `fixture/transforms.sql` fills `calc.shop` with a table and an aggregate view. `TestTrinoViewTransforms` checks that the computed column's lineage is labelled `expression`.

Removal: `fixture/remove.sql` drops `lake.shop.customers`; its asset and CONTAINS edge must go (web/docs/docs/MRNs/index.md).

Break: `fixture/break.sql` changes the comment of `lake.shop.orders`.

Limits: no TLS or authentication, no catalog_map (native identities), no statistics, no AI catalog.
