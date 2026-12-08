# doris

`compose.yml` starts the Apache Doris 2.1.0 all-in-one image (frontend and backend in one container, pinned by digest, about 7 GB and 4 GiB of memory, so run it alone). The health check waits for the backend to report alive. The test seeds it with the image's mysql client over port 9030 as root.

`fixture/seed.sql` creates database `shop` with a DUPLICATE KEY range-partitioned table (column default and comment), a UNIQUE KEY table with automatic buckets, an AGGREGATE KEY table with a SUM column, a pass-through view and an aggregating view. The table comment is set with ALTER TABLE because Doris 2.1.0 stores the placeholder `OLAP` for a COMMENT given at CREATE TABLE.

Removal: `fixture/remove.sql` drops `shop.customers`; its asset and CONTAINS edge must go (web/docs/docs/MRNs/index.md) and the database's table_count drops to 2.

Break: `fixture/break.sql` adds a table.

Limits: no async materialized views (their refresh state changes over time), no external catalogs, no foreign keys, no TLS, statistics not asserted.
