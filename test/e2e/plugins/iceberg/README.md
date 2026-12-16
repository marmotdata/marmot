# iceberg

`compose.yml` starts the Apache Iceberg REST catalog fixture 1.10.1 (pinned by digest) with a local `file:///tmp/warehouse` warehouse inside the container. The plugin only reads catalog metadata over the REST API and never opens data or manifest files, so no object store is needed (SeaweedFS was planned for this and is not used).

`fixture/seed.json` is the list of REST requests the test sends: namespaces `shop` (with properties) and `shop.archive`; tables `shop.orders` (sorted, a list column, properties and a committed snapshot whose summary gives record, file and size totals), `shop.customers` and `shop.archive.old_orders`; a trino-dialect view `shop.order_amounts` reading `orders` and a spark-only view `shop.spark_ids`. The snapshot's manifest list is never written; the catalog accepts it because a commit is metadata only.

Removal: `fixture/remove.json` drops `shop.customers`; its asset and CONTAINS edge must go (web/docs/docs/MRNs/index.md).

Break: `fixture/break.json` changes the description property of `shop.orders`.

Limits: REST only (no Glue), no authentication, no catalog prefix or warehouse option, no computed view columns (see the trino test for that).
