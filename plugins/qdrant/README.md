The Qdrant plugin reads the Qdrant REST API and catalogues each collection with its vector settings, its indexed payload fields and the aliases that point at it. Each alias is also an asset of its own, with an edge to the collection it points at:

- Alias REFERENCES Collection, for the collection the alias points at when the run reads it.

It works with self-hosted Qdrant and with Qdrant Cloud, which serve the same API.

## MRNs

| Asset | MRN |
|---|---|
| Collection | `mrn://asset/collection/qdrant/<collection>` |
| Alias | `mrn://asset/alias/qdrant/<alias>` |

Set `zone` to a short name such as `prod-eu` when you run two Qdrant clusters, and it becomes part of every MRN.

## Signing in

Set `url` to the base URL of the REST API, such as `https://qdrant.example.com:6333` or your Qdrant Cloud cluster URL. When the cluster has an API key, set it as `api_key`; the plugin sends it in the `api-key` header. A read-only key is enough for discovery, previews, the read tools and the trigger. The write tools need a key that can manage collections. Qdrant has no OAuth sign-in, so there is no sign-in with a connection.

```yaml
url: "https://qdrant.example.com:6333"
api_key: "${QDRANT_API_KEY}"
```

## What a collection carries

| Metadata | From |
|---|---|
| `vectors` | Each dense vector by name, with its size, distance and settings such as `on_disk`. A collection with one unnamed vector lists it as `default` |
| `sparse_vectors` | Each sparse vector by name, with its modifier and index settings |
| `shard_number`, `sharding_method`, `replication_factor`, `write_consistency_factor`, `on_disk_payload` | The collection's parameters |
| `hnsw_config`, `optimizer_config`, `quantization_config` | The collection's index, optimiser and quantization settings, leaving out settings Qdrant reports as unset |
| `aliases` | The aliases that point at the collection |
| `snapshots` | The names of the collection's snapshots, while `include_snapshots` is on |
| `created_at` | When the collection was created, on Qdrant versions that report it |

Qdrant payloads have no fixed schema, so the columns of a collection are its indexed payload fields. Each column has the index type, such as `keyword`, `integer` or `float`, and any index settings beyond the type, such as `is_tenant`. Every column is optional, because any point may leave the field out.

The point count is recorded as the `asset.row_count` statistic. Status, optimiser status and segment counts change while Qdrant works and are left out of the catalog; the `get_collection_info` tool and the `collection_unhealthy` trigger read them.

A read that fails for one collection fails the run, so a denied read never empties what the catalog holds. A collection deleted while the run reads it is left out, and Marmot withdraws its asset. Deleting a collection in Qdrant also deletes its aliases, so their assets go too.

## Preview

Previewing a collection shows the payloads of its first 10 points, one column per top-level payload key, with nested values as JSON. Vectors are never read. Previewing an alias shows the collection it points at when you open the preview. Payloads hold whatever the application wrote.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_collection_info` | Read | Returns the collection's status, optimiser status, point, indexed vector and segment counts, vectors, indexed payload fields with their point counts and aliases |
| `count_points` | Read | Counts the points in a collection, or only those whose payload field matches one value, read as a keyword, an integer or a bool |
| `create_snapshot` | Bounded, self-healing | Creates a snapshot of the collection on the server; refused when the collection already holds 10 snapshots |
| `switch_alias` | Costly, reversible | Points an existing alias at another collection in one atomic step, as in a blue-green reindex; undone by switching it back |
| `create_payload_index` | Bounded, reversible | Indexes a payload field with the given type and Qdrant's default settings; undone by `delete_payload_index` |
| `delete_payload_index` | Costly, reversible | Deletes the index on a payload field; undone by `create_payload_index` with the same type |

The write tools change only what the runner's `tools` settings allow. An empty list allows nothing:

```yaml
tools:
  collections: ["products_v1", "products_v2"]
  aliases: ["products"]
```

`switch_alias` needs the alias and both collections in those lists, so its undo is allowed too. It refuses when the two collections have different dense vectors or sparse vector names, because queries through the alias would then fail, and when the new collection's status is red. Its plan warns when the new collection holds fewer points than the old one or is still optimising.

`delete_payload_index` is costly because filters on the field slow down without the index, and a collection in strict mode refuses them. When the index has settings beyond its type, its plan warns that the undo recreates it with Qdrant's defaults.

Each write is planned first, and runs only while the collection or alias still looks as it did in the plan. Qdrant has nowhere to record who made a change, so the task run and the person behind each write are written to the plugin's log.

## Triggers

`collection_unhealthy` polls Qdrant, every five minutes by default, and fires once when a watched collection's status turns red or its optimiser reports an error. Add `status_yellow` to `conditions` to fire on yellow too; a healthy collection turns yellow for a while after writes, while it optimises. A condition clears when it no longer holds, so it can fire again. The event names the collection and carries the optimiser's error message as untrusted detail.
