# weaviate

- **Service**: a single-node Weaviate 1.41.3 (`compose.yml`) with no vectorizer module, anonymous access off and one API key, and the `backup-filesystem` module. The test seeds it over the REST API from `fixture/seed.json`.
- **Fixture**: `Author` (single vector, HNSW cosine) and `Article` (named vectors `title_vec` HNSW dot and `body_vec` flat with BQ, a `writtenBy` cross-reference to `Author` and a nested object property), the multi-tenant `Ticket` with tenants `acme` (HOT) and `globex` (COLD), `Draft`, the alias `Writers` on `Author`, and objects with explicit vectors.
- **Expected**: a Collection per class with its columns and settings, the `Writers` Alias, a DEPENDS_ON edge from `Author` to `Article` and a REFERENCES edge from `Writers` to `Author`. Weaviate's own defaults (HNSW `maxConnections` 32, `efConstruction` 128, `ef` -1, one shard keyed on `_id`, replication factor 1) come from the schema this image returns for the same classes.
- **Tools**: after the idempotent second run, the test runs `TestLiveWeaviate` in `plugins/weaviate` against the same instance: counts with a typed filter and in a tenant, shard status, previews, a filesystem backup, and a tenant deactivation and alias switch each undone with the undo the tool returned.
- **Removal**: `fixture/remove.json` deletes `Draft`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md).
- **Break**: `fixture/break.json` adds an `email` property to `Author`, which changes its columns.
- **Limits**: no OIDC, no replication across nodes, no vectorizer or other model modules (they call paid services).
