The Weaviate plugin catalogues the collections and aliases of a Weaviate vector database, self-hosted or on Weaviate Cloud. Each collection carries its properties as columns and its vector, tenant, replication and sharding settings as metadata. Lineage shows which collections a cross-reference reads and which collection each alias points at.

| Asset | MRN | Lineage |
|---|---|---|
| Collection | `mrn://asset/collection/weaviate/<collection>` | `DEPENDS_ON` from each collection its cross-reference properties point at |
| Alias | `mrn://asset/alias/weaviate/<alias>` | `REFERENCES` the collection it points at |

The plugin reads the Weaviate REST API v1: the schema, the tenants of multi-tenant collections and the aliases of Weaviate 1.32 and later. On an older Weaviate, aliases are skipped.

## What a collection records

- **Columns**: one per property, with its data type, tokenisation and whether it is filterable, searchable and range-filterable. Nested object properties are joined to their parent with a dot, such as `meta.source`. A cross-reference property has the type `cross-reference` and lists the collections it points at. Every column is optional, since Weaviate lets any object leave a property out.
- **Vectors**: a collection with one vector records its vectorizer and its index: type, distance, quantization and the HNSW settings `max_connections`, `ef_construction` and `ef`. A collection with named vectors records the same for each vector under `named_vectors`.
- **Modules**: the vectorizer and other modules the collection configures, with only settings that cannot hold a secret, such as the model and its dimensions. Base URLs, endpoints and keys are never read into Marmot.
- **Tenants**: on a multi-tenant collection, whether tenants are created and activated automatically, and the tenant names in name order, up to `max_tenants`. Each listed tenant's activity status (HOT, COLD or FROZEN) is recorded too, unless the collection activates tenants automatically, because then a read changes it.
- **Replication and sharding**: the replication factor, asynchronous replication and deletion strategy, and the shard count, sharding key and strategy of a collection without multi-tenancy.
- **Aliases** that point at the collection, and the collections it references.

Object counts and shard status change all the time, so they stay out of metadata. The `get_collection_status` and `count_objects` tools read them on demand, and the trigger reports shards that turn read-only. Backups are not catalogued either: a backup list changes on every backup run.

## Data preview

A collection's preview shows the properties of its first ten objects, never their vectors, with each object's ID as `_id`. On a multi-tenant collection the preview reads the HOT tenants in name order until it has ten objects, and adds the tenant as `_tenant`. It never reads a COLD tenant, which would fail or wake it up. Cross-references show as the beacons they point at.

## Signing in

- **API key**: set `api_key`. On Weaviate Cloud, create a key under the cluster's API keys. A key with read access to collections, tenants and aliases is enough to catalogue the instance.
- **OIDC client credentials**: for an instance that signs users in through an identity provider, set `oidc_client_id` and `oidc_client_secret` to a client the provider lets use the client credentials flow. The plugin finds the token endpoint from Weaviate's OIDC settings, and asks for the scopes Weaviate advertises. Set `oidc_scopes` when your provider needs others, such as `<client-id>/.default` on Microsoft Entra ID, and `oidc_token_url` to skip the lookup.
- **Anonymous access**: set only `url`, for an instance with anonymous access turned on.

## Configuration

```yaml
url: "https://my-cluster.weaviate.cloud"
api_key: "${WEAVIATE_API_KEY}"
max_tenants: 100
tools:
  collections:
    - "Article"
  aliases:
    - "Articles"
tags:
  - "weaviate"
```

| Setting | Default | What it does |
|---|---|---|
| `url` | | Address of the instance, with or without `/v1` |
| `api_key` | | API key, sent as a bearer token |
| `oidc_client_id`, `oidc_client_secret` | | OIDC client for the client credentials flow |
| `oidc_scopes` | the scopes Weaviate advertises | Scopes to ask the identity provider for |
| `oidc_token_url` | found from Weaviate's OIDC settings | Token endpoint of the identity provider |
| `include_aliases` | `true` | Catalogue aliases |
| `include_tenants` | `true` | List the tenants of multi-tenant collections |
| `max_tenants` | `100` | Most tenants listed per collection, from 1 to 10000 |
| `tools.collections` | | Collections whose backups, shards and tenants tools may change; empty allows none |
| `tools.aliases` | | Aliases tools may point at another collection; empty allows none |
| `tools.backup_backend` | the one enabled | Backup module `create_backup` writes to, such as `filesystem` or `s3`; needed only when the instance enables more than one |

`filter.include` and `filter.exclude` narrow the collections and aliases catalogued by name.

## Removal and failures

A collection or alias Weaviate stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as a tenant list the credentials may not read, so a denied read never wipes metadata or reads as a removal.

## Tools

Tools run only in a runner that allows them. Reads work on any collection. Every change needs its collection in `tools.collections`, or its alias in `tools.aliases`. Weaviate has nowhere to record who made a change, so the task run and the person behind it go into the plugin's log.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `get_collection_status` | Nothing: each shard with its status, node, object count and vector indexing status | Read | |
| `count_objects` | Nothing: the objects in a collection, or in one tenant, optionally where one property compares to a value | Read | |
| `create_backup` | Backs up one collection to the instance's backup module | Bounded, self-healing | |
| `set_shard_readonly` | Marks a READY shard READONLY, so writes to it fail | Costly | `set_shard_ready` |
| `set_shard_ready` | Marks a READONLY shard READY, such as after Weaviate made it read-only when the disk filled | Bounded | `set_shard_readonly` |
| `deactivate_tenant` | Sets a HOT tenant COLD, so it cannot be read or written | Costly | `activate_tenant` |
| `activate_tenant` | Sets a COLD tenant HOT | Bounded | `deactivate_tenant` |
| `switch_alias` | Points an alias at another collection | Costly | `switch_alias` back |

`count_objects` takes a property, an operator (`Equal`, `NotEqual`, `GreaterThan`, `GreaterThanEqual`, `LessThan`, `LessThanEqual`, `Like` or `IsNull`) and a value, and reads the value as the property's own type: text, UUID, int, number, boolean or date. Any other property, a cross-reference or an object for example, is refused, and so is a value that does not fit the type. `IsNull` needs the collection to index null values.

Each change is planned first. Weaviate keeps no version on a shard, tenant or alias, so execution reads it again and refuses when it changed since the plan. `create_backup` is refused when the instance enables no backup module (`backup-filesystem`, `backup-s3`, `backup-gcs` or `backup-azure`). It is also refused while another backup runs, since Weaviate takes one at a time. It names the backup after the collection and the task run, so a retried run finds its backup rather than taking a second. It waits up to 30 seconds for the backup to finish. Shard tools refuse a multi-tenant collection, whose shards are its tenants; tenant tools refuse any other. Shard names and tenant names come back marked untrusted, because the application writing to Weaviate chooses them.

## Trigger

The `cluster_unhealthy` trigger polls Weaviate every `interval_minutes`, 5 by default. It fires once when a shard turns READONLY, as Weaviate does when a disk fills past its limit, and once when a node stops reporting HEALTHY. The event clears when the shard is READY or the node is HEALTHY again, so a later change fires again. A COLD tenant's shard is not a problem and never fires. The policy can limit it to some `collections` and to one of its two conditions.
