# mongodb

- **Service**: a standalone MongoDB 9.0.9 (`compose.yml`), seeded with `mongosh` inside the container.
- **Fixture**: `fixture/seed.js` creates `shop` (a collection with a `$jsonSchema` validator, a capped collection and a view) and `inventory` (a collection with a unique secondary index). Documents are small and fixed so collection and database byte sizes are known.
- **Expected**: one Database per non-system database with its dbStats, one Collection or View per collection with collStats, validation settings and view definition, CONTAINS edges from each database and a VIEW_OF edge from the view's source. dbStats counts `system.views` as a collection, so `shop` shows three collections and three indexes.
- **Removal**: `fixture/remove.js` drops `shop.events`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md) and `shop`'s stats shrink.
- **Break**: `fixture/break.js` adds a customer.
- **Documented behaviour**: `TestMongoDBDefaults` leaves out every setting with a documented default (except `tls`, which this plaintext server needs off), `TestMongoDBSchemaSampled` expects a sampled schema on a collection as the plugin README describes, and `TestMongoDBViewPipeline` checks the view's pipeline text exactly.
- **Limits**: standalone server, so no sharding or replication metadata; no auth.
