# unitycatalog

`compose.yml` starts the open-source Unity Catalog server v0.7.0 (pinned by digest). The test seeds it through the REST API with `fixture/seed.json`: catalog `shop` (comment, property, a local storage root so models can be registered) with schema `sales` holding an external Delta table on S3 (partitioned, with a primary-key-free column comment and properties), an external Parquet table on GCS, a view joining them, an external volume, a Python function and a registered model with two versions, the second finalised. The plugin is pointed at `shop` only, leaving out the sample `unity` catalog the server ships.

The FEEDS edges the plugin emits from the S3 and GCS buckets are rejected by Marmot because no bucket assets exist, so they are not asserted.

Removal: `fixture/remove.json` deletes `shop.sales.customers`; its asset and edges must go (web/docs/docs/MRNs/index.md) and the catalog's table_count drops to 2.

Break: `fixture/break.json` changes the volume's comment.

Limits: no token or federated sign-in, no TLS, no constraints (the OSS server does not store them), no view dependencies.
