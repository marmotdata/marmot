The Atlan plugin imports the connections and assets of an Atlan tenant, with their columns, descriptions, Atlan tags, certificates, owners and custom metadata, and its glossaries. Glossaries become glossary terms, with categories as parent terms, related terms and synonyms as related terms, and links to the assets each term is assigned to. Lineage comes from Atlan's processes: each process becomes an asset with `FEEDS` edges from what it reads and `PRODUCES` edges to what it writes, and column lineage from its column processes rides on a `DEPENDS_ON` edge between the assets.

## Before you start

Create an API token in Atlan under **Admin > API tokens** and link it to personas that can read the connections and glossaries to import: a token sees only what its personas allow. The plugin reads through index search and the type definitions, and never changes anything in Atlan.

## Naming

Atlan describes systems that Marmot often catalogues itself, so an asset of such a system is named the way that system's plugin names it, and both merge into one asset. A Snowflake table with the qualified name `default/snowflake/1700000000/ANALYTICS/RAW/ORDERS` becomes `mrn://asset/table/snowflake/analytics.raw.orders`, the asset the Snowflake plugin makes for the same table. Tables, views, databases and schemas of Snowflake, Databricks (as Unity Catalog), Redshift, PostgreSQL, BigQuery and SQL Server connections are named this way, as are Kafka topics and S3 buckets. Connections, processes, dbt models, dashboards and assets of other connectors stay under Atlan, named by their type and qualified name.

Map each Atlan connection to the zone of its own pipeline in `connection_zones`, so its assets land on that pipeline's assets. Without an entry, an asset carries the host and port Atlan records for its connection, which Marmot matches to the zone of a pipeline that connected to the same host.

Turn on `attach_only` when every system Atlan describes already has its own pipeline and Atlan should only add its tags, certificates, owners and glossary links to those assets.

## Limits

Owners are recorded by user and group name only: an owner that is an email address is left out. Announcements are not imported. Custom metadata attributes that are archived, or whose name or value suggests a credential, are left out. An Atlan tag propagated along lineage stays on the asset it was assigned to.
