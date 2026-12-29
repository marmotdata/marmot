The Weaviate plugin catalogues the collections and aliases of a Weaviate vector database, self-hosted or on Weaviate Cloud, through the REST API v1. Each collection carries its properties as columns and its vector, module, tenant, replication and sharding settings as metadata. Lineage shows which collections a cross-reference property reads and which collection each alias points at. Aliases need Weaviate 1.32 or later and are skipped on an older one.

Of a collection's modules, only settings that cannot hold a secret, such as the model and its dimensions, are read; base URLs, endpoints and keys never reach Marmot. Object counts and shard status change all the time, so they stay out of metadata, and backups are not catalogued; the read tools return them on demand. Any failed read, such as a tenant list the credentials may not read, fails the whole run, so a denied read never wipes metadata or reads as a removal.

A collection's preview shows the properties of its first ten objects, never their vectors. On a multi-tenant collection it reads only HOT tenants, never a COLD one, which would fail or wake it up.

## Before you start

On Weaviate Cloud, create an API key under the cluster's API keys. A key with read access to collections, tenants and aliases is enough to catalogue the instance. For an instance that signs users in through an identity provider, register a client the provider lets use the client credentials flow; the plugin finds the token endpoint from Weaviate's OIDC settings.

The write tools change only the collections and aliases listed in the pipeline's **Tools** settings, and `create_backup` needs a backup module (`backup-filesystem`, `backup-s3`, `backup-gcs` or `backup-azure`) enabled on the instance. Weaviate has nowhere to record who made a change, so the task run, chat turn or MCP call and the person behind it go into the plugin's log.

## Naming

Collections and aliases are named by their Weaviate name, for example `mrn://asset/collection/weaviate/article`. Nested object properties are joined to their parent with a dot, such as `meta.source`.
