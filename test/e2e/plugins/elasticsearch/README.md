# elasticsearch

- **Service**: a single-node Elasticsearch 8.19.0 with the basic licence and security off (`compose.yml`), seeded over its REST API from `fixture/seed.json`.
- **Fixture**: three indices with no replicas (`products` with text, keyword, numeric, nested and unindexed fields and two aliases, one a write alias and one filtered; `products-archive` with two shards; `orders`), an index template and a data stream with one document. Writes use `refresh=true`, so document counts are settled before the run.
- **Expected**: a Table per index with its cat details and mapping columns, a Data Stream and two Aliases with REFERENCES edges to their index. The data stream's backing index starts with `.`, so it is skipped with the system indices along with its CONTAINS edge. Index uuid, size and creation date are volatile. The plugin builds columns by ranging over a map, so the test compares columns sorted by name.
- **Removal**: `fixture/remove.json` deletes `orders`; its asset is withdrawn and deleted (web/docs/docs/MRNs/index.md).
- **Break**: `fixture/break.json` adds a product.
- **Limits**: no security, TLS or Elastic Cloud id; no ILM policy.
