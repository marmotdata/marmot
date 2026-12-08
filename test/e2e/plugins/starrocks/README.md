# starrocks

`compose.yml` starts the StarRocks all-in-one image (frontend and backend in one container, pinned by digest, about 4 GiB, so run it alone). The health check waits for the backend to report alive. The test seeds it with the image's mysql client over port 9030 as root.

`fixture/seed.sql` creates database `shop` with a PRIMARY KEY table (comment, column default, ORDER BY), a DUPLICATE KEY range-partitioned table carrying a foreign key constraint to it, an AGGREGATE KEY table with a SUM column, a pass-through view and an aggregating view.

Removal: `fixture/remove.sql` drops `shop.daily_revenue`; its asset and CONTAINS edge must go (web/docs/docs/MRNs/index.md) and the database's table_count drops to 2.

Break: `fixture/break.sql` adds a table.

Limits: no asynchronous materialized views (their refresh state changes over time), no external catalogs, no TLS, statistics not asserted.
