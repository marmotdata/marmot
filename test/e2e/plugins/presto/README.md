# presto

`compose.yml` starts one PrestoDB coordinator (pinned by digest) with the image's own catalogs; the test seeds the `memory` catalog with presto-cli and points the plugin at that catalog only (`catalog: memory`), so the image's tpch and tpcds catalogs stay out.

`fixture/seed.sql` creates `memory.shop` with two tables and two pass-through views, the second joining the first view to a table. The memory connector keeps an empty `default` schema, which the catalog's schema_count includes.

Removal: `fixture/remove.sql` drops `memory.shop.customers`; its asset and edges must go (web/docs/docs/MRNs/index.md) and the catalog's table_count drops to 1.

Break: `fixture/break.sql` adds a table.

Limits: no TLS or password, no catalog_map, no statistics, no table comments (PrestoDB has no system.metadata.table_comments), no computed view columns (see the trino test).
