The Qdrant plugin reads the Qdrant REST API and catalogues each collection with its vector settings, its indexed payload fields and the aliases that point at it. Each alias is also an asset of its own, with an edge to the collection it points at when the run reads it. It works with self-hosted Qdrant and with Qdrant Cloud, which serve the same API.

Qdrant payloads have no fixed schema, so the columns of a collection are its indexed payload fields, each optional because any point may leave the field out. The point count is recorded as the `asset.row_count` statistic. Status, optimiser status and segment counts change while Qdrant works, so they are left out of the catalog; the `get_collection_info` tool and the `collection_unhealthy` trigger read them.

A read that fails for one collection fails the run, so a denied read never empties what the catalog holds. Deleting a collection in Qdrant also deletes its aliases, so their assets go too.

Previewing a collection shows the payloads of its first 10 points, which hold whatever the application wrote; vectors are never read.

## Before you start

When the cluster has an API key, a read-only key is enough for discovery, previews, the read tools and the trigger. The write tools need a key that can manage collections, and change only the collections and aliases listed in the pipeline's **Tools** settings. Qdrant has nowhere to record who made a change, so the task run, chat turn or MCP call and the person behind each write are written to the plugin's log.

## Naming

Collections and aliases are named by their Qdrant name, for example `mrn://asset/collection/qdrant/products_v2`. Set `zone` to a short name such as `prod-eu` when you run two Qdrant clusters.
